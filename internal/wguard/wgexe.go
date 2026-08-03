package wguard

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// WgExeController implements TunnelController via sc.exe (Status) + wg.exe
// (Endpoints/SetEndpoint). 替代 ServiceRestarter：Status 沿用 sc query，
// Endpoints/SetEndpoint 走 wg.exe 零停机热更新。
type WgExeController struct {
	run  runner
	path PathFinder // 返回 wg.exe 路径；默认 DefaultWgExePath
	log  *slog.Logger
}

// NewWgExeController builds a production controller.
func NewWgExeController(log *slog.Logger) *WgExeController {
	if log == nil {
		log = slog.Default()
	}
	return &WgExeController{run: realRunner, path: DefaultWgExePath, log: log}
}

// WgExePath returns the resolved wg.exe path (or "").
func (c *WgExeController) WgExePath() string {
	if c.path == nil {
		return ""
	}
	return c.path()
}

// Status 走 sc query（逻辑与旧 ServiceRestarter.Status 一致，spec §5.2）。
func (c *WgExeController) Status(name string) (ServiceState, error) {
	out, err := c.run("sc.exe", "query", svc(name))
	text := decode(out)
	if isMissing(text, err) {
		return ServiceMissing, nil
	}
	if err != nil {
		return "", fmt.Errorf("sc query %s: %w", name, err)
	}
	switch {
	case strings.Contains(text, "RUNNING"):
		return ServiceRunning, nil
	case strings.Contains(text, "STOPPED"), strings.Contains(text, "STOP_PENDING"):
		return ServiceStopped, nil
	default:
		return ServiceStopped, nil
	}
}

// DefaultWgExePath finds wg.exe: LookPath → ProgramFiles → ProgramFiles(x86).
// 导出供 core.New 装配（Task 7）。
func DefaultWgExePath() string {
	if p, err := exec.LookPath("wg.exe"); err == nil {
		return p
	}
	roots := []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")}
	for _, root := range roots {
		if root == "" {
			continue
		}
		p := filepath.Join(root, "WireGuard", "wg.exe")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// Endpoints runs `wg show <name> endpoints`, parses the first peer's endpoint.
// spec §5.2: 多 peer 取首个 + Debug；peer 未握手((none))/空/wg 失败 → error.
func (c *WgExeController) Endpoints(name string) (Endpoint, error) {
	out, err := c.run("wg.exe", "show", name, "endpoints")
	if err != nil {
		return Endpoint{}, fmt.Errorf("wg show endpoints %s: %w", name, err)
	}
	return parseWGEndpoints(decode(out), name, c.log)
}

// parseWGEndpoints 提取首行 peer 的 {公钥, IP, 端口}。
func parseWGEndpoints(text, iface string, log *slog.Logger) (Endpoint, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Endpoint{}, fmt.Errorf("wg show %s: 无输出", iface)
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 1 {
		log.Debug("multiple peers, using first", "iface", iface, "peers", len(lines))
	}
	first := strings.TrimSpace(lines[0])
	if strings.Contains(first, "(none)") {
		return Endpoint{}, fmt.Errorf("wg show %s: peer 未握手，无端点", iface)
	}
	// 格式: <base64-pubkey>\t<ip>:<port>（wg 标准用 tab；兼容多空格）
	parts := strings.FieldsFunc(first, func(r rune) bool { return r == '\t' || r == ' ' })
	if len(parts) < 2 {
		return Endpoint{}, fmt.Errorf("wg show %s: 无法解析端点行 %q", iface, first)
	}
	pub := parts[0]
	host, portStr, err := net.SplitHostPort(parts[len(parts)-1])
	if err != nil {
		return Endpoint{}, fmt.Errorf("wg show %s: 解析 host:port %q: %w", iface, parts[1], err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return Endpoint{}, fmt.Errorf("wg show %s: 非法 IP %q: %w", iface, host, err)
	}
	port, err := portFromStr(portStr)
	if err != nil {
		return Endpoint{}, fmt.Errorf("wg show %s: 非法端口 %q: %w", iface, portStr, err)
	}
	return Endpoint{PublicKey: pub, IP: ip, Port: port}, nil
}

func portFromStr(s string) (int, error) {
	var p int
	if _, err := fmt.Sscanf(s, "%d", &p); err != nil {
		return 0, err
	}
	if p < 1 || p > 65535 {
		return 0, fmt.Errorf("端口超出范围: %d", p)
	}
	return p, nil
}

// SetEndpoint runs `wg set <name> peer <pubKey> endpoint <ip>:<port>` (零停机).
func (c *WgExeController) SetEndpoint(name, pubKey string, ip netip.Addr, port int) error {
	endpoint := fmt.Sprintf("%s:%d", ip.String(), port)
	if _, err := c.run("wg.exe", "set", name, "peer", pubKey, "endpoint", endpoint); err != nil {
		return fmt.Errorf("wg set %s endpoint %s: %w", name, endpoint, err)
	}
	return nil
}

// Compile-time interface compliance check (deferred from Task 1 - interface now complete).
var _ TunnelController = (*WgExeController)(nil)
