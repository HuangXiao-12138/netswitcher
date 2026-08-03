package wguard

import (
	"fmt"
	"log/slog"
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
