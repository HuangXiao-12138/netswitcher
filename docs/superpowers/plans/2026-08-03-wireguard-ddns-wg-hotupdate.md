# WireGuard DDNS wg.exe 零停机热更新重构 — 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把 WireGuard DDNS 自动重连从 `sc stop/start` 冷重启（~30s 断开）升级为 `wg set peer endpoint` 零停机热更新，顺带用 `wg show endpoints` 作 IP 基准（删 prevIP）、修 STOPPED 误重启、修前端字段禁用 + 加未保存提示 + 边界状态可视化。

**Architecture:** `Restarter` interface → `TunnelController`（Status 走 sc query 保留 / Endpoints+SetEndpoint 走 wg.exe 新增）；Watcher 改「配置主导 + Scan 辅助」，基准从 prevIP 改为 `wg show endpoints` 的 curIP；wg.exe 硬依赖（缺失则 watcher 不启动 + `StatusResponse.WireGuardError` 横幅）；前端复刻 Profiles 的 dirty 保存提示 + 边界状态推导显示。

**Tech Stack:** Go 1.23 / Wails v2.12.0 / Svelte 4 / miekg/dns（已有）/ wireguard-windows 自带 `wg.exe`（新依赖，无 Go 库）。

**Spec:** [docs/superpowers/specs/2026-08-03-wireguard-ddns-wg-hotupdate-design.md](../specs/2026-08-03-wireguard-ddns-wg-hotupdate-design.md)（约束源，高于本计划）

## Global Constraints

- **Go 1.23**：`go.mod` 保持 `go 1.23.0`，**不**升 1.24，**不**加 `toolchain` 指令；新依赖仅 `wg.exe`（外部进程，无 Go 库引入）
- **KISS / DRY / YAGNI**：不引入 wgctrl；不做 wg.exe 缺失的 sc 降级；不支持端口变化/多 peer 全量管理
- **不可变性**：map 读改写在新对象/明确临界区内，不暴露内部 map 引用
- **TDD + 80% 覆盖**：每个任务先写失败测试（RED）→ 实现（GREEN）→ 重构（REFACTOR）；`go test -race` 全绿
- **Conventional commits**：`<type>(wguard): <desc>`；**无 Co-Authored-By 尾注**（全局禁用）；每个任务末尾 commit
- **仅 Windows 10/11 x64，仅 IPv4**（DNS A 记录；wg 端点 IPv4）
- **简体中文**：回答/注释/文档用简体中文，技术术语保留英文
- **Wails 绑定手写**：`frontend/wailsjs/go/appapi/{API.js,API.d.ts}` + `models.ts`；TS 属性必须与 Go json tag **逐字匹配（含大小写）**
- **runner 缝复用**：`exec.Command` + `pkg/winutil.HideWindow` + `simplifiedchinese.GBK` decode（[restarter.go:111](../../../internal/wguard/restarter.go:111) 现有 `realRunner`/`decode`）
- **锁结构单向 restartMu→stateMu**（I-1 修复，spec §4.2/§6.1）：慢调用（Scan/Endpoints/Resolve/SetEndpoint）在 restartMu 不在 stateMu；`States()` 只取 stateMu 微秒返回
- **接口名映射**：`name` 始终去前缀（`wg0`）；`sc` 用 `svc(name)` 加前缀；`wg` 直接用 `name`
- **分支**：在 `feat/wireguard-ddns`（领先 master 19 commit）继续叠加，不另开分支
- **不擅自 push**：commit 留在本地分支，用户未要求不 push
- **中间编译态（Task 5-6）**：Task 5 重写 watcher 后，core 包（仍引用旧 `Options.Restarter`）预期编译断，仅 `internal/wguard` 独立可测；Task 7 修复 core 装配后恢复全包编译。Task 5/6 的 commit step 只跑 `go test ./internal/wguard/`，不跑 `go build ./...`

---

## File Structure

| 文件 | 操作 | 职责 |
|---|---|---|
| `internal/wguard/types.go` | 改 | 加 `Endpoint`/`TunnelController`/`PathFinder`/`StatusSnapshot`；`DiscoveredTunnel` 瘦身；删 `Restarter` |
| `internal/wguard/wgexe.go` | **新建** | `WgExeController`：Status（搬）/ Endpoints / SetEndpoint / 路径探测 |
| `internal/wguard/wgexe_test.go` | **新建** | WgExeController 全套单测（fake runner） |
| `internal/wguard/discovery.go` | 改 | 删 `readEndpointDomain`/`endpointHost`；Scan 简化 |
| `internal/wguard/discovery_test.go` | 改 | 删 ConfReadable/EndpointDomain 断言 |
| `internal/wguard/watcher.go` | **重写** | 删 prevIP；Options 加 ctrl/discovery；tick 配置主导+Scan；pollOnceWith 全分支；ManualReconnect 热更新 |
| `internal/wguard/watcher_test.go` | **重写** | mockController/mockDiscovery；全分支测试；锁测试移植 |
| `internal/wguard/restarter.go` | **删** | ServiceRestarter 无人引用（Task 7 后） |
| `internal/wguard/restarter_test.go` | **删** | Status 测试已搬 wgexe_test；Restart 测试删 |
| `internal/core/core.go` | 改 | Options.WgRestarter→WgController；wg.exe 探测装配；`wgDisabledReason`；StatusResponse.WireGuardError |
| `internal/core/core_test.go` | 改 | 加 wg.exe 缺失/存在装配测试 |
| `appapi/appapi.go` | 改 | `GetWireGuardStatus` 返回 `{States,Error}` struct |
| `frontend/wailsjs/go/models.ts` | 改 | StatusResponse 加 `wireguardError?`；DiscoveredTunnel 瘦身；加 `StatusSnapshot` |
| `frontend/src/pages/WireGuard.svelte` | **重写** | 配置竖排 + 移除 disabled + dirty pip + 边界状态推导 + 缺失横幅 |
| `frontend/src/lib/wireguard-form.ts` | **新建** | norm / isDirty 纯函数 |
| `docs/USER-MANUAL.md` | 改 | §14 改写 |
| `README.md` | 改 | WireGuard 特性行 |

---

## Task 1: TunnelController 接口 + WgExeController.Status + 路径探测

**Files:**
- Modify: `internal/wguard/types.go`
- Create: `internal/wguard/wgexe.go`, `internal/wguard/wgexe_test.go`

**Interfaces:**
- Consumes: 现有 `runner`/`realRunner`/`decode`/`svc`/`isMissing`/`ServiceState`（[restarter.go](../../../internal/wguard/restarter.go)）
- Produces: `Endpoint` struct、`TunnelController` interface、`PathFinder` type、`DefaultWgExePath` 函数、`WgExeController`（Status + 路径探测）。**保留旧 `Restarter`/`ServiceRestarter`**（双存，Task 7 才删），保证本任务结束编译通过。

- [ ] **Step 1: 在 `types.go` 加新类型（保留旧 Restarter）**

在 `types.go` 现有 `Restarter` interface **之后**追加（不删 Restarter）：

```go
// Endpoint 是一个 peer 的当前端点（来自 wg show endpoints）。
type Endpoint struct {
	PublicKey string      // base64 公钥（wg set peer 参数）
	IP        netip.Addr  // 当前连接 IP（基准）
	Port      int         // 端口（wg set endpoint 复用）
}

// PathFinder 返回 wg.exe 完整路径，或 "" 表示未找到。导出以便 core 装配注入（Task 7）。
type PathFinder func() string

// TunnelController 控制一条 WireGuard 隧道：查状态 + 读端点 + 热更新端点。
// 替代旧 Restarter（Status+Restart）。实现：WgExeController（生产）/ fake（测试）。
type TunnelController interface {
	// Status 走 sc query，返回 running/stopped/missing。
	Status(name string) (ServiceState, error)
	// Endpoints 走 wg show <iface> endpoints，解析首个 peer 的 {公钥, IP, 端口}。
	// 多 peer 取首个 + Debug 警告；peer 未握手((none))/wg 失败 → error。
	Endpoints(name string) (Endpoint, error)
	// SetEndpoint 走 wg set <iface> peer <pubkey> endpoint <ip>:<port>，零停机热更新。
	SetEndpoint(name, pubKey string, ip netip.Addr, port int) error
}
```

`netip` 已在 types.go import（`net/netip`）。

- [ ] **Step 2: 写失败测试（Status 搬 + 路径探测）**

新建 `internal/wguard/wgexe_test.go`。`fakeRunner` 已在 `restarter_test.go` 定义（同包复用）。Status 测试从 restarter_test 搬（改 `ServiceRestarter`→`WgExeController`）：

```go
package wguard

import (
	"log/slog"
	"testing"
)

func TestWgExeStatus_Running(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{"query": scOut("4  RUNNING")}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	st, err := c.Status("wg0")
	if err != nil { t.Fatal(err) }
	if st != ServiceRunning { t.Errorf("got %s, want running", st) }
}

func TestWgExeStatus_Stopped(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{"query": scOut("1  STOPPED")}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if st, _ := c.Status("wg0"); st != ServiceStopped {
		t.Errorf("got %s, want stopped", st)
	}
}

func TestWgExeStatus_Missing(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{"query": "The specified service does not exist"}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if st, _ := c.Status("wg0"); st != ServiceMissing {
		t.Errorf("got %s, want missing", st)
	}
}

func TestWgExeStatus_MissingViaError(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{},
		errs: map[string]error{"query WireGuardTunnel$wg0":
			fmt.Errorf("The specified service does not exist as an installed service")},
	}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if st, _ := c.Status("wg0"); st != ServiceMissing {
		t.Errorf("got %s, want missing (via error path)", st)
	}
}

// 路径探测：注入 PathFinder，测三种结果。
func TestWgExePath_Found(t *testing.T) {
	c := &WgExeController{path: func() string { return `C:\wg.exe` }}
	if p := c.WgExePath(); p != `C:\wg.exe` {
		t.Errorf("got %q", p)
	}
}
func TestWgExePath_NotFound(t *testing.T) {
	c := &WgExeController{path: func() string { return "" }}
	if p := c.WgExePath(); p != "" {
		t.Errorf("got %q, want empty", p)
	}
}
```

- [ ] **Step 3: 运行测试，确认失败（WgExeController 未定义）**

```bash
go test ./internal/wguard/ -run TestWgExe
```
Expected: 编译失败 `undefined: WgExeController`。

- [ ] **Step 4: 实现 WgExeController（Status + 路径探测）**

新建 `internal/wguard/wgexe.go`：

```go
package wguard

import (
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// WgExeController implements TunnelController via sc.exe (Status) + wg.exe
// (Endpoints/SetEndpoint). 替代 ServiceRestarter：Status 沿用 sc query，
// Endpoints/SetEndpoint 走 wg.exe 零停机热更新。
type WgExeController struct {
	run   runner
	path  PathFinder // 返回 wg.exe 路径；默认 DefaultWgExePath
	log   *slog.Logger
}

// NewWgExeController builds a production controller.
func NewWgExeController(log *slog.Logger) *WgExeController {
	if log == nil { log = slog.Default() }
	return &WgExeController{run: realRunner, path: DefaultWgExePath, log: log}
}

// WgExePath returns the resolved wg.exe path (or "").
func (c *WgExeController) WgExePath() string {
	if c.path == nil { return "" }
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
		if root == "" { continue }
		p := filepath.Join(root, "WireGuard", "wg.exe")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}
```

`svc`/`isMissing`/`realRunner`/`decode` 复用 [restarter.go](../../../internal/wguard/restarter.go)（Task 7 删该文件前一直在）。

- [ ] **Step 5: 运行测试，确认通过**

```bash
go test -race ./internal/wguard/ -run TestWgExe
```
Expected: 6 测试全绿。旧 restarter_test/watcher_test 仍绿（双存，未删旧）。

- [ ] **Step 6: 编译-time interface 契约 + commit**

在 `wgexe.go` 末尾加：
```go
var _ TunnelController = (*WgExeController)(nil)
```
确认 `go build ./internal/wguard/` 通过。

```bash
git add internal/wguard/types.go internal/wguard/wgexe.go internal/wguard/wgexe_test.go
git commit -m "feat(wguard): TunnelController 接口 + WgExeController.Status/wg.exe 路径探测"
```

---

## Task 2: WgExeController.Endpoints（wg show 解析）

**Files:**
- Modify: `internal/wguard/wgexe.go`, `internal/wguard/wgexe_test.go`

**Interfaces:**
- Consumes: Task 1 的 `WgExeController`、`Endpoint`、`runner`
- Produces: `Endpoints(name) (Endpoint, error)` —— Watcher（Task 5）依赖它读基准

- [ ] **Step 1: 写失败测试**

在 `wgexe_test.go` 追加（fake runner 注入 `show <name> endpoints` 的输出）：

```go
func TestEndpoints_ParsesIPv4(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"show wg0 endpoints": "Yc+Ck4NYbMSu8DQOpXE7oVPAhID+J2JQy15haY6+Igo=\t1.2.3.4:51820\n",
	}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	ep, err := c.Endpoints("wg0")
	if err != nil { t.Fatal(err) }
	if ep.PublicKey != "Yc+Ck4NYbMSu8DQOpXE7oVPAhID+J2JQy15haY6+Igo=" {
		t.Errorf("pubkey=%q", ep.PublicKey)
	}
	if ep.IP.String() != "1.2.3.4" { t.Errorf("ip=%v", ep.IP) }
	if ep.Port != 51820 { t.Errorf("port=%d", ep.Port) }
}

func TestEndpoints_NonePeer(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"show wg0 endpoints": "Yc+Ck4NYbMSu8DQOpXE7oVPAhID+J2JQy15haY6+Igo=\t(none)\n",
	}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if _, err := c.Endpoints("wg0"); err == nil {
		t.Fatal("expected error for (none) endpoint")
	}
}

func TestEndpoints_MultiplePeersFirst(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"show wg0 endpoints": "AAA=\t1.1.1.1:1111\nBBB=\t2.2.2.2:2222\n",
	}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	ep, err := c.Endpoints("wg0")
	if err != nil { t.Fatal(err) }
	if ep.PublicKey != "AAA=" { t.Errorf("expected first peer, got %q", ep.PublicKey) }
}

func TestEndpoints_Empty(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{"show wg0 endpoints": ""}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if _, err := c.Endpoints("wg0"); err == nil {
		t.Fatal("expected error for empty output")
	}
}

func TestEndpoints_WgFail(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{},
		errs: map[string]error{"show wg0 endpoints": fmt.Errorf("exit 1")},
	}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if _, err := c.Endpoints("wg0"); err == nil {
		t.Fatal("expected error on wg failure")
	}
}
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./internal/wguard/ -run TestEndpoints
```
Expected: `undefined: Endpoints` 或 FAIL。

- [ ] **Step 3: 实现 Endpoints**

在 `wgexe.go` 加：

```go
import "net"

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
```

- [ ] **Step 4: 运行，确认通过**

```bash
go test -race ./internal/wguard/ -run TestEndpoints
```
Expected: 5 测试全绿。

- [ ] **Step 5: commit**

```bash
git add internal/wguard/wgexe.go internal/wguard/wgexe_test.go
git commit -m "feat(wguard): WgExeController.Endpoints 解析 wg show endpoints"
```

---

## Task 3: WgExeController.SetEndpoint（wg set 热更新）

**Files:**
- Modify: `internal/wguard/wgexe.go`, `internal/wguard/wgexe_test.go`

**Interfaces:**
- Consumes: Task 2 的 `Endpoint`、`runner`
- Produces: `SetEndpoint(name, pubKey, ip, port)` —— Watcher（Task 5）/ ManualReconnect（Task 6）的零停机热更新动作

- [ ] **Step 1: 写失败测试**

```go
func TestSetEndpoint_CommandArgs(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{}, errs: map[string]error{}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	ip := netip.MustParseAddr("9.9.9.9")
	if err := c.SetEndpoint("wg0", "PUBKEY=", ip, 51820); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(fr.calls, "\n")
	want := "wg.exe set wg0 peer PUBKEY= endpoint 9.9.9.9:51820"
	if !strings.Contains(joined, want) {
		t.Errorf("expected cmd %q in calls:\n%s", want, joined)
	}
}

func TestSetEndpoint_WgFail(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{},
		errs: map[string]error{"set wg0 peer PUBKEY= endpoint 9.9.9.9:51820":
			fmt.Errorf("exit 1: some wg error")},
	}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	ip := netip.MustParseAddr("9.9.9.9")
	err := c.SetEndpoint("wg0", "PUBKEY=", ip, 51820)
	if err == nil { t.Fatal("expected error") }
	if !strings.Contains(err.Error(), "some wg error") {
		t.Errorf("error should wrap wg stderr, got %v", err)
	}
}
```

- [ ] **Step 2: 运行，确认失败**

```bash
go test ./internal/wguard/ -run TestSetEndpoint
```

- [ ] **Step 3: 实现 SetEndpoint**

```go
// SetEndpoint runs `wg set <name> peer <pubKey> endpoint <ip>:<port>` (零停机).
func (c *WgExeController) SetEndpoint(name, pubKey string, ip netip.Addr, port int) error {
	endpoint := fmt.Sprintf("%s:%d", ip.String(), port)
	if _, err := c.run("wg.exe", "set", name, "peer", pubKey, "endpoint", endpoint); err != nil {
		return fmt.Errorf("wg set %s endpoint %s: %w", name, endpoint, err)
	}
	return nil
}
```

- [ ] **Step 4: 运行，确认通过 + commit**

```bash
go test -race ./internal/wguard/ -run TestSetEndpoint
git add internal/wguard/wgexe.go internal/wguard/wgexe_test.go
git commit -m "feat(wguard): WgExeController.SetEndpoint wg set 零停机热更新"
```

---

## Task 4: Discovery 简化（删 conf 读取）

**Files:**
- Modify: `internal/wguard/types.go`, `internal/wguard/discovery.go`, `internal/wguard/discovery_test.go`

**Interfaces:**
- Consumes: 现有 `parseServiceEntries`、`runner`、`realRunner`、`wireguardServicePrefix`
- Produces: `DiscoveredTunnel{Name, ServiceRunning}`（瘦身后）；`Scan()` 不再读 conf

- [ ] **Step 1: 改 `types.go` 的 DiscoveredTunnel**

```go
// DiscoveredTunnel is one row from Discovery.Scan (the "扫描隧道" button).
// 域名由用户手填（conf 经 DPAPI 加密读不到），scan 只负责发现隧道名 + 运行状态。
type DiscoveredTunnel struct {
	Name           string `json:"name"`
	ServiceRunning bool   `json:"serviceRunning"`
}
```

- [ ] **Step 2: 改 `discovery.go` — 删 conf 读取，Scan 简化**

`ServiceDiscovery` 删 `confRoot` 字段；`NewServiceDiscovery` 删 confRoot 装配；`Scan` 删 `readEndpointDomain` 调用；删 `readEndpointDomain` + `endpointHost` 整个函数。简化后：

```go
type ServiceDiscovery struct {
	run  runner
	log  *slog.Logger
}

func NewServiceDiscovery(log *slog.Logger) *ServiceDiscovery {
	if log == nil { log = slog.Default() }
	return &ServiceDiscovery{run: realRunner, log: log}
}

func (d *ServiceDiscovery) Scan() ([]DiscoveredTunnel, error) {
	out, err := d.run("sc.exe", "query", "type=", "service", "state=", "all")
	if err != nil {
		return nil, err
	}
	entries := parseServiceEntries(decode(out))
	res := make([]DiscoveredTunnel, 0, len(entries))
	for _, e := range entries {
		res = append(res, DiscoveredTunnel{
			Name:           strings.TrimPrefix(e.Name, wireguardServicePrefix),
			ServiceRunning: e.Running,
		})
	}
	return res, nil
}
```

删掉 `endpointHost`、`readEndpointDomain`。`bufio`/`path/filepath` import 若不再用则删。

- [ ] **Step 3: 更新 `discovery_test.go`**

现有 `TestScan_ListsWireGuardTunnels` 断言 `EndpointDomain`/`ConfReadable` —— 删这些断言，只保留 `Name`/`ServiceRunning`。删任何 `readEndpointDomain`/`endpointHost` 专属测试。若 discovery_test 用 `confRoot` 字段构造 `ServiceDiscovery`，改为不传该字段。

```go
// 改后的核心断言示例
res, err := sd.Scan()
if err != nil { t.Fatal(err) }
if len(res) != 1 || res[0].Name != "wg0" || !res[0].ServiceRunning {
	t.Errorf("got %+v", res)
}
```

- [ ] **Step 4: 运行 + commit**

```bash
go test -race ./internal/wguard/
git add internal/wguard/types.go internal/wguard/discovery.go internal/wguard/discovery_test.go
git commit -m "refactor(wguard): Discovery 瘦身 — 删 conf 读取，域名手填"
```

Expected: wguard 全测试绿（旧 watcher_test 此时还用旧 Restarter，未受影响；confRoot 字段移除后 core_test 若构造了 ServiceDiscovery 需同步——core_test 用 `wguard.NewServiceDiscovery(log)` 不传 confRoot，调用点不变，但若直接构造 struct 需改。检查 core_test：若构造 `{confRunner...}` 改为 `NewServiceDiscovery`）。

---

## Task 5: Watcher 完整重写（tick + pollOnceWith 全分支 + 锁 + safeTick）

**Files:**
- Modify: `internal/wguard/watcher.go`, `internal/wguard/watcher_test.go`（整体重写）

**Interfaces:**
- Consumes: Task 1-3 的 `TunnelController`（含 Status/Endpoints/SetEndpoint）、Task 4 的 `Discovery.Scan`、现有 `Resolver`、`config.WireGuardConfig`、`ServiceState`
- Produces: 新 `Watcher`（Options.ctrl + Options.discovery；删 prevIP；配置主导 tick；pollOnceWith 全分支；States/setState/getState/safeTick/loop/tick）；新 mock（`mockController`/`mockDiscovery`）

**关键参考**：spec §6 全文伪代码（[§6.1 字段](../specs/2026-08-03-wireguard-ddns-wg-hotupdate-design.md)、§6.2 tick、§6.3 pollOnceWith）。

- [ ] **Step 1: 重写 watcher.go —— Options/struct/New/loop/safeTick/States/setState/getState**

```go
package wguard

import (
	"log/slog"
	"sync"
	"time"

	"github.com/netswitcher/netswitcher/internal/config"
)

type Options struct {
	Cfg       func() *config.WireGuardConfig
	Resolver  Resolver
	Ctrl      TunnelController   // ✨替代 Restarter
	Discovery Discovery           // ✨新增（tick 用 Scan）
	Clock     func() time.Time
	Log       *slog.Logger
}

type Watcher struct {
	cfg       func() *config.WireGuardConfig
	resolver  Resolver
	ctrl      TunnelController
	discovery Discovery
	clock     func() time.Time
	log       *slog.Logger

	restartMu  sync.Mutex
	stateMu    sync.Mutex
	lastReconn map[string]time.Time
	states     map[string]TunnelState

	stop    chan struct{}
	stopped chan struct{}
}

func New(o Options) *Watcher {
	if o.Clock == nil { o.Clock = time.Now }
	if o.Log == nil { o.Log = slog.Default() }
	return &Watcher{
		cfg: o.Cfg, resolver: o.Resolver, ctrl: o.Ctrl, discovery: o.Discovery,
		clock: o.Clock, log: o.Log,
		lastReconn: map[string]time.Time{}, states: map[string]TunnelState{},
		stop: make(chan struct{}), stopped: make(chan struct{}),
	}
}

func (w *Watcher) Start() { go w.loop() }

func (w *Watcher) Stop() {
	select {
	case <-w.stop:
	default:
		close(w.stop)
	}
	<-w.stopped
}

func (w *Watcher) loop() {
	defer close(w.stopped)
	interval := 30 * time.Second
	if c := w.cfg(); c != nil && c.PollIntervalSeconds > 0 {
		interval = time.Duration(c.PollIntervalSeconds) * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-ticker.C:
			w.safeTick()
		}
	}
}

func (w *Watcher) safeTick() {
	defer func() {
		if r := recover(); r != nil {
			w.log.Error("watcher tick panicked; continuing next tick", "panic", r)
		}
	}()
	w.tick()
}

func (w *Watcher) States() []TunnelState {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	out := make([]TunnelState, 0, len(w.states))
	for _, st := range w.states {
		out = append(out, st)
	}
	return out
}

func (w *Watcher) setState(name string, st TunnelState) {
	w.stateMu.Lock()
	w.states[name] = st
	w.stateMu.Unlock()
}

func (w *Watcher) getState(name string) TunnelState {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	return w.states[name]
}
```

- [ ] **Step 2: 实现 tick（配置主导 + Scan 辅助，spec §6.2）**

```go
func (w *Watcher) tick() {
	c := w.cfg()
	if c == nil || !c.Enabled {
		return
	}
	discovered, err := w.discovery.Scan()
	if err != nil {
		w.log.Warn("scan failed; skipping tick", "err", err)
		return
	}
	dmap := map[string]bool{} // name → running
	for _, dt := range discovered {
		dmap[dt.Name] = dt.ServiceRunning
	}
	configured := map[string]bool{}
	for i := range c.Tunnels {
		t := &c.Tunnels[i]
		if !t.IsEnabled() {
			continue
		}
		configured[t.Name] = true
		w.pollOnceWith(t.Name, t.EndpointDomain, dmap, c.DnsServers, c.ReconnectCooldownSeconds)
	}
	// Scan 发现但未配置的 RUNNING 隧道：提示
	for _, dt := range discovered {
		if dt.ServiceRunning && !configured[dt.Name] {
			w.setState(dt.Name, TunnelState{
				Name: dt.Name, Domain: "", ServiceState: ServiceRunning,
				LastError: "发现未配置隧道（无域名，跳过）",
			})
		}
	}
}
```

- [ ] **Step 3: 实现 pollOnceWith（全分支，spec §6.3）**

```go
func (w *Watcher) pollOnceWith(name, domain string, dmap map[string]bool, dnsServers []string, cooldownSec int) {
	w.restartMu.Lock()
	defer w.restartMu.Unlock()

	st := TunnelState{Name: name, Domain: domain}

	// (a) 服务状态从 dmap（Scan 结果）
	running, known := dmap[name]
	if !known {
		st.ServiceState = ServiceMissing
		st.LastError = "隧道服务未安装"
		w.setState(name, st)
		return
	}
	if !running {
		st.ServiceState = ServiceStopped
		st.LastError = "已断开（跳过监控）"
		w.setState(name, st)
		return
	}
	st.ServiceState = ServiceRunning

	// (b) 域名
	if domain == "" {
		st.LastError = "无域名，跳过"
		w.setState(name, st)
		return
	}

	// (c) 读端点（基准）— wg show，慢调用，restartMu 不在 stateMu
	ep, err := w.ctrl.Endpoints(name)
	if err != nil {
		st.LastError = "读取端点失败: " + err.Error()
		w.setState(name, st)
		return
	}
	st.CurrentIP = ep.IP.String()

	// (d) 解析域名 — DNS，慢调用
	newIP, rerr := w.resolver.Resolve(domain, dnsServers)
	if rerr != nil {
		st.LastError = "DNS 解析失败: " + rerr.Error()
		w.setState(name, st)
		return
	}

	// (e) 比较 + 冷却
	if newIP == ep.IP {
		w.setState(name, st) // 无变化
		return
	}
	now := w.clock()
	w.stateMu.Lock()
	if last, ok := w.lastReconn[name]; ok && now.Sub(last) < time.Duration(cooldownSec)*time.Second {
		w.stateMu.Unlock()
		st.LastError = "冷却中，跳过本次重连"
		w.setState(name, st)
		return
	}
	w.stateMu.Unlock()

	// (f) 热更新 — wg set，慢调用
	if serr := w.ctrl.SetEndpoint(name, ep.PublicKey, newIP, ep.Port); serr != nil {
		st.LastError = "热更新失败: " + serr.Error()
		w.setState(name, st)
		return
	}

	// (g) 成功 bookkeeping
	w.stateMu.Lock()
	cur := w.states[name]
	w.lastReconn[name] = now
	st.LastReconnectAt = now
	st.ReconnectCount = cur.ReconnectCount + 1
	st.CurrentIP = newIP.String()
	st.LastError = ""
	w.states[name] = st
	w.stateMu.Unlock()
}
```

- [ ] **Step 4: 重写 watcher_test.go —— 新 mock + 全分支测试**

整体重写（删旧 mockRestarter/旧 prevIP 测试）。新 mock：

```go
type mockController struct {
	mu       sync.Mutex
	state    ServiceState
	endpoint Endpoint
	epErr    error
	sets     int
	setFail  error
}
func (m *mockController) Status(string) (ServiceState, error) {
	m.mu.Lock(); defer m.mu.Unlock()
	return m.state, nil
}
func (m *mockController) Endpoints(string) (Endpoint, error) {
	m.mu.Lock(); defer m.mu.Unlock()
	return m.endpoint, m.epErr
}
func (m *mockController) SetEndpoint(name, pub string, ip netip.Addr, port int) error {
	m.mu.Lock(); defer m.mu.Unlock()
	m.sets++
	return m.setFail
}
func (m *mockController) count() int { m.mu.Lock(); defer m.mu.Unlock(); return m.sets }

type mockDiscovery struct {
	outs  []DiscoveredTunnel
	err   error
}
func (d *mockDiscovery) Scan() ([]DiscoveredTunnel, error) { return d.outs, d.err }

// mockResolver / fakeClock 沿用旧版（watcher_test.go 原 mockResolver/fakeClock 保留）
```

`newTestWatcher` helper（返回 w, resolver, ctrl, clk；配置 wg0 + home.example.com）：

```go
func newTestWatcher(t *testing.T) (*Watcher, *mockResolver, *mockController, *fakeClock) {
	t.Helper()
	rr := &mockResolver{ip: "2.2.2.2"}
	ctrl := &mockController{
		state:    ServiceRunning,
		endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820},
	}
	clk := &fakeClock{}
	cfg := &config.WireGuardConfig{
		Enabled: true, PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
		DnsServers: []string{"223.5.5.5"},
		Tunnels:    []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com"}},
	}
	w := New(Options{
		Cfg:       func() *config.WireGuardConfig { return cfg },
		Resolver:  rr,
		Ctrl:      ctrl,
		Discovery: &mockDiscovery{outs: []DiscoveredTunnel{{Name: "wg0", ServiceRunning: true}}},
		Clock:     clk.now,
		Log:       slog.Default(),
	})
	return w, rr, ctrl, clk
}
```

测试用例（每分支一测，调 `w.pollOnceWith(name, domain, dmap, dns, cooldown)` 直接注入 dmap）：

```go
func TestPoll_RunningIPChange_SetEndpoint(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 1 { t.Fatalf("expected 1 SetEndpoint, got %d", ctrl.count()) }
	if got := w.States()[0].CurrentIP; got != "2.2.2.2" { t.Errorf("currentIP=%s", got) }
	if got := w.States()[0].ReconnectCount; got != 1 { t.Errorf("count=%d", got) }
}

func TestPoll_RunningNoChange_NoSet(t *testing.T) {
	w, rr, ctrl, _ := newTestWatcher(t)
	rr.set("1.1.1.1", nil) // 同 ep.IP
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 { t.Fatalf("expected 0 SetEndpoint, got %d", ctrl.count()) }
}

func TestPoll_Stopped_Skipped(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": false}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 { t.Fatal("stopped must not SetEndpoint") }
	if got := w.States()[0].LastError; got == "" { t.Error("expected stopped LastError") }
}

func TestPoll_Missing_Skipped(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 { t.Fatal("missing must not SetEndpoint") }
}

func TestPoll_NoDomain_Skipped(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.pollOnceWith("wg0", "", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 { t.Fatal("no-domain must not SetEndpoint") }
}

func TestTick_UnconfiguredDiscovered_Hint(t *testing.T) {
	rr := &mockResolver{ip: "2.2.2.2"}
	ctrl := &mockController{state: ServiceRunning, endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820}}
	cfg := &config.WireGuardConfig{Enabled: true, DnsServers: []string{"8.8.8.8"}} // 无 tunnels
	w := New(Options{
		Cfg: func() *config.WireGuardConfig { return cfg }, Resolver: rr, Ctrl: ctrl,
		Discovery: &mockDiscovery{outs: []DiscoveredTunnel{{Name: "wg9", ServiceRunning: true}}},
		Clock: (&fakeClock{}).now, Log: slog.Default(),
	})
	w.tick()
	st := w.States()[0]
	if st.Name != "wg9" || st.LastError == "" { t.Errorf("expected unconfigured hint, got %+v", st) }
}

func TestPoll_Cooldown_SkipsSet(t *testing.T) {
	w, _, ctrl, clk := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60) // set #1
	if ctrl.count() != 1 { t.Fatal("first set") }
	clk.add(10 * time.Second) // < 60s
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 1 { t.Fatal("cooldown should block") }
	if got := w.States()[0].LastError; got == "" { t.Error("expected cooldown LastError") }
}

func TestPoll_DNSFail_SkipsSet(t *testing.T) {
	w, rr, ctrl, _ := newTestWatcher(t)
	rr.set("", errors.New("dns down"))
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 { t.Fatal("dns fail must not SetEndpoint") }
}

func TestPoll_EndpointsFail_SkipsSet(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	ctrl.epErr = errors.New("wg show failed")
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 { t.Fatal("endpoints fail must not SetEndpoint") }
}

func TestPoll_SetFail_NoCountInc(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	ctrl.setFail = errors.New("wg set failed")
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 1 { t.Fatal("attempted") } // 调用了但失败
	if got := w.States()[0].ReconnectCount; got != 0 { t.Errorf("count should stay 0, got %d", got) }
	if got := w.States()[0].LastError; got == "" { t.Error("expected failure LastError") }
}
```

- [ ] **Step 5: 移植锁不变量测试（States 不阻塞 SetEndpoint）+ safeTick**

`blockingController`（Endpoints 立即返回；SetEndpoint 阻塞）：

```go
type blockingController struct {
	state    ServiceState
	endpoint Endpoint
	started  chan struct{}
	release  chan struct{}
	sets     int
}
func (b *blockingController) Status(string) (ServiceState, error) { return b.state, nil }
func (b *blockingController) Endpoints(string) (Endpoint, error) { return b.endpoint, nil }
func (b *blockingController) SetEndpoint(string, string, netip.Addr, int) error {
	close(b.started)
	<-b.release
	b.sets++
	return nil
}

func TestStates_NotBlockedBySetEndpoint(t *testing.T) {
	ctrl := &blockingController{
		state: ServiceRunning,
		endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820},
		started: make(chan struct{}), release: make(chan struct{}),
	}
	rr := &mockResolver{ip: "2.2.2.2"} // 与 ep.IP 不同 → 触发 SetEndpoint
	clk := &fakeClock{}
	cfg := &config.WireGuardConfig{Enabled: true, PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
		DnsServers: []string{"8.8.8.8"}, Tunnels: []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com"}}}
	w := New(Options{
		Cfg: func() *config.WireGuardConfig { return cfg }, Resolver: rr, Ctrl: ctrl,
		Discovery: &mockDiscovery{outs: []DiscoveredTunnel{{Name: "wg0", ServiceRunning: true}}},
		Clock: clk.now, Log: slog.Default(),
	})
	pollDone := make(chan struct{})
	go func() { defer close(pollDone); w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60) }()
	select {
	case <-ctrl.started:
	case <-time.After(2 * time.Second):
		close(ctrl.release); <-pollDone
		t.Fatal("never entered SetEndpoint")
	}
	statesDone := make(chan []TunnelState, 1)
	go func() { statesDone <- w.States() }()
	select {
	case got := <-statesDone:
		if got == nil { t.Error("nil snapshot") }
	case <-time.After(2 * time.Second):
		close(ctrl.release); <-pollDone
		t.Fatal("States() blocked while SetEndpoint held restartMu")
	}
	close(ctrl.release); <-pollDone
	if ctrl.sets != 1 { t.Errorf("expected 1 set, got %d", ctrl.sets) }
}
```

`safeTick` panic 测试保留（改 mock 为新接口）：

```go
type panicResolver struct{}
func (p *panicResolver) Resolve(string, []string) (netip.Addr, error) { panic("boom") }

func TestSafeTick_RecoversFromPanic(t *testing.T) {
	w := New(Options{
		Cfg: func() *config.WireGuardConfig {
			return &config.WireGuardConfig{Enabled: true, DnsServers: []string{"8.8.8.8"},
				Tunnels: []config.WGTunnel{{Name: "wg0", EndpointDomain: "x.example.com"}}}
		},
		Resolver: &panicResolver{},
		Ctrl: &mockController{state: ServiceRunning, endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820}},
		Discovery: &mockDiscovery{outs: []DiscoveredTunnel{{Name: "wg0", ServiceRunning: true}}},
		Clock: (&fakeClock{}).now, Log: slog.Default(),
	})
	w.safeTick() // panic 不传播即通过
}
```

> **临时双存注意**：旧 `Options.Restarter`/`ServiceRestarter` 此时已被新 `Ctrl` 替换；`core.go`（Task 7 才改）此刻编译会断（仍传 `Restarter`）。**本任务后 core 包暂不编译**，预期 —— Task 7 修复。wguard 包自身测试须全绿。

- [ ] **Step 6: 运行 wguard 测试 + commit**

```bash
go test -race ./internal/wguard/
git add internal/wguard/watcher.go internal/wguard/watcher_test.go
git commit -m "refactor(wguard): Watcher 重写 — 配置主导+Scan 辅助+wg show 基准+全分支(删 prevIP)"
```

Expected: wguard 全测试绿。core 暂断（Task 7 修）。

---

## Task 6: ManualReconnect 热更新语义

**Files:**
- Modify: `internal/wguard/watcher.go`, `internal/wguard/watcher_test.go`

**Interfaces:**
- Consumes: Task 5 的 `Watcher`、`TunnelController`（Status/Endpoints/SetEndpoint）、`Resolver`
- Produces: `ManualReconnect(name) error`（手动热更新，忽略冷却）—— core.WireGuardReconnect（Task 7）依赖

**参考**：spec §6.4 伪代码。

- [ ] **Step 1: 写失败测试**

```go
func TestManualReconnect_HotUpdate(t *testing.T) {
	w, rr, ctrl, _ := newTestWatcher(t)
	rr.set("3.3.3.3", nil)
	if err := w.ManualReconnect("wg0"); err != nil { t.Fatal(err) }
	if ctrl.count() != 1 { t.Fatalf("expected 1 SetEndpoint, got %d", ctrl.count()) }
	if got := w.States()[0].CurrentIP; got != "3.3.3.3" { t.Errorf("currentIP=%s", got) }
	if got := w.States()[0].ReconnectCount; got != 1 { t.Errorf("count=%d", got) }
	if got := w.States()[0].LastError; got != "" { t.Errorf("error should clear, got %q", got) }
}

func TestManualReconnect_IgnoresCooldown(t *testing.T) {
	w, _, ctrl, clk := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	clk.add(1 * time.Second) // 远小于 cooldown
	if err := w.ManualReconnect("wg0"); err != nil { t.Fatal(err) }
	if ctrl.count() != 2 { t.Fatalf("manual must ignore cooldown, got %d", ctrl.count()) }
}

func TestManualReconnect_NotRunning_Error(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	ctrl.state = ServiceStopped
	if err := w.ManualReconnect("wg0"); err == nil { t.Fatal("expected error when not running") }
	if ctrl.count() != 0 { t.Fatal("must not SetEndpoint") }
}

func TestManualReconnect_NoDomain_Error(t *testing.T) {
	w, _, _, _ := newTestWatcher(t)
	if err := w.ManualReconnect("wg_no_domain"); err == nil { t.Fatal("expected error for no domain") }
}
```

- [ ] **Step 2: 运行，确认失败**

- [ ] **Step 3: 实现 ManualReconnect（spec §6.4）**

```go
func (w *Watcher) ManualReconnect(name string) error {
	w.restartMu.Lock()
	defer w.restartMu.Unlock()

	c := w.cfg()
	domain := ""
	if c != nil {
		for i := range c.Tunnels {
			if c.Tunnels[i].Name == name {
				domain = c.Tunnels[i].EndpointDomain
			}
		}
	}
	if domain == "" {
		return fmt.Errorf("未配置域名，无法重连: %s", name)
	}

	svcState, _ := w.ctrl.Status(name)
	if svcState != ServiceRunning {
		return fmt.Errorf("隧道未运行，无法热更新: %s (state=%s)", name, svcState)
	}
	ep, err := w.ctrl.Endpoints(name)
	if err != nil {
		return fmt.Errorf("读取端点失败: %w", err)
	}
	newIP, err := w.resolver.Resolve(domain, c.DnsServers)
	if err != nil {
		return fmt.Errorf("DNS 解析失败: %w", err)
	}
	if err := w.ctrl.SetEndpoint(name, ep.PublicKey, newIP, ep.Port); err != nil {
		w.stateMu.Lock()
		cur := w.states[name]
		cur.LastError = "手动热更新失败: " + err.Error()
		w.states[name] = cur
		w.stateMu.Unlock()
		return err
	}

	now := w.clock()
	w.stateMu.Lock()
	cur := w.states[name]
	w.lastReconn[name] = now
	w.states[name] = TunnelState{
		Name: name, Domain: domain, ServiceState: ServiceRunning,
		CurrentIP: newIP.String(), LastReconnectAt: now,
		ReconnectCount: cur.ReconnectCount + 1, LastError: "",
	}
	w.stateMu.Unlock()
	return nil
}
```

（`fmt` import 加入 watcher.go。）

- [ ] **Step 4: 运行 + commit**

```bash
go test -race ./internal/wguard/
git add internal/wguard/watcher.go internal/wguard/watcher_test.go
git commit -m "refactor(wguard): ManualReconnect 改手动热更新语义(忽略冷却,零停机)"
```

---

## Task 7: core 装配 + 删旧 Restarter/ServiceRestarter

**Files:**
- Modify: `internal/core/core.go`, `internal/core/core_test.go`
- Delete: `internal/wguard/restarter.go`, `internal/wguard/restarter_test.go`

**Interfaces:**
- Consumes: Task 1-6 的 `WgExeController`、`NewWgExeController`、`DefaultWgExePath`、`ServiceDiscovery`、新 `Watcher`
- Produces: core 装配 wg.exe 探测 + WgExeController + discovery；`Options.WgController`/`WgDiscovery`（注入缝）；`StatusResponse.WireGuardError`；`wgDisabledReason`

**参考**：spec §5.3（路径探测）、§5.5（StatusResponse）、§4.3（生命周期）。

- [ ] **Step 1: 改 core.go Options + StatusResponse + Core 字段**

```go
type Options struct {
	// ... 现有字段
	WgResolver  wguard.Resolver
	WgController wguard.TunnelController   // ✨替代 WgRestarter
	WgDiscovery wguard.Discovery
	WgPathFinder wguard.PathFinder         // ✨新增，测试注入；nil → wguard.DefaultWgExePath
}

type StatusResponse struct {
	// ... 现有字段
	WireGuard      []wguard.TunnelState `json:"wireguard,omitempty"`
	WireGuardError string               `json:"wireguardError,omitempty"` // ✨新
}
```

> **注意**：`PathFinder`（类型）与 `DefaultWgExePath`（函数）已在 Task 1 导出，core 直接引用 `wguard.PathFinder` / `wguard.DefaultWgExePath`。

Core 加字段：
```go
type Core struct {
	// ... 现有
	wgDisabledReason string   // ✨新：wg.exe 缺失原因（空=正常）
}
```

- [ ] **Step 2: 改 core.New —— wg.exe 探测 + 装配**

替换现有 wguard 装配段（core.go 原 resolver/restarter 装配）：

```go
resolver := opts.WgResolver
if resolver == nil { resolver = wguard.NewDNSResolver(log) }

finder := opts.WgPathFinder
if finder == nil { finder = wguard.DefaultWgExePath }

var wgWatcher *wguard.Watcher
var wgReason string
if wgPath := finder(); wgPath == "" {
	log.Warn("wg.exe not found; WireGuard auto-reconnect disabled")
	wgReason = "未检测到 wg.exe，自动重连不可用，请安装官方 WireGuard"
} else {
	ctrl := opts.WgController
	if ctrl == nil { ctrl = wguard.NewWgExeController(log) }
	disc := opts.WgDiscovery
	if disc == nil { disc = wguard.NewServiceDiscovery(log) }
	wgWatcher = wguard.New(wguard.Options{
		Cfg: func() *config.WireGuardConfig {
			c.mu.Lock(); defer c.mu.Unlock()
			if c.cfg == nil { return nil }
			return c.cfg.WireGuard
		},
		Resolver:  resolver,
		Ctrl:      ctrl,
		Discovery: disc,
		Log:       log,
	})
}
c.wguard = wgWatcher
c.wgDisabledReason = wgReason
```

- [ ] **Step 3: 改 applyOnce / Status —— 填 WireGuardError**

`applyOnce`（core.go:271-284 附近）：
```go
st := StatusResponse{ /* 现有字段 */ }
if c.wgDisabledReason != "" {
	st.WireGuardError = c.wgDisabledReason
}
if c.wguard != nil {
	st.WireGuard = c.wguard.States()
}
```
`Status()` fallback（core.go:404-414）同样加 `WireGuardError = c.wgDisabledReason`。

- [ ] **Step 4: 删旧 Restarter 文件 + interface**

从 `types.go` 删 `Restarter` interface（删 `ServiceRestarter` 后无人实现/引用，是 dead code）。`ServiceState` 常量保留（`TunnelController.Status` 仍返回）。

```bash
git rm internal/wguard/restarter.go internal/wguard/restarter_test.go
```

`fakeRunner`/`scOut`/`isMissing`/`svc`/`realRunner`/`decode` 原在 restarter.go —— **搬**到 wgexe.go（`isMissing`/`svc`/`realRunner`/`decode` 已在 Task 1 引用；`fakeRunner`/`scOut` 已在 restarter_test，搬到 wgexe_test.go 顶部）。确认 `decode`/`realRunner` 的 import（`bytes`/`os/exec`/`unicode/utf8`/`winutil`/`simplifiedchinese`）在 wgexe.go 完整。

- [ ] **Step 5: 写 core 装配测试**

```go
func TestCore_WgExeMissing_NoWatcher_PlusError(t *testing.T) {
	// 用 opts.WgPathFinder 注入返回 "" → watcher 不启动 + reason 填充
	c := newTestCore(t, Options{WgPathFinder: func() string { return "" }})
	if c.wguard != nil { t.Error("watcher must be nil when wg.exe missing") }
	if c.wgDisabledReason == "" { t.Error("expected disabled reason") }
	st := c.Status()
	if st.WireGuardError == "" { t.Error("StatusResponse.WireGuardError should be set") }
}

func TestCore_WgExePresent_NormalAssembly(t *testing.T) {
	c := newTestCore(t, Options{
		WgPathFinder: func() string { return `C:\wg.exe` },
		WgController: &wguardMock{},      // 注入 fake controller 避免真 exec
		WgDiscovery:  &wguardDiscMock{},
	})
	if c.wguard == nil { t.Error("watcher must assemble") }
	if c.wgDisabledReason != "" { t.Error("no reason expected") }
}
```

（`newTestCore` helper 若不存在，沿用现有 core_test 的构造模式；`wguardMock`/`wguardDiscMock` 实现 `wguard.TunnelController`/`wguard.Discovery`，core_test 包不能引用 wguard 的 unexported mock，须在本包内定义。）

- [ ] **Step 6: 全量编译 + 测试 + commit**

```bash
go build ./...
go test -race ./internal/wguard/ ./internal/core/
git add -A
git commit -m "refactor(core): wg.exe 探测装配+WireGuardError; 删旧 Restarter/ServiceRestarter"
```

Expected: 全包编译通过、测试绿。此时整个后端 wg.exe 路线就绪。

---

## Task 8: appapi + Wails 绑定（GetWireGuardStatus 返 struct + models.ts）

**Files:**
- Modify: `appapi/appapi.go`, `frontend/wailsjs/go/models.ts`

**Interfaces:**
- Consumes: Task 7 的 `StatusResponse.WireGuardError`、Task 4 的 `DiscoveredTunnel` 瘦身
- Produces: `GetWireGuardStatus() (wguard.StatusSnapshot, error)`；前端 `StatusSnapshot`/`wireguardError` 类型

- [ ] **Step 1: wguard.StatusSnapshot + core.WireGuardSnapshot + appapi 透传**

`internal/wguard/types.go` 加（on-mount 初始 states + 全局 error）：

```go
// StatusSnapshot 是 WireGuard 页 on-mount 的初始载荷：states + 全局 error
// （wg.exe 缺失等）。供 core.WireGuardSnapshot 透传给前端。
type StatusSnapshot struct {
	States []TunnelState `json:"states,omitempty"`
	Error  string        `json:"error,omitempty"`
}
```

`internal/core/core.go` 加方法（复用 Task 7 的 `wgDisabledReason`）：

```go
func (c *Core) WireGuardSnapshot() wguard.StatusSnapshot {
	if c.wgDisabledReason != "" {
		return wguard.StatusSnapshot{Error: c.wgDisabledReason}
	}
	if c.wguard == nil {
		return wguard.StatusSnapshot{}
	}
	return wguard.StatusSnapshot{States: c.wguard.States()}
}
```

`appapi/appapi.go` 改 `GetWireGuardStatus` 返回 `wguard.StatusSnapshot`：

```go
func (a *API) GetWireGuardStatus() (wguard.StatusSnapshot, error) {
	if a.eng == nil {
		return wguard.StatusSnapshot{}, errEngine
	}
	return a.eng.WireGuardSnapshot(), nil
}
```

- [ ] **Step 2: models.ts —— 同步**

`DiscoveredTunnel` 瘦身：
```ts
export interface DiscoveredTunnel {
  name: string;
  serviceRunning: boolean;
}
```
`StatusResponse` 加字段：
```ts
export interface StatusResponse {
  // ... 现有
  wireguard?: TunnelState[];
  wireguardError?: string;
}
```
加新类型：
```ts
export interface StatusSnapshot {
  states?: TunnelState[];
  error?: string;
}
```

- [ ] **Step 3: API.d.ts / API.js —— GetWireGuardStatus 返回类型更新**

`API.d.ts`：`GetWireGuardStatus` 返回 `Promise<StatusSnapshot>`（import 加 StatusSnapshot）。`API.js` 函数体不变（透传）。其余 3 方法（ScanTunnels 返回 `DiscoveredTunnel[]` 形态变但签名引用类型，无需改声明；ReconnectTunnel/SaveWireGuardConfig 不变）。

- [ ] **Step 4: 验证 + commit**

```bash
go build ./...
cd frontend && npm run check   # 基线 15e/18w，零新增
git add appapi/appapi.go internal/core/core.go internal/wguard/types.go frontend/wailsjs/go/models.ts frontend/wailsjs/go/appapi/API.d.ts
git commit -m "feat(appapi): GetWireGuardStatus 返回 StatusSnapshot; models.ts 加 wireguardError+瘦身 DiscoveredTunnel"
```

---

## Task 9: 前端 — wireguard-form.ts + WireGuard.svelte 重构

**Files:**
- Create: `frontend/src/lib/wireguard-form.ts`
- Rewrite: `frontend/src/pages/WireGuard.svelte`

**Interfaces:**
- Consumes: Task 8 的 `StatusSnapshot`/`wireguardError`/瘦身 `DiscoveredTunnel`、现有 `api`（[ipc.ts](../../../frontend/src/lib/ipc.ts)）、Profiles 的 dirty 模式（[Profiles.svelte:84-108](../../../frontend/src/pages/Profiles.svelte:84)）
- Produces: 重构后的 WireGuard 页面（配置竖排 + 移除 disabled + dirty pip + 边界状态推导 + wg.exe 缺失横幅）

**参考**：spec §7 全文。

- [ ] **Step 1: 新建 wireguard-form.ts（norm + isDirty 纯函数）**

```ts
import type { WireGuardConfig, WGTunnel } from "../../wailsjs/go/models";

export interface TunnelDraft {
  name: string;
  endpointDomain: string;
  enabled: boolean;
}
export interface FormState {
  enabled: boolean;
  poll: number;
  cooldown: number;
  dns: string;            // 逗号分隔字符串（input 形态）
  tunnels: TunnelDraft[];
}

export function cfgToForm(wg: WireGuardConfig | undefined | null): FormState {
  return {
    enabled: !!wg?.enabled,
    poll: wg?.pollIntervalSeconds ?? 30,
    cooldown: wg?.reconnectCooldownSeconds ?? 60,
    dns: (wg?.dnsServers ?? ["223.5.5.5", "119.29.29.29"]).join(","),
    tunnels: (wg?.tunnels ?? []).map((t) => ({
      name: t.name,
      endpointDomain: t.endpointDomain,
      enabled: t.enabled ?? true,
    })),
  };
}

// norm: 归一两侧避免假阳性 dirty（Profiles.svelte:84 同款 bug）
function norm(f: FormState): string {
  const dns = f.dns.split(",").map((s) => s.trim()).filter(Boolean).join(",");
  const tunnels = f.tunnels
    .filter((t) => t.name.trim())
    .map((t) => `${t.name.trim()}|${t.endpointDomain.trim()}|${t.enabled ? 1 : 0}`);
  return JSON.stringify({
    enabled: !!f.enabled,
    poll: Number(f.poll) || 30,
    cooldown: Number(f.cooldown) || 60,
    dns,
    tunnels,
  });
}

export function isDirty(a: FormState | null, b: FormState | null): boolean {
  if (!a || !b) return false;
  return norm(a) !== norm(b);
}
```

- [ ] **Step 2: 重写 WireGuard.svelte（关键骨架）**

```svelte
<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../lib/ipc";
  import { cfgToForm, isDirty, type FormState } from "../lib/wireguard-form";
  import type { StatusResponse, TunnelState, DiscoveredTunnel } from "../../wailsjs/go/models";

  export let status: StatusResponse | null = null;

  let form: FormState = cfgToForm(null);
  let saved: FormState | null = null;        // dirty 基准
  let discovered: DiscoveredTunnel[] = [];
  let busy = false; let scanning = false; let err = "";

  // status 推送未到时的 on-mount 兜底（来自 getWireGuardStatus 快照）
  let initialTunnels: TunnelState[] = [];
  let initialError = "";

  $: dirty = isDirty(form, saved);
  $: wgError = status?.wireguardError ?? initialError;
  $: liveTunnels = status?.wireguard ?? initialTunnels;

  $: stateLabel = (t: TunnelState): { text: string; cls: string } => {
    if (t.serviceState === "missing") return { text: "未安装", cls: "bad" };
    if (t.serviceState === "stopped") return { text: "已断开（跳过监控）", cls: "dim" };
    // running
    if (!t.domain) return { text: "无域名，跳过", cls: "warn" };
    if (t.lastError) {
      if (t.lastError.includes("冷却")) return { text: t.lastError, cls: "warn" };
      return { text: t.lastError, cls: "bad" };
    }
    return { text: `监控中 · IP=${t.currentIP || "—"} · 重连 ${t.reconnectCount} 次`, cls: "good" };
  };

  async function load() {
    err = "";
    try {
      const cfg = await api.getConfig();
      form = cfgToForm(cfg.wireguard);
      saved = cfgToForm(cfg.wireguard);
      const snap = await api.getWireGuardStatus();
      initialTunnels = snap.states ?? [];
      initialError = snap.error ?? "";
      discovered = await api.scanTunnels().catch(() => []);
    } catch (e: any) { err = e?.message ?? String(e); }
  }

  async function scan() {
    scanning = true; err = "";
    try {
      discovered = await api.scanTunnels();
      const have = new Set(form.tunnels.map((t) => t.name));
      const next = [...form.tunnels];
      for (const d of discovered)
        if (!have.has(d.name)) next.push({ name: d.name, endpointDomain: "", enabled: true });
      form = { ...form, tunnels: next };
    } catch (e: any) { err = e?.message ?? String(e); }
    finally { scanning = false; }
  }

  async function save() {
    if (!dirty) return;
    busy = true; err = "";
    try {
      const wg: WireGuardConfig = {
        enabled: form.enabled,
        pollIntervalSeconds: Number(form.poll) || 30,
        reconnectCooldownSeconds: Number(form.cooldown) || 60,
        dnsServers: form.dns.split(",").map((s) => s.trim()).filter(Boolean),
        tunnels: form.tunnels
          .filter((t) => t.name && t.endpointDomain)
          .map((t) => ({ name: t.name, endpointDomain: t.endpointDomain, enabled: t.enabled })),
      };
      await api.saveWireGuardConfig(wg);
      saved = JSON.parse(JSON.stringify(form));   // 重置 dirty
    } catch (e: any) { err = e?.message ?? String(e); }
    finally { busy = false; }
  }

  async function reconnect(name: string) {
    try { await api.reconnectTunnel(name); } catch (e: any) { err = e?.message ?? String(e); }
  }

  function addRow() { form = { ...form, tunnels: [...form.tunnels, { name: "", endpointDomain: "", enabled: true }] }; }
  function removeRow(i: number) { form = { ...form, tunnels: form.tunnels.filter((_, idx) => idx !== i) }; }

  onMount(load);
</script>
```

模板（配置区竖排 + 无 disabled + dirty pip + 缺失横幅 + 状态区推导）：

```svelte
<div class="page">
  <h2>WireGuard DDNS 自动重连</h2>
  <p class="muted">监控隧道 Endpoint 域名 IP，变化时零停机热更新（wg set），DDNS 变更无需重连。</p>

  {#if wgError}
    <div class="banner bad">⚠ {wgError}</div>
  {/if}

  <section class="card">
    <label class="row"><input type="checkbox" bind:checked={form.enabled} /> 启用自动重连</label>
    <div class="vfield"><label>轮询间隔(秒)</label>
      <input type="number" min="10" max="3600" bind:value={form.poll} /></div>
    <div class="vfield"><label>重连冷却(秒)</label>
      <input type="number" min="0" max="3600" bind:value={form.cooldown} /></div>
    <div class="vfield"><label>DNS 服务器(逗号分隔)</label>
      <input type="text" bind:value={form.dns} /></div>
  </section>

  <section class="card">
    <div class="card-head"><strong>监控的隧道</strong>
      <div><button on:click={scan} disabled={scanning}>{scanning ? "扫描中…" : "扫描隧道"}</button>
      <button on:click={addRow}>新增</button></div></div>
    {#each form.tunnels as row, i}
      <div class="tun-row">
        <input placeholder="隧道名 wg0" bind:value={row.name} />
        <input placeholder="域名 home.example.com" bind:value={row.endpointDomain} />
        <label><input type="checkbox" bind:checked={row.enabled} />启用</label>
        <button class="ghost" on:click={() => removeRow(i)}>删除</button>
      </div>
    {/each}
    {#if discovered.length}
      <div class="muted small">扫描到：{discovered.map((d) => d.name).join("、")}</div>
    {/if}
  </section>

  <section class="card">
    <div class="card-head"><strong>实时状态</strong></div>
    {#each liveTunnels as t}
      <div class="state-row">
        <span class="name">{t.name}</span>
        <span class="pill {stateLabel(t).cls}">{stateLabel(t).text}</span>
        {#if t.lastReconnectAt}<span class="muted small">上次重连 {t.lastReconnectAt}</span>{/if}
        {#if t.serviceState === 'running' && t.domain}
          <button on:click={() => reconnect(t.name)}>立即重连</button>{/if}
      </div>
    {:else}
      <div class="muted">{wgError ? "自动重连不可用" : "暂无数据（启用并保存后开始监控）"}</div>
    {/each}
  </section>

  {#if err}<div class="err">{err}</div>{/if}
  <div class="actions">
    {#if dirty}<span class="unsaved-pip">有未保存的修改</span>{/if}
    <button class="primary" on:click={save} disabled={!dirty || busy}>{busy ? "保存中…" : "保存"}</button>
  </div>
</div>
```

样式：删 `.grid`/`.span2`；加 `.vfield { margin-top: 10px; } .vfield label { display:block; font-size:13px; }`；`.unsaved-pip`/`.banner.bad`/`.pill.{good,warn,dim,bad}` 沿用 Profiles/app 的现有变量（`--good`/`--warn`/`--text-dim`/`--bad`，缺则在该 `<style>` 内补）。

- [ ] **Step 3: 验证 + commit**

```bash
cd frontend && npm run check   # 零新增 error/warning
npm run build                   # 通过
git add frontend/src/lib/wireguard-form.ts frontend/src/pages/WireGuard.svelte
git commit -m "feat(ui): WireGuard 页重构 — 竖排/常可编辑/dirty 保存提示/边界状态推导/wg.exe 缺失横幅"
```

---

## Task 10: 文档（USER-MANUAL §14 + README）

**Files:**
- Modify: `docs/USER-MANUAL.md`, `README.md`

**参考**：spec §7.6。

- [ ] **Step 1: 改写 USER-MANUAL §14**

按 spec §7.6 五点改写：§14.1 域名手填 + 扫描发现；§14.2 新状态表（监控中/断开/未安装/无域名/冷却/错误/未配置提示）；§14.3 手动重连=热更新（零停机；隧道卡死用 WG 自带 UI）；§14.4 限制（wg.exe 硬依赖 / 端口复用 / 多 peer 取首）；§14.5 真机验证清单（改 A 记录触发热更新观察 0 停机 + wg.exe 缺失横幅 + STOPPED 跳过）。

- [ ] **Step 2: 改 README WireGuard 特性行**

改为「🔁 WireGuard DDNS：监控 Endpoint 域名 IP 变化，零停机热更新（wg set），DDNS 变更无需手动重连」。

- [ ] **Step 3: commit**

```bash
git add docs/USER-MANUAL.md README.md
git commit -m "docs: WireGuard wg.exe 热更新 — §14 改写 + README 特性行"
```

---

## Task 11: 全量回归 + finishing

**Files:** 无（验证 + 可选 finishing-a-development-branch）

- [ ] **Step 1: 后端全量**

```bash
go test -race ./...
```
Expected: 全包绿（config/core/ifacemgr/ipc/netwatch/routeengine/service/updater/wguard）。

- [ ] **Step 2: 前端全量**

```bash
cd frontend && npm run check && npm run build
```
Expected: 15e/18w 基线零新增 + build 成功。

- [ ] **Step 3: 整分支审查（subagent-driven-development 末尾）**

dispatch final code-reviewer（`superpowers:requesting-code-review`，opus 模型），review package = `git merge-base master..HEAD` → HEAD。处理 findings（Critical/Important 修，Minor triage）。

- [ ] **Step 4: finishing-a-development-branch**

测试绿 + 审查通过后，invoke `superpowers:finishing-a-development-branch`，向用户呈现 4 选项（本地合并 / PR / 保留 / 丢弃）。**不擅自 push 或合并**。

---

## Self-Review

**1. Spec coverage**（逐 spec 章节 → task）：
- §3 技术决策 → Task 1（接口/路径探测）+ Task 5（基准换源）✓
- §5 接口模型 → Task 1（TunnelController/Endpoint）+ Task 4（DiscoveredTunnel 瘦身）+ Task 7（StatusResponse.WireGuardError）✓
- §6 Watcher → Task 5（tick/pollOnceWith/锁/safeTick）+ Task 6（ManualReconnect）✓
- §7 UI → Task 9 ✓
- §8 错误处理 → Task 5 pollOnceWith 各分支测试 + Task 9 stateLabel 推导 ✓
- §9 测试 → 各 task TDD + Task 11 回归 ✓
- §10 迁移 → Task 7 删旧 + 各 task 重写 ✓
- §11 风险 → wg.exe 格式（Task 2 parseWGEndpoints 保守解析 + 真机清单 Task 10）；wg.exe 缺失（Task 7 探测）✓
- §12 实现阶段 → Task 1-11 一一对应 ✓

**2. Placeholder scan**：无 TBD/TODO；每步含代码或确切命令。Task 5 Step 5 的「core 暂断」是预期的中间态（Task 7 修），已显式标注。

**3. Type consistency**：
- `Endpoint{PublicKey, IP, Port}` 在 Task 1 定义 → Task 2 parseWGEndpoints 产 → Task 5 pollOnceWith/Task 6 ManualReconnect 消费，字段名一致 ✓
- `TunnelController` 三方法签名（Task 1）→ mockController（Task 5）/ blockingController（Task 5）/ WgExeController（Task 1-3）/ core wguardMock（Task 7）全部一致 ✓
- `StatusSnapshot{States, Error}`（Task 8 wguard 包）→ core.WireGuardSnapshot → appapi → models.ts → 前端 api.getWireGuardStatus 一致 ✓
- `PathFinder`/`DefaultWgExePath` 导出（Task 1 已导出，core 装配直接引用）✓
- json tag `wireguardError`（后端）= `wireguardError`（models.ts）= `status?.wireguardError`（前端）逐字匹配 ✓
- `DiscoveredTunnel` 瘦身 `{name, serviceRunning}` 后端 = models.ts = 前端 scan() 消费一致 ✓

**4. 已知风险/注意点**（交给 implementer，非 placeholder）：
- Task 1 的 `PathFinder`/`DefaultWgExePath` 已导出（修正自初稿，避免 Task 7 回头改）
- Task 4 删 `confRoot` 字段若 core_test 直接构造 `ServiceDiscovery{}` 需改 `NewServiceDiscovery` —— Task 4 Step 4 已标注
- Task 5 后 core 暂断（Task 7 修，见 Global Constraints 中间态），wguard 包测试必须独立全绿
- Task 7 删 restarter.go 时 `fakeRunner`/`scOut` 须搬到 wgexe_test.go（否则 restarter_test 删除后这些定义丢失）；同时从 types.go 删 `Restarter` interface（Step 4 已标注）

**计划完整。** 执行 handoff：subagent-driven-development（推荐，每 task 一 implementer + review）或 executing-plans（本会话批量）。
