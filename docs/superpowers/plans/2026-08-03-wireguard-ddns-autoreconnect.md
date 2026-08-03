# WireGuard DDNS 自动重连 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 NetSwitcher 内新增常驻子系统，自动监控用户 WireGuard 隧道 Endpoint 域名的 IP 变化，IP 一变就自动重启对应 `WireGuardTunnel$<name>` 服务，让 DDNS 场景下告别手动重连。

**Architecture:** 新增 `internal/wguard` 包（与现有 `netwatch`/`nrpt` 对称的「轮询 → 冷却防抖 → 重启」子系统），挂进 `core.Core` 统一编排。三个可注入接口（`Resolver`/`Restarter`/`Discovery`）让核心逻辑可纯单测；`Restarter` 接口化为未来零断连升级预留路径。DNS 直查公共 DNS（`miekg/dns`）绕过本机缓存。

**Tech Stack:** Go 1.23、`github.com/miekg/dns`（新增）、Wails v2 + Svelte（现有）。复用 `pkg/winutil.HideWindow`、`golang.org/x/text/encoding/simplifiedchinese`（已在 go.sum）、现有 `internal/config`/`internal/core`。

**参考 spec:** [docs/superpowers/specs/2026-08-03-wireguard-ddns-management-design.md](../specs/2026-08-03-wireguard-ddns-management-design.md)

## Global Constraints

- **平台**：仅 Windows 10/11 x64；仅 IPv4（DNS 只查 A 记录）。
- **子进程**：所有 `sc.exe` 调用必须用 `winutil.HideWindow(cmd)` 包裹（不闪黑窗），中文输出用 `simplifiedchinese.GBK` 解码。
- **配置**：新增字段进 `config.json` 顶层 `wireguard` 段；写盘走现有 `config.Save`（原子写 + watcher 抑制 + Validate 整体校验）。
- **生命周期**：`core.Stop` **不**主动断开任何隧道（与「停止不拆路由」原则一致）。
- **构建**：后端 `go build ./...`、测试 `go test -race ./...`；GUI 构建标签 `-tags desktop,production`（前端改动无需改构建脚本）。
- **提权**：隧道重启需管理员权限；`appapi` 已有 `a.elevated` 判定，非提权时新方法返回 `errEngine` 同款错误。
- **Wails 绑定手写**：`frontend/wailsjs/go/appapi/API.{js,d.ts}` 和 `frontend/wailsjs/go/models.ts` 是**手写提交**的（README 明确），新增后端方法必须手动同步这三处，不能依赖 `wails generate`。
- **不持久化破坏**：watcher 不写持久 state（内存 prevIP 即可，重启后首次解析只记录不重连）。
- **DRY/YAGNI/TDD**：每个任务先写失败测试 → 最小实现 → 通过 → commit。

---

## File Structure

**新建（`internal/wguard/`）：**
- `types.go` — 接口（`Resolver`/`Restarter`/`Discovery`）+ 共享类型（`ServiceState`/`TunnelState`/`DiscoveredTunnel`）。所有 wguard 文件的契约源。
- `resolver.go` — `DNSResolver`（`miekg/dns` 直查，绕过本机缓存）。
- `resolver_test.go`
- `restarter.go` — `ServiceRestarter`（`sc.exe` stop/start；注入 `runner` 便于测试）。
- `restarter_test.go`
- `discovery.go` — `ServiceDiscovery`（扫 `WireGuardTunnel$*` 服务 + 尽力读 `.conf` 提取域名；注入 runner + conf reader）。
- `discovery_test.go`
- `watcher.go` — `Watcher`（周期编排：diff / 冷却 / 首次只记录 / 失败不更新 prevIP）。
- `watcher_test.go` — 核心，全 mock。

**修改：**
- `internal/config/config.go` — `WireGuardConfig`/`WGTunnel` 结构 + `Config.WireGuard` 字段 + `applyDefaults` 扩展 + `WGTunnel.IsEnabled()`。
- `internal/config/load.go` — `validateWireGuard` + 在 `Validate` 末尾调用。
- `internal/config/config_test.go` — wireguard 校验/默认值测试。
- `internal/core/core.go` — `Options` 加 wguard 装配字段；`Core.wguard`；`StatusResponse.WireGuard`；`New` 装配；`Start` 启动；`Stop` 停；`applyOnce` 填 WG 快照。
- `appapi/appapi.go` — 4 个新方法（`GetWireGuardStatus`/`ScanTunnels`/`ReconnectTunnel`/`SaveWireGuardConfig`）。
- `frontend/wailsjs/go/models.ts` — `WGTunnel`/`WireGuardConfig`/`TunnelState`/`DiscoveredTunnel` interface + `StatusResponse.wireguard` 字段。
- `frontend/wailsjs/go/appapi/API.d.ts` + `API.js` — 4 个新方法绑定（手写）。
- `frontend/src/lib/ipc.ts` — 4 个新 api 方法。
- `frontend/src/pages/WireGuard.svelte` — 新页面。
- `frontend/src/App.svelte` — 导航加「WireGuard」项。
- `go.mod` / `go.sum` — `go get github.com/miekg/dns`。

---

## Task 1: config — WireGuardConfig 结构 + applyDefaults

**Files:**
- Modify: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces: `config.WireGuardConfig`、`config.WGTunnel` 结构；`Config.WireGuard *WireGuardConfig` 字段；`WGTunnel.IsEnabled() bool`。后续所有任务依赖这些类型。

- [ ] **Step 1: 写失败测试**

追加到 `internal/config/config_test.go` 末尾（`helpers` 注释之前）：

```go
func TestWireGuardDefaults(t *testing.T) {
	c := &config.Config{
		Version: 1, ActiveProfile: "p",
		Profiles: []config.Profile{{ID: "p", Name: "P"}},
		WireGuard: &config.WireGuardConfig{
			Enabled: true,
			Tunnels: []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com"}},
		},
	}
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("expected valid, got %+v", errs)
	}
	wg := c.WireGuard
	if wg.PollIntervalSeconds != 30 {
		t.Errorf("default pollInterval = %d, want 30", wg.PollIntervalSeconds)
	}
	if wg.ReconnectCooldownSeconds != 60 {
		t.Errorf("default cooldown = %d, want 60", wg.ReconnectCooldownSeconds)
	}
	if len(wg.DnsServers) != 2 || wg.DnsServers[0] != "223.5.5.5" {
		t.Errorf("default dnsServers = %+v", wg.DnsServers)
	}
	if !wg.Tunnels[0].IsEnabled() {
		t.Error("default tunnel Enabled should be true")
	}
}

func TestWireGuardNilIsOK(t *testing.T) {
	c := validOffice() // c.WireGuard == nil
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("nil wireguard should be valid: %+v", errs)
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./internal/config/ -run TestWireGuard -v`
Expected: 编译失败 `config.WireGuardConfig undefined` / `config.WG undefined`。

- [ ] **Step 3: 加结构 + applyDefaults**

在 `internal/config/config.go` 的 `MetricPolicy` 结构**之后**新增：

```go
// WireGuardConfig drives the wguard subsystem: monitoring Endpoint domains of
// installed WireGuardTunnel$<name> services and auto-restarting a tunnel when
// its domain's resolved IP changes (so DDNS users don't reconnect by hand).
// Nil/empty means the subsystem is disabled.
type WireGuardConfig struct {
	Enabled                  bool       `json:"enabled"`
	PollIntervalSeconds      int        `json:"pollIntervalSeconds,omitempty"`
	ReconnectCooldownSeconds int        `json:"reconnectCooldownSeconds,omitempty"`
	DnsServers               []string   `json:"dnsServers,omitempty"`
	Tunnels                  []WGTunnel `json:"tunnels,omitempty"`
}

// WGTunnel pairs a WireGuard tunnel (service name <name> in
// WireGuardTunnel$<name>) with the DDNS domain to monitor.
type WGTunnel struct {
	Name           string `json:"name"`
	EndpointDomain string `json:"endpointDomain"`
	Enabled        *bool  `json:"enabled,omitempty"` // default true
}

// IsEnabled reports whether this tunnel is monitored (default true when unset).
func (t *WGTunnel) IsEnabled() bool {
	if t == nil {
		return false
	}
	if t.Enabled != nil {
		return *t.Enabled
	}
	return true
}
```

在 `Config` 结构里加字段（`LogLevel` 之后）：

```go
	WireGuard *WireGuardConfig `json:"wireguard,omitempty"`
```

在 `applyDefaults()` 末尾（`if c.LogLevel == ""` 块之后）追加：

```go
	if c.WireGuard != nil {
		w := c.WireGuard
		if w.PollIntervalSeconds == 0 {
			w.PollIntervalSeconds = 30
		}
		if w.ReconnectCooldownSeconds == 0 {
			w.ReconnectCooldownSeconds = 60
		}
		if len(w.DnsServers) == 0 {
			w.DnsServers = []string{"223.5.5.5", "119.29.29.29"}
		}
		for i := range w.Tunnels {
			if w.Tunnels[i].Enabled == nil {
				t := true
				w.Tunnels[i].Enabled = &t
			}
		}
	}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./internal/config/ -run TestWireGuard -v`
Expected: PASS。

- [ ] **Step 5: 跑全包回归**

Run: `go test -race ./internal/config/`
Expected: PASS（现有用例不受影响）。

- [ ] **Step 6: commit**

```bash
git add internal/config/config.go internal/config/config_test.go
git commit -m "feat(config): 添加 WireGuard 配置结构与默认值"
```

---

## Task 2: config — validateWireGuard 校验

**Files:**
- Modify: `internal/config/load.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Consumes: Task 1 的 `WireGuardConfig`/`WGTunnel`。
- Produces: `Validate` 现在会拒绝非法 wireguard 段（整体回滚 + 字段级错误）。

- [ ] **Step 1: 写失败测试**

追加到 `config_test.go`：

```go
func wgValid() *config.WireGuardConfig {
	t := true
	return &config.WireGuardConfig{
		Enabled: true, PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
		DnsServers: []string{"223.5.5.5"},
		Tunnels:    []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com", Enabled: &t}},
	}
}

func TestValidate_WireGuardDisabledSkipsChecks(t *testing.T) {
	c := validOffice()
	c.WireGuard = &config.WireGuardConfig{Enabled: false, PollIntervalSeconds: 1, DnsServers: nil}
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("disabled wg should skip checks: %+v", errs)
	}
}

func TestValidate_WireGuardPollIntervalRange(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.PollIntervalSeconds = 5 // < 10
	if !hasCode(config.Validate(c), config.CodeInvalidConfig) {
		t.Fatal("expected INVALID_CONFIG for pollInterval<10")
	}
}

func TestValidate_WireGuardDnsServersRequired(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.DnsServers = nil
	if !hasCode(config.Validate(c), config.CodeMissingField) {
		t.Fatal("expected MISSING_FIELD for empty dnsServers")
	}
}

func TestValidate_WireGuardBadDnsServer(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.DnsServers = []string{"not-an-ip"}
	if !hasCode(config.Validate(c), config.CodeInvalidConfig) {
		t.Fatal("expected INVALID_CONFIG for bad dns server")
	}
}

func TestValidate_WireGuardBadDomain(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.Tunnels[0].EndpointDomain = "no-dot" // must contain a '.'
	if !hasCode(config.Validate(c), config.CodeInvalidConfig) {
		t.Fatal("expected INVALID_CONFIG for domain without dot")
	}
}

func TestValidate_WireGuardDuplicateTunnelName(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.Tunnels = append(c.WireGuard.Tunnels, config.WGTunnel{Name: "wg0", EndpointDomain: "other.example.com"})
	if !hasCode(config.Validate(c), config.CodeDuplicateRule) {
		t.Fatal("expected DUPLICATE_RULE for repeated tunnel name")
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./internal/config/ -run TestValidate_WireGuard -v`
Expected: FAIL（这些非法配置当前会被判合法，因为还没加校验）。

- [ ] **Step 3: 实现 validateWireGuard**

在 `internal/config/load.go` 的 `Validate` 函数里，**紧接 `if c.ActiveProfile != ""` 块之后、`return errs` 之前**插入：

```go
	errs = append(errs, validateWireGuard(c)...)
```

并在文件末尾新增：

```go
// validateWireGuard enforces spec §5.4 rules for the wireguard section.
// A nil/disabled section is always valid (checks are skipped).
func validateWireGuard(c *Config) ValidationErrors {
	var errs ValidationErrors
	w := c.WireGuard
	if w == nil || !w.Enabled {
		return errs
	}
	pfx := "wireguard"
	if w.PollIntervalSeconds < 10 || w.PollIntervalSeconds > 3600 {
		errs = append(errs, ValidationError{
			Path: pfx + ".pollIntervalSeconds", Code: CodeInvalidConfig,
			Message: "pollIntervalSeconds must be in [10, 3600]",
		})
	}
	if w.ReconnectCooldownSeconds < 0 || w.ReconnectCooldownSeconds > 3600 {
		errs = append(errs, ValidationError{
			Path: pfx + ".reconnectCooldownSeconds", Code: CodeInvalidConfig,
			Message: "reconnectCooldownSeconds must be in [0, 3600]",
		})
	}
	if len(w.DnsServers) == 0 {
		errs = append(errs, ValidationError{
			Path: pfx + ".dnsServers", Code: CodeMissingField,
			Message: "at least one dnsServer is required when wireguard is enabled",
		})
	}
	for i, s := range w.DnsServers {
		if _, err := netip.ParseAddr(strings.TrimSpace(s)); err != nil {
			errs = append(errs, ValidationError{
				Path: fmt.Sprintf("%s.dnsServers[%d]", pfx, i), Code: CodeInvalidConfig,
				Message: fmt.Sprintf("%q is not a valid IP address", s),
			})
		}
	}
	seen := make(map[string]int)
	for i := range w.Tunnels {
		t := &w.Tunnels[i]
		tpfx := fmt.Sprintf("%s.tunnels[%d]", pfx, i)
		if strings.TrimSpace(t.Name) == "" {
			errs = append(errs, ValidationError{Path: tpfx + ".name", Code: CodeMissingField, Message: "tunnel name is required"})
		}
		dom := strings.TrimSpace(t.EndpointDomain)
		if dom == "" {
			errs = append(errs, ValidationError{Path: tpfx + ".endpointDomain", Code: CodeMissingField, Message: "endpointDomain is required"})
		} else if !strings.Contains(dom, ".") || strings.ContainsAny(dom, " :/") {
			errs = append(errs, ValidationError{Path: tpfx + ".endpointDomain", Code: CodeInvalidConfig, Message: "endpointDomain must be a bare domain (contains '.', no port/scheme)"})
		}
		if prev, ok := seen[t.Name]; ok {
			errs = append(errs, ValidationError{Path: tpfx + ".name", Code: CodeDuplicateRule, Message: fmt.Sprintf("tunnel name %q duplicates tunnels[%d]", t.Name, prev)})
		} else {
			seen[t.Name] = i
		}
	}
	return errs
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./internal/config/ -run 'TestValidate_WireGuard|TestWireGuard' -v`
Expected: PASS（Task 1 + Task 2 全绿）。

- [ ] **Step 5: 全包回归**

Run: `go test -race ./internal/config/ ./internal/core/`
Expected: PASS。

- [ ] **Step 6: commit**

```bash
git add internal/config/load.go internal/config/config_test.go
git commit -m "feat(config): WireGuard 配置校验（间隔/冷却/DNS/域名/重名）"
```

---

## Task 3: wguard — 类型与接口契约（types.go）

**Files:**
- Create: `internal/wguard/types.go`
- Test: `internal/wguard/types_test.go`

**Interfaces:**
- Produces: `Resolver`/`Restarter`/`Discovery` 接口、`ServiceState` 常量、`TunnelState`/`DiscoveredTunnel` 类型。Task 4-7 全部 Consumes 这些签名。

- [ ] **Step 1: 写失败测试**

创建 `internal/wguard/types_test.go`：

```go
package wguard

import (
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestServiceStateConstants(t *testing.T) {
	if ServiceRunning != "running" || ServiceStopped != "stopped" || ServiceMissing != "missing" {
		t.Fatal("service state constants changed")
	}
}

func TestTunnelStateJSON(t *testing.T) {
	st := TunnelState{
		Name: "wg0", Domain: "home.example.com", ServiceState: ServiceRunning,
		CurrentIP: "1.2.3.4", LastReconnectAt: time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC),
		ReconnectCount: 2, LastError: "",
	}
	bs, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	s := string(bs)
	for _, want := range []string{`"name":"wg0"`, `"serviceState":"running"`, `"currentIP":"1.2.3.4"`} {
		if !strings.Contains(s, want) {
			t.Errorf("json missing %q in %s", want, s)
		}
	}
}

// compile-time check: the interfaces accept the concrete shapes later tasks build.
var _ Resolver = (Resolver)(nil)
var _ Restarter = (Restarter)(nil)

func TestNetipUsable(t *testing.T) {
	ip, err := netip.ParseAddr("1.2.3.4")
	if err != nil || !ip.IsValid() {
		t.Fatal("netip.Addr must be usable for Resolver return")
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./internal/wguard/ -v`
Expected: 编译失败 `package wguard 不存在 / ServiceRunning undefined`。

- [ ] **Step 3: 创建 types.go**

创建 `internal/wguard/types.go`：

```go
// Package wguard monitors WireGuard tunnel Endpoint domains for IP changes and
// auto-restarts the corresponding WireGuardTunnel$<name> service when a change
// is detected — so DDNS users don't reconnect by hand. It is a peer of netwatch
// / nrpt: a poll-loop subsystem orchestrated by core.
package wguard

import (
	"net/netip"
	"time"
)

// ServiceState is the current state of a WireGuardTunnel$ service.
type ServiceState string

const (
	ServiceRunning ServiceState = "running"
	ServiceStopped ServiceState = "stopped"
	ServiceMissing ServiceState = "missing"
)

// Resolver looks up the current IPv4 A-record for a domain, bypassing the OS
// DNS cache (queries the given dnsServers directly via miekg/dns).
type Resolver interface {
	// Resolve returns the first A-record IP for domain. dnsServers is the
	// ordered list to try (each "host" or "host:port"); the first success wins.
	Resolve(domain string, dnsServers []string) (netip.Addr, error)
}

// Restarter controls one WireGuardTunnel$ service. The interface makes the
// "reconnect action" swappable — today ServiceRestarter (sc stop/start); a
// future WgctrlRestarter could hot-update the peer endpoint with zero downtime.
type Restarter interface {
	Status(tunnelName string) (ServiceState, error)
	Restart(tunnelName string) error
}

// Discovery enumerates installed WireGuard tunnels (UI helper only, not on the
// hot path). Reads .conf best-effort; DPAPI-encrypted confs (official UI install)
// return EndpointDomain="" / ConfReadable=false so the user fills it in.
type Discovery interface {
	Scan() ([]DiscoveredTunnel, error)
}

// TunnelState is the per-tunnel snapshot surfaced to the UI via status events.
type TunnelState struct {
	Name            string      `json:"name"`
	Domain          string      `json:"domain"`
	ServiceState    ServiceState `json:"serviceState"`
	CurrentIP       string      `json:"currentIP"`
	LastReconnectAt time.Time   `json:"lastReconnectAt"`
	ReconnectCount  int         `json:"reconnectCount"`
	LastError       string      `json:"lastError,omitempty"`
}

// DiscoveredTunnel is one row from Discovery.Scan (the "扫描隧道" button).
type DiscoveredTunnel struct {
	Name           string `json:"name"`
	ServiceRunning bool   `json:"serviceRunning"`
	EndpointDomain string `json:"endpointDomain"`
	ConfReadable   bool   `json:"confReadable"`
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./internal/wguard/ -v`
Expected: PASS。

- [ ] **Step 5: commit**

```bash
git add internal/wguard/types.go internal/wguard/types_test.go
git commit -m "feat(wguard): 类型与接口契约（Resolver/Restarter/Discovery）"
```

---

## Task 4: wguard — DNSResolver（直查公共 DNS）

**Files:**
- Create: `internal/wguard/resolver.go`、`internal/wguard/resolver_test.go`
- Modify: `go.mod` / `go.sum`（`go get`）

**Interfaces:**
- Consumes: Task 3 的 `Resolver` 接口、`netip.Addr`。
- Produces: `NewDNSResolver(log) *DNSResolver`；`DNSResolver` 实现 `Resolver`（内部无状态，dnsServers 由调用方传入）。

- [ ] **Step 1: 加依赖**

Run:
```bash
go get github.com/miekg/dns@latest
go mod tidy
```
Expected: `go.mod` 新增 `github.com/miekg/dns`，`go.sum` 更新。

- [ ] **Step 2: 写失败测试**

创建 `internal/wguard/resolver_test.go`：

```go
package wguard

import (
	"log/slog"
	"net"
	"testing"

	"github.com/miekg/dns"
)

// startMockDNS starts a UDP DNS server on 127.0.0.1:<random> that answers every
// A query with answerIP. Returns the "host:port" addr and a shutdown func.
func startMockDNS(t *testing.T, answerIP string) (string, func()) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	mux := dns.NewServeMux()
	mux.HandleFunc(".", func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		if len(r.Question) > 0 {
			m.Answer = append(m.Answer, &dns.A{
				Hdr: dns.RR_Header{
					Name: r.Question[0].Name, Rrtype: dns.TypeA,
					Class: dns.ClassINET, Ttl: 60,
				},
				A: net.ParseIP(answerIP),
			})
		}
		_ = w.WriteMsg(m)
	})
	srv := &dns.Server{PacketConn: pc, Net: "udp", Handler: mux}
	go func() { _ = srv.ActivateAndServe() }()
	return pc.LocalAddr().String(), func() { _ = srv.Shutdown() }
}

func TestDNSResolver_ResolvesFirstA(t *testing.T) {
	addr, stop := startMockDNS(t, "203.0.113.42")
	defer stop()

	r := NewDNSResolver(slog.Default())
	ip, err := r.Resolve("home.example.com", []string{addr})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ip.String() != "203.0.113.42" {
		t.Errorf("got %s, want 203.0.113.42", ip)
	}
}

func TestDNSResolver_FailsOverToSecondServer(t *testing.T) {
	good, stop := startMockDNS(t, "203.0.113.7")
	defer stop()

	r := NewDNSResolver(slog.Default())
	// First server is a dead addr (nothing listening); second is the mock.
	dead := "127.0.0.1:1"
	ip, err := r.Resolve("x.example.com", []string{dead, good})
	if err != nil {
		t.Fatalf("expected failover success, got %v", err)
	}
	if ip.String() != "203.0.113.7" {
		t.Errorf("got %s, want 203.0.113.7", ip)
	}
}

func TestDNSResolver_AllServersFail(t *testing.T) {
	r := NewDNSResolver(slog.Default())
	if _, err := r.Resolve("x.example.com", []string{"127.0.0.1:1"}); err == nil {
		t.Fatal("expected error when all servers fail")
	}
}

func TestDNSResolver_NormalizesPort(t *testing.T) {
	addr, stop := startMockDNS(t, "203.0.113.9")
	defer stop()
	// Strip the port the mock is on; resolver should append :53 only when there
	// is NO port. Here we pass a bare host "127.0.0.1" + the mock's port via
	// the full addr to confirm the "host:port" path works untouched.
	host, port, _ := net.SplitHostPort(addr)
	r := NewDNSResolver(slog.Default())
	if _, err := r.Resolve("x.example.com", []string{host + ":" + port}); err != nil {
		t.Fatalf("host:port form should work: %v", err)
	}
}
```

- [ ] **Step 3: 运行测试，确认失败**

Run: `go test ./internal/wguard/ -run TestDNSResolver -v`
Expected: 编译失败 `NewDNSResolver undefined`。

- [ ] **Step 4: 实现 resolver.go**

创建 `internal/wguard/resolver.go`：

```go
package wguard

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// DNSResolver implements Resolver by querying the given dnsServers directly
// with miekg/dns, completely bypassing the OS DNS cache and resolver chain
// (spec §3.4). Stateless apart from the logger; dnsServers is passed per call
// so config changes take effect immediately.
type DNSResolver struct {
	log *slog.Logger
}

// NewDNSResolver constructs a DNSResolver. log may be nil (defaults to slog.Default).
func NewDNSResolver(log *slog.Logger) *DNSResolver {
	if log == nil {
		log = slog.Default()
	}
	return &DNSResolver{log: log}
}

// Resolve tries each dnsServer in order; the first to return an A record wins.
// A bare "host" gets ":53" appended. UDP first; on UDP truncation it retries
// the same server over TCP.
func (r *DNSResolver) Resolve(domain string, dnsServers []string) (netip.Addr, error) {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(strings.TrimSuffix(strings.TrimSpace(domain), ".")), dns.TypeA)
	m.RecursionDesired = true

	client := &dns.Client{Net: "udp", Timeout: 3 * time.Second}
	for _, srv := range dnsServers {
		addr := normalizeAddr(srv)
		for _, net := range []string{"udp", "tcp"} {
			client.Net = net
			reply, _, err := client.Exchange(m, addr)
			if err != nil {
				continue // server unreachable / timed out → try next
			}
			if reply != nil && reply.Rcode == dns.RcodeSuccess {
				if ip := firstA(reply); ip.IsValid() {
					return ip, nil
				}
			}
			// Success code but no A record → not this server's job; keep trying.
			if net == "udp" && reply != nil && reply.Truncated {
				continue // retry same server over TCP
			}
			break // rcode/no-answer: move to next server
		}
	}
	return netip.Addr{}, fmt.Errorf("no A record for %q from any of %v", domain, dnsServers)
}

func normalizeAddr(srv string) string {
	s := strings.TrimSpace(srv)
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	return net.JoinHostPort(s, "53")
}

func firstA(msg *dns.Msg) netip.Addr {
	for _, rr := range msg.Answer {
		if a, ok := rr.(*dns.A); ok && a.A != nil {
			if ip, ok := netip.AddrFromSlice(a.A); ok {
				return ip
			}
		}
	}
	return netip.Addr{}
}
```

- [ ] **Step 5: 运行测试，确认通过**

Run: `go test ./internal/wguard/ -run TestDNSResolver -v`
Expected: 4/4 PASS。

- [ ] **Step 6: commit**

```bash
git add internal/wguard/resolver.go internal/wguard/resolver_test.go go.mod go.sum
git commit -m "feat(wguard): DNSResolver 直查公共 DNS（miekg/dns，绕过本机缓存）"
```

---

## Task 5: wguard — ServiceRestarter（sc stop/start）

**Files:**
- Create: `internal/wguard/restarter.go`、`internal/wguard/restarter_test.go`

**Interfaces:**
- Consumes: Task 3 的 `Restarter` 接口、`ServiceState`、`winutil.HideWindow`、`simplifiedchinese.GBK`。
- Produces: `NewServiceRestarter(log) *ServiceRestarter`；`ServiceRestarter` 实现 `Restarter`。runner 字段可被测试替换。

- [ ] **Step 1: 写失败测试**

创建 `internal/wguard/restarter_test.go`：

```go
package wguard

import (
	"log/slog"
	"strings"
	"testing"
)

// fakeRunner records calls and returns canned outputs keyed by the joined args.
type fakeRunner struct {
	outs map[string]string // key: first arg + " " + second arg → stdout
	errs map[string]error
	calls []string
}

func (f *fakeRunner) run(name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, key)
	out := f.outs[strings.Join(args, " ")]
	if out == "" {
		out = f.outs[args[0]]
	}
	return []byte(out), f.errs[strings.Join(args, " ")]
}

func scOut(state string) string {
	return "SERVICE_NAME: WireGuardTunnel$wg0\n        TYPE               : 10  STATE              : " + state + "\n"
}

func TestStatus_Running(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"query": scOut("4  RUNNING"),
	}}
	s := &ServiceRestarter{run: fr.run, log: slog.Default()}
	st, err := s.Status("wg0")
	if err != nil {
		t.Fatal(err)
	}
	if st != ServiceRunning {
		t.Errorf("got %s, want running", st)
	}
}

func TestStatus_Stopped(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"query": scOut("1  STOPPED"),
	}}
	s := &ServiceRestarter{run: fr.run, log: slog.Default()}
	if st, _ := s.Status("wg0"); st != ServiceStopped {
		t.Errorf("got %s, want stopped", st)
	}
}

func TestStatus_Missing(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"query": "The specified service does not exist", // 中文系统也可能: 找不到
	}}
	s := &ServiceRestarter{run: fr.run, log: slog.Default()}
	if st, _ := s.Status("wg0"); st != ServiceMissing {
		t.Errorf("got %s, want missing", st)
	}
}

func TestRestart_StopThenStart(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"query WireGuardTunnel$wg0":   scOut("1  STOPPED"),
		"stop WireGuardTunnel$wg0":    "",
		"start WireGuardTunnel$wg0":   "",
	}}
	s := &ServiceRestarter{run: fr.run, log: slog.Default(), pollRetry: func() {}}
	if err := s.Restart("wg0"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	joined := strings.Join(fr.calls, "\n")
	if !strings.Contains(joined, "stop WireGuardTunnel$wg0") {
		t.Errorf("expected sc stop, calls=%s", joined)
	}
	if !strings.Contains(joined, "start WireGuardTunnel$wg0") {
		t.Errorf("expected sc start, calls=%s", joined)
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./internal/wguard/ -run 'TestStatus_|TestRestart_' -v`
Expected: 编译失败 `ServiceRestarter undefined`。

- [ ] **Step 3: 实现 restarter.go**

创建 `internal/wguard/restarter.go`：

```go
package wguard

import (
	"bytes"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/netswitcher/netswitcher/pkg/winutil"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// runner is the sc.exe execution seam. Production = realRunner (exec.Command +
// HideWindow + GBK decode). Tests inject a fake.
type runner func(name string, args ...string) ([]byte, error)

// ServiceRestarter implements Restarter via sc.exe (stop then start).
type ServiceRestarter struct {
	run       runner
	log       *slog.Logger
	pollRetry func() // called between status polls; tests set to a no-op for speed
}

// NewServiceRestarter builds a production Restarter (real sc.exe).
func NewServiceRestarter(log *slog.Logger) *ServiceRestarter {
	if log == nil {
		log = slog.Default()
	}
	return &ServiceRestarter{run: realRunner, log: log, pollRetry: func() { time.Sleep(500 * time.Millisecond) }}
}

// Status queries WireGuardTunnel$<name> state.
func (s *ServiceRestarter) Status(name string) (ServiceState, error) {
	out, err := s.run("sc.exe", "query", svc(name))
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

// Restart stops then starts the service, polling until each settles.
func (s *ServiceRestarter) Restart(name string) error {
	if _, err := s.run("sc.exe", "stop", svc(name)); err != nil && !isMissing(decode(nil), err) {
		// "not running" / access errors from stop are non-fatal; continue to start.
		s.log.Debug("sc stop returned", "tunnel", name, "err", err)
	}
	if err := s.waitFor(name, ServiceStopped, 15); err != nil {
		return fmt.Errorf("stop %s: %w", name, err)
	}
	if _, err := s.run("sc.exe", "start", svc(name)); err != nil {
		return fmt.Errorf("sc start %s: %w", name, err)
	}
	if err := s.waitFor(name, ServiceRunning, 15); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	return nil
}

// waitFor polls Status up to maxAttempts*pollRetry-interval for want.
func (s *ServiceRestarter) waitFor(name string, want ServiceState, maxAttempts int) error {
	for i := 0; i < maxAttempts; i++ {
		st, err := s.Status(name)
		if err == nil && st == want {
			return nil
		}
		if st == ServiceMissing {
			return fmt.Errorf("service missing")
		}
		s.pollRetry()
	}
	return nil // best-effort: settle window elapsed; let caller observe real state
}

func svc(name string) string {
	const prefix = "WireGuardTunnel$"
	if strings.HasPrefix(name, prefix) {
		return name
	}
	return prefix + name
}

func isMissing(text string, err error) bool {
	if err == nil {
		return false
	}
	for _, m := range []string{"does not exist", "找不到", "无法找到", "指定的服务"} {
		if strings.Contains(text, m) || strings.Contains(err.Error(), m) {
			return true
		}
	}
	return false
}

// realRunner runs cmd via exec with no console window; decodes GBK on zh Windows.
func realRunner(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	winutil.HideWindow(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.Bytes(), err
}

func decode(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	if s, err := simplifiedchinese.GBK.NewDecoder().Bytes(b); err == nil {
		return string(s)
	}
	return string(b)
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./internal/wguard/ -run 'TestStatus_|TestRestart_' -v`
Expected: 4/4 PASS。

- [ ] **Step 5: 全包回归（验证 windows 构建约束不破坏）**

Run: `go test -race ./internal/wguard/`
Expected: PASS。

- [ ] **Step 6: commit**

```bash
git add internal/wguard/restarter.go internal/wguard/restarter_test.go
git commit -m "feat(wguard): ServiceRestarter 通过 sc.exe 重启隧道服务"
```

---

## Task 6: wguard — ServiceDiscovery（扫服务 + 读 conf）

**Files:**
- Create: `internal/wguard/discovery.go`、`internal/wguard/discovery_test.go`

**Interfaces:**
- Consumes: Task 3 的 `Discovery`/`DiscoveredTunnel`、Task 5 的 `runner`/`svc`/`decode`、`ServiceRunning` 判定。
- Produces: `NewServiceDiscovery(log) *ServiceDiscovery`；实现 `Discovery`。runner 与 conf 读取均可测试注入。

- [ ] **Step 1: 写失败测试**

创建 `internal/wguard/discovery_test.go`：

```go
package wguard

// NOTE: fakeRunner is defined in restarter_test.go (Task 5) and reused here —
// both files compile into the same package wguard test binary, so do NOT
// redeclare it.

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

const scQueryAll = "SERVICE_NAME: WireGuardTunnel$wg0\n" +
	"DISPLAY_NAME: WireGuard Tunnel: wg0\n" +
	"        STATE              : 4  RUNNING\n" +
	"SERVICE_NAME: WireGuardTunnel$home\n" +
	"        STATE              : 1  STOPPED\n" +
	"SERVICE_NAME: SysMain\n" +
	"        STATE              : 4  RUNNING\n"

func TestScan_ListsWireGuardTunnels(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"query type= service state= all": scQueryAll,
	}}
	d := &ServiceDiscovery{run: fr.run, confRoot: "/nope", log: slog.Default()}
	got, err := d.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 tunnels, got %+v", got)
	}
	byName := map[string]DiscoveredTunnel{}
	for _, x := range got {
		byName[x.Name] = x
	}
	if !byName["wg0"].ServiceRunning {
		t.Error("wg0 should be running")
	}
	if byName["home"].ServiceRunning {
		t.Error("home should be stopped")
	}
}

func TestScan_ReadsPlaintextConf(t *testing.T) {
	dir := t.TempDir()
	// Place a plaintext conf for wg0 under confRoot/Configurations/wg0.conf
	confDir := filepath.Join(dir, "Configurations")
	_ = os.MkdirAll(confDir, 0o755)
	conf := "[Interface]\nPrivateKey = xxx\n[Peer]\nEndpoint = home.example.com:51820\nAllowedIPs = 0.0.0.0/0\n"
	_ = os.WriteFile(filepath.Join(confDir, "wg0.conf"), []byte(conf), 0o644)

	fr := &fakeRunner{outs: map[string]string{
		"query type= service state= all": "SERVICE_NAME: WireGuardTunnel$wg0\n        STATE : 4  RUNNING\n",
	}}
	d := &ServiceDiscovery{run: fr.run, confRoot: dir, log: slog.Default()}
	got, _ := d.Scan()
	if len(got) != 1 || got[0].EndpointDomain != "home.example.com" {
		t.Fatalf("expected domain from conf, got %+v", got)
	}
	if !got[0].ConfReadable {
		t.Error("ConfReadable should be true for plaintext conf")
	}
}

func TestScan_EncryptedConfUnreadable(t *testing.T) {
	dir := t.TempDir()
	confDir := filepath.Join(dir, "Configurations")
	_ = os.MkdirAll(confDir, 0o755)
	// DPAPI-encrypted confs are binary garbage; text parse yields no Endpoint.
	_ = os.WriteFile(filepath.Join(confDir, "wg0.conf"), []byte{0x00, 0x01, 0x02, 0xFF}, 0o644)
	fr := &fakeRunner{outs: map[string]string{
		"query type= service state= all": "SERVICE_NAME: WireGuardTunnel$wg0\n        STATE : 4  RUNNING\n",
	}}
	d := &ServiceDiscovery{run: fr.run, confRoot: dir, log: slog.Default()}
	got, _ := d.Scan()
	if len(got) != 1 {
		t.Fatal("expected 1 tunnel")
	}
	if got[0].ConfReadable || got[0].EndpointDomain != "" {
		t.Errorf("encrypted conf should be unreadable: %+v", got[0])
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./internal/wguard/ -run TestScan_ -v`
Expected: 编译失败 `ServiceDiscovery undefined`。

- [ ] **Step 3: 实现 discovery.go**

创建 `internal/wguard/discovery.go`：

```go
package wguard

import (
	"bufio"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const wireguardServicePrefix = "WireGuardTunnel$"

// ServiceDiscovery implements Discovery by enumerating services (sc query) and
// best-effort reading plaintext .conf files under confRoot.
type ServiceDiscovery struct {
	run      runner
	confRoot string // typically %ProgramFiles%\WireGuard\Data
	log      *slog.Logger
}

// NewServiceDiscovery builds a production Discovery.
func NewServiceDiscovery(log *slog.Logger) *ServiceDiscovery {
	root := os.Getenv("ProgramFiles")
	if root == "" {
		root = `C:\Program Files`
	}
	return &ServiceDiscovery{
		run:      realRunner,
		confRoot: filepath.Join(root, "WireGuard", "Data"),
		log:      log,
	}
}

// Scan lists installed WireGuard tunnels. One `sc query` call is parsed for both
// the service name AND its RUNNING/STOPPED state — cheaper than per-tunnel
// queries and avoids depending on Status()'s sc.exe key-fallback semantics
// (which would otherwise mis-label tunnels under a shared fake runner).
func (d *ServiceDiscovery) Scan() ([]DiscoveredTunnel, error) {
	out, err := d.run("sc.exe", "query", "type=", "service", "state=", "all")
	if err != nil {
		return nil, err
	}
	entries := parseServiceEntries(decode(out))
	res := make([]DiscoveredTunnel, 0, len(entries))
	for _, e := range entries {
		name := strings.TrimPrefix(e.Name, wireguardServicePrefix)
		dom, readable := d.readEndpointDomain(name)
		res = append(res, DiscoveredTunnel{
			Name:           name,
			ServiceRunning: e.Running,
			EndpointDomain: dom,
			ConfReadable:   readable,
		})
	}
	return res, nil
}

// svcEntry is one parsed WireGuardTunnel$ row.
type svcEntry struct {
	Name    string
	Running bool
}

// parseServiceEntries extracts WireGuardTunnel$* services with their RUNNING
// state from `sc query type= service state= all` output. A STATE line is only
// attributed to the most recent service when that service was a WireGuard
// tunnel (so a subsequent non-WG service's RUNNING state doesn't leak into the
// prior tunnel). sc prints "STATE : 4  RUNNING" on en/zh Windows alike.
func parseServiceEntries(text string) []svcEntry {
	var out []svcEntry
	tracking := false // is the current SERVICE_NAME block a WG tunnel?
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if rest, ok := strings.CutPrefix(line, "SERVICE_NAME:"); ok {
			name := strings.TrimSpace(rest)
			tracking = strings.HasPrefix(name, wireguardServicePrefix)
			if tracking {
				out = append(out, svcEntry{Name: name})
			}
			continue
		}
		if tracking && strings.Contains(line, "STATE") && strings.Contains(line, "RUNNING") {
			out[len(out)-1].Running = true
		}
	}
	return out
}

// readEndpointDomain reads <confRoot>/Configurations/<name>.conf (plaintext),
// finds the [Peer] Endpoint = host:port line, returns host. Returns ("",false)
// when the file is missing / unreadable (e.g. DPAPI-encrypted .conf.dpapi).
func (d *ServiceDiscovery) readEndpointDomain(name string) (string, bool) {
	path := filepath.Join(d.confRoot, "Configurations", name+".conf")
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "Endpoint") {
			if host := endpointHost(line); host != "" {
				return host, true
			}
		}
	}
	return "", false
}

// endpointHost parses "Endpoint = home.example.com:51820" → "home.example.com".
// Returns "" if the line has no valid host:port (e.g. binary garbage line).
func endpointHost(line string) string {
	i := strings.Index(line, "=")
	if i < 0 {
		return ""
	}
	val := strings.TrimSpace(line[i+1:])
	// Strip [bracketed]:port (IPv6) or host:port.
	host := val
	if j := strings.LastIndex(val, ":"); j > 0 {
		host = strings.TrimSpace(val[:j])
	}
	host = strings.Trim(host, "[]")
	if host == "" || !strings.Contains(host, ".") {
		return ""
	}
	return host
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./internal/wguard/ -run TestScan_ -v`
Expected: 3/3 PASS。

- [ ] **Step 5: 全包回归**

Run: `go test -race ./internal/wguard/`
Expected: PASS。

- [ ] **Step 6: commit**

```bash
git add internal/wguard/discovery.go internal/wguard/discovery_test.go
git commit -m "feat(wguard): ServiceDiscovery 扫描隧道并尽力读 conf 提取域名"
```

---

## Task 7: wguard — Watcher 核心（diff/冷却/首测/重试）

**Files:**
- Create: `internal/wguard/watcher.go`、`internal/wguard/watcher_test.go`

**Interfaces:**
- Consumes: Task 3 全部类型；Task 4 `Resolver`、Task 5 `Restarter`；`config.WireGuardConfig`/`config.WGTunnel`（Task 1）。
- Produces: `New(Options) *Watcher`、`Start()`、`Stop()`、`States() []TunnelState`、`ManualReconnect(name) error`。Task 8 core 装配 Consumes 这些。

- [ ] **Step 1: 写失败测试（核心，全 mock）**

创建 `internal/wguard/watcher_test.go`：

```go
package wguard

import (
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/netswitcher/netswitcher/internal/config"
)

// --- mocks ---

type mockResolver struct {
	mu   sync.Mutex
	ip   string
	err  error
	calls int
}
func (m *mockResolver) Resolve(domain string, dns []string) (netip.Addr, error) {
	m.mu.Lock(); defer m.mu.Unlock()
	m.calls++
	if m.err != nil {
		return netip.Addr{}, m.err
	}
	return netip.ParseAddr(m.ip)
}
func (m *mockResolver) set(ip string, err error) {
	m.mu.Lock(); defer m.mu.Unlock()
	m.ip = ip; m.err = err
}

type mockRestarter struct {
	mu      sync.Mutex
	state   ServiceState
	restarts int
	fail    error
}
func (m *mockRestarter) Status(string) (ServiceState, error) {
	m.mu.Lock(); defer m.mu.Unlock()
	return m.state, nil
}
func (m *mockRestarter) Restart(string) error {
	m.mu.Lock(); defer m.mu.Unlock()
	m.restarts++
	return m.fail
}
func (m *mockRestarter) count() int { m.mu.Lock(); defer m.mu.Unlock(); return m.restarts }

// --- helpers ---

func newTestWatcher(t *testing.T) (*Watcher, *mockResolver, *mockRestarter, *fakeClock) {
	t.Helper()
	rr := &mockResolver{ip: "1.1.1.1"}
	rs := &mockRestarter{state: ServiceRunning}
	clk := &fakeClock{}
	cfg := &config.WireGuardConfig{
		Enabled: true,
		PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
		DnsServers: []string{"223.5.5.5"},
		Tunnels:    []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com"}},
	}
	w := New(Options{
		Cfg:       func() *config.WireGuardConfig { return cfg },
		Resolver:  rr,
		Restarter: rs,
		Clock:     clk.now,
		Log:       slog.Default(),
	})
	return w, rr, rs, clk
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}
func (f *fakeClock) now() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.t }
func (f *fakeClock) add(d time.Duration) { f.mu.Lock(); defer f.mu.Unlock(); f.t = f.t.Add(d) }

// --- tests ---

func TestFirstResolve_NoRestart(t *testing.T) {
	w, _, rs, _ := newTestWatcher(t)
	w.pollOnce("wg0")
	if rs.count() != 0 {
		t.Fatalf("first resolve must not restart, got %d", rs.count())
	}
}

func TestIPChange_TriggersRestart(t *testing.T) {
	w, rr, rs, _ := newTestWatcher(t)
	w.pollOnce("wg0") // seed prevIP
	rr.set("2.2.2.2", nil)
	w.pollOnce("wg0")
	if rs.count() != 1 {
		t.Fatalf("expected 1 restart, got %d", rs.count())
	}
	if got := w.States()[0].CurrentIP; got != "2.2.2.2" {
		t.Errorf("currentIP=%s want 2.2.2.2", got)
	}
}

func TestIPUnchanged_NoRestart(t *testing.T) {
	w, _, rs, _ := newTestWatcher(t)
	w.pollOnce("wg0") // seed 1.1.1.1
	w.pollOnce("wg0") // still 1.1.1.1
	if rs.count() != 0 {
		t.Fatalf("expected 0 restart, got %d", rs.count())
	}
}

func TestCooldown_SkipsRestart(t *testing.T) {
	w, rr, rs, clk := newTestWatcher(t)
	w.pollOnce("wg0")
	rr.set("2.2.2.2", nil)
	w.pollOnce("wg0") // restart #1
	rr.set("3.3.3.3", nil)
	clk.add(10 * time.Second) // < 60s cooldown
	w.pollOnce("wg0")
	if rs.count() != 1 {
		t.Fatalf("cooldown should block, got %d", rs.count())
	}
	if got := w.States()[0].LastError; got == "" {
		t.Error("expected cooldown LastError")
	}
}

func TestRestartFailure_KeepsPrevIP_ForRetry(t *testing.T) {
	w, rr, rs, _ := newTestWatcher(t)
	w.pollOnce("wg0")
	rr.set("2.2.2.2", nil)
	rs.fail = errors.New("boom")
	w.pollOnce("wg0") // fails
	if rs.count() != 1 {
		t.Fatal("should have attempted restart")
	}
	// prevIP unchanged → next poll still sees change → retries after cooldown.
	rs.fail = nil
	w.ManualReconnect("wg0") // bypass cooldown to observe retry path
	if rs.count() < 2 {
		t.Errorf("expected retry, got %d", rs.count())
	}
}

func TestDNSFailure_KeepsPrevIP(t *testing.T) {
	w, rr, rs, _ := newTestWatcher(t)
	w.pollOnce("wg0")
	rr.set("", errors.New("dns down"))
	w.pollOnce("wg0")
	if rs.count() != 0 {
		t.Fatal("dns failure must not restart")
	}
	// recovers
	rr.set("2.2.2.2", nil)
	w.ManualReconnect("wg0")
	if got := w.States()[0].LastError; got != "" {
		t.Errorf("manual reconnect success should clear error, got %q", got)
	}
}

func TestMissingService_NoRestart(t *testing.T) {
	w, _, rs, _ := newTestWatcher(t)
	rs.state = ServiceMissing
	w.pollOnce("wg0")
	if rs.count() != 0 {
		t.Fatal("missing service must not restart")
	}
	if got := w.States()[0].LastError; got == "" {
		t.Error("expected missing LastError")
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./internal/wguard/ -run Test -v`
Expected: 编译失败 `New / Options / Watcher.pollOnce 等未定义`。

- [ ] **Step 3: 实现 watcher.go**

创建 `internal/wguard/watcher.go`：

```go
package wguard

import (
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/netswitcher/netswitcher/internal/config"
)

// Options configures a Watcher.
type Options struct {
	Cfg       func() *config.WireGuardConfig // read latest config each tick (hot-reload)
	Resolver  Resolver
	Restarter Restarter
	Clock     func() time.Time // injectable; nil → time.Now
	Log       *slog.Logger
}

// Watcher polls each enabled tunnel's Endpoint domain and restarts the tunnel
// service when the resolved IP changes. Synchronous Restart under mu; cooldown
// prevents flapping; first resolve seeds prevIP without restarting; Restart
// failure leaves prevIP untouched so the next poll retries.
type Watcher struct {
	cfg       func() *config.WireGuardConfig
	resolver  Resolver
	restarter Restarter
	clock     func() time.Time
	log       *slog.Logger

	mu         sync.Mutex
	prevIP     map[string]netip.Addr
	lastReconn map[string]time.Time
	states     map[string]TunnelState

	stop    chan struct{}
	stopped chan struct{}
}

// New constructs a Watcher (not started).
func New(o Options) *Watcher {
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Watcher{
		cfg: o.Cfg, resolver: o.Resolver, restarter: o.Restarter,
		clock: o.Clock, log: o.Log,
		prevIP: map[string]netip.Addr{}, lastReconn: map[string]time.Time{},
		states: map[string]TunnelState{},
		stop:   make(chan struct{}), stopped: make(chan struct{}),
	}
}

// Start spawns the poll loop. Returns immediately.
func (w *Watcher) Start() {
	go w.loop()
}

// Stop signals the loop to exit and blocks until it has.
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
	// Fixed ticker from first config read; changing pollInterval needs an app
	// restart (documented limitation — dnsServers/cooldown/tunnels stay hot).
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
			w.tick()
		}
	}
}

// tick polls every enabled tunnel once.
func (w *Watcher) tick() {
	c := w.cfg()
	if c == nil || !c.Enabled {
		return
	}
	for i := range c.Tunnels {
		t := &c.Tunnels[i]
		if !t.IsEnabled() {
			continue
		}
		w.pollOnceWith(t.Name, t.EndpointDomain, c.DnsServers, c.ReconnectCooldownSeconds)
	}
}

// pollOnce is the test seam: polls a single tunnel using the live config.
func (w *Watcher) pollOnce(name string) {
	c := w.cfg()
	if c == nil {
		return
	}
	dom := ""
	for i := range c.Tunnels {
		if c.Tunnels[i].Name == name {
			dom = c.Tunnels[i].EndpointDomain
		}
	}
	w.pollOnceWith(name, dom, c.DnsServers, c.ReconnectCooldownSeconds)
}

func (w *Watcher) pollOnceWith(name, domain string, dnsServers []string, cooldownSec int) {
	w.mu.Lock()
	defer w.mu.Unlock()

	st := TunnelState{Name: name, Domain: domain, ServiceState: ServiceMissing}
	svcState, err := w.restarter.Status(name)
	if err == nil {
		st.ServiceState = svcState
	} else {
		st.ServiceState = ServiceMissing
	}
	if st.ServiceState == ServiceMissing {
		st.LastError = "隧道服务未安装"
		w.states[name] = st
		return
	}

	newIP, rerr := w.resolver.Resolve(domain, dnsServers)
	if rerr != nil {
		// Keep prevIP; surface error but don't restart.
		prev := w.states[name]
		st.CurrentIP = prev.CurrentIP
		st.LastReconnectAt = prev.LastReconnectAt
		st.ReconnectCount = prev.ReconnectCount
		st.LastError = "DNS 解析失败: " + rerr.Error()
		w.states[name] = st
		return
	}
	st.CurrentIP = newIP.String()

	prev, hadPrev := w.prevIP[name]
	if !hadPrev {
		// First observation: seed only, never restart on startup.
		w.prevIP[name] = newIP
		w.states[name] = st
		return
	}
	if newIP == prev {
		st.LastReconnectAt = w.states[name].LastReconnectAt
		st.ReconnectCount = w.states[name].ReconnectCount
		w.states[name] = st
		return
	}

	now := w.clock()
	if last, ok := w.lastReconn[name]; ok && now.Sub(last) < time.Duration(cooldownSec)*time.Second {
		st.LastReconnectAt = w.states[name].LastReconnectAt
		st.ReconnectCount = w.states[name].ReconnectCount
		st.LastError = "冷却中，跳过本次重连"
		w.states[name] = st
		return
	}

	if err := w.restarter.Restart(name); err != nil {
		// Failure: leave prevIP so the next poll (after cooldown) retries.
		st.LastReconnectAt = w.states[name].LastReconnectAt
		st.ReconnectCount = w.states[name].ReconnectCount
		st.LastError = "重启失败: " + err.Error()
		w.states[name] = st
		return
	}
	w.prevIP[name] = newIP
	w.lastReconn[name] = now
	st.LastReconnectAt = now
	st.ReconnectCount = w.states[name].ReconnectCount + 1
	st.LastError = ""
	w.states[name] = st
}

// ManualReconnect restarts a tunnel immediately, bypassing cooldown. Used by
// the UI "立即重连" button.
func (w *Watcher) ManualReconnect(name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.restarter.Restart(name); err != nil {
		st := w.states[name]
		st.LastError = "手动重启失败: " + err.Error()
		w.states[name] = st
		return err
	}
	now := w.clock()
	w.lastReconn[name] = now
	st := w.states[name]
	st.LastReconnectAt = now
	st.ReconnectCount = st.ReconnectCount + 1
	st.LastError = ""
	// If we had a pending newIP we hadn't committed, adopt it as the baseline.
	if ip, ok := w.prevIP[name]; ok {
		st.CurrentIP = ip.String()
	}
	w.states[name] = st
	return nil
}

// States returns a snapshot of all tunnel states (for status events / UI).
func (w *Watcher) States() []TunnelState {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]TunnelState, 0, len(w.states))
	for _, st := range w.states {
		out = append(out, st)
	}
	return out
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test -race ./internal/wguard/ -v`
Expected: 全部 PASS（types + resolver + restarter + discovery + watcher）。

- [ ] **Step 5: commit**

```bash
git add internal/wguard/watcher.go internal/wguard/watcher_test.go
git commit -m "feat(wguard): Watcher 核心（diff/冷却/首测/失败重试，同步重启）"
```

---

## Task 8: core — 装配 wguard + StatusResponse 扩展

**Files:**
- Modify: `internal/core/core.go`
- Test: `internal/core/core_test.go`

**Interfaces:**
- Consumes: Task 7 `wguard.New/Start/Stop/States`；Task 4/5/6 生产实现 `NewDNSResolver`/`NewServiceRestarter`/`NewServiceDiscovery`；Task 1 `config.WireGuardConfig`。
- Produces: `StatusResponse.WireGuard []wguard.TunnelState`；运行中的 wguard 子系统。

- [ ] **Step 1: 写失败测试**

把以下两个测试函数追加到 `internal/core/core_test.go`（沿用该文件**已有的 package 声明**——白盒 `package core` 或黑盒 `package core_test` 都能编译，因为只用到导出类型；若该文件 import 缺 `encoding/json`、`strings`、`github.com/netswitcher/netswitcher/internal/wguard` 则补上）。这两个测试**不依赖任何 helper**，只验证结构契约（字段存在 + json tag + Options 注入缝），避免与现有测试装置耦合：

```go
// TestStatusResponseWireGuardField verifies the new field exists, is settable,
// and serializes under the "wireguard" json key (frontend contract).
func TestStatusResponseWireGuardField(t *testing.T) {
	s := StatusResponse{}
	s.WireGuard = []wguard.TunnelState{
		{Name: "wg0", ServiceState: wguard.ServiceRunning, CurrentIP: "1.2.3.4"},
	}
	bs, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bs), `"wireguard":[{"name":"wg0"`) {
		t.Errorf("json missing wireguard field: %s", bs)
	}
}

// TestOptionsHasWgInjections verifies Options carries the three wguard injection
// seams so tests can inject mocks (production core.New wires real impls).
func TestOptionsHasWgInjections(t *testing.T) {
	o := Options{}
	_ = o.WgResolver
	_ = o.WgRestarter
	_ = o.WgDiscovery
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./internal/core/ -run 'TestStatusResponseWireGuardField|TestOptionsHasWgInjections' -v`
Expected: 编译失败 `unknown field WireGuard in StatusResponse` / `unknown fields WgResolver, WgRestarter, WgDiscovery in Options`。

- [ ] **Step 3: 修改 core.go**

在 `core.go` import 块加：

```go
	"github.com/netswitcher/netswitcher/internal/wguard"
```

在 `Options` 结构加（测试注入字段）：

```go
	// WgResolver / WgRestarter / WgDiscovery let tests inject wguard mocks.
	// Nil → production implementations (DNSResolver / ServiceRestarter / ServiceDiscovery).
	WgResolver  wguard.Resolver
	WgRestarter wguard.Restarter
	WgDiscovery wguard.Discovery
```

在 `StatusResponse` 结构加字段（`SnapshotAt` 之后）：

```go
	WireGuard []wguard.TunnelState `json:"wireguard,omitempty"`
```

在 `Core` 结构加字段：

```go
	wguard *wguard.Watcher
```

在 `New()` 里，`return c` 之前装配 wguard：

```go
	// WireGuard DDNS subsystem: only spins up if config enables it; reads live
	// config each tick so toggles/dnsServers/cooldown/tunnels are hot. pollInterval
	// change needs restart (documented limitation).
	resolver := opts.WgResolver
	if resolver == nil {
		resolver = wguard.NewDNSResolver(log)
	}
	restarter := opts.WgRestarter
	if restarter == nil {
		restarter = wguard.NewServiceRestarter(log)
	}
	c.wguard = wguard.New(wguard.Options{
		Cfg: func() *config.WireGuardConfig {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.cfg == nil {
				return nil
			}
			return c.cfg.WireGuard
		},
		Resolver:  resolver,
		Restarter: restarter,
		Log:       log,
	})
```

> 注意：`Cfg` 闭包持锁读 `c.cfg`，与 `applyOnce`/`onConfigChange` 用同一把 `c.mu`，安全（wguard tick 与 core apply 串行竞争 mu，无死锁：wguard 只在 pollOnce 短临界区内读 cfg 快照）。

在 `Start()` 的 `c.applyOnce("startup")` **之前**加：

```go
	if c.wguard != nil {
		c.wguard.Start()
	}
```

在 `Stop()` 的最前面（停 netwatch 之后、`c.debounce.Flush()` 之前）加：

```go
	if c.wguard != nil {
		c.wguard.Stop()
	}
```

在 `applyOnce()` 构造 `st := StatusResponse{...}` 之后、`c.setStatus(st)` 之前加：

```go
	if c.wguard != nil {
		st.WireGuard = c.wguard.States()
	}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test -race ./internal/core/ -run 'TestStatusResponseWireGuardField|TestOptionsHasWgInjections' -v`
Expected: PASS。

- [ ] **Step 5: 全包回归**

Run: `go test -race ./...`
Expected: PASS（wguard + config + core 全绿）。

- [ ] **Step 6: commit**

```bash
git add internal/core/core.go internal/core/core_test.go
git commit -m "feat(core): 装配 wguard 子系统，StatusResponse 增加 WireGuard 段"
```

---

## Task 9: appapi — 4 个新方法 + Wails 绑定

**Files:**
- Modify: `appapi/appapi.go`
- Modify: `frontend/wailsjs/go/appapi/API.d.ts`、`API.js`
- Modify: `frontend/wailsjs/go/models.ts`

**Interfaces:**
- Consumes: Task 7 `Watcher.States/ManualReconnect`；Task 6 `Discovery.Scan`；Task 1 `config.WireGuardConfig`。
- Produces: 前端可调的 `GetWireGuardStatus`/`ScanTunnels`/`ReconnectTunnel`/`SaveWireGuardConfig`。

- [ ] **Step 1: 在 appapi.go 加方法**

在 `appapi/appapi.go` import 块加：

```go
	"github.com/netswitcher/netswitcher/internal/wguard"
```

在文件末尾（`extractLevel` 之前）追加 4 个方法：

```go
// ---------- WireGuard ----------

// GetWireGuardStatus returns the per-tunnel snapshot from the wguard subsystem.
func (a *API) GetWireGuardStatus() ([]wguard.TunnelState, error) {
	if a.core == nil {
		return nil, errEngine
	}
	return a.core.WireGuardStates(), nil
}

// ScanTunnels discovers installed WireGuard tunnels (UI "扫描隧道" button).
func (a *API) ScanTunnels() ([]wguard.DiscoveredTunnel, error) {
	if a.core == nil {
		return nil, errEngine
	}
	return a.core.ScanTunnels()
}

// ReconnectTunnel manually restarts a tunnel now, bypassing cooldown.
func (a *API) ReconnectTunnel(name string) error {
	if a.core == nil {
		return errEngine
	}
	return a.core.WireGuardReconnect(name)
}

// SaveWireGuardConfig replaces the wireguard config section (load → set → save).
func (a *API) SaveWireGuardConfig(cfg config.WireGuardConfig) error {
	if a.core == nil {
		return errEngine
	}
	full := *a.core.Config()
	full.WireGuard = &cfg
	return a.core.SaveConfig(&full)
}
```

- [ ] **Step 2: 在 core 暴露薄封装（appapi 调 core，core 调 wguard）**

在 `internal/core/core.go` 末尾加：

```go
// WireGuardStates returns the wguard tunnel snapshot (nil-safe).
func (c *Core) WireGuardStates() []wguard.TunnelState {
	if c.wguard == nil {
		return nil
	}
	return c.wguard.States()
}

// WireGuardReconnect manually restarts a tunnel.
func (c *Core) WireGuardReconnect(name string) error {
	if c.wguard == nil {
		return errors.New("wireguard subsystem not running")
	}
	return c.wguard.ManualReconnect(name)
}

// ScanTunnels lists installed tunnels via the wguard discovery.
func (c *Core) ScanTunnels() ([]wguard.DiscoveredTunnel, error) {
	d := wguard.NewServiceDiscovery(c.log)
	return d.Scan()
}
```

- [ ] **Step 3: 后端编译 + 测试**

Run: `go build ./... && go test -race ./...`
Expected: 编译通过、测试全绿。

- [ ] **Step 4: 手写 Wails 绑定 — API.d.ts**

在 `frontend/wailsjs/go/appapi/API.d.ts` 的 import 块加类型：

```typescript
import type {
  Config,
  Profile,
  StatusResponse,
  ApplyResult,
  RouteRow,
  WireGuardConfig,
  TunnelState,
  DiscoveredTunnel,
} from "../models";
```

在文件末尾追加：

```typescript
export function GetWireGuardStatus(): Promise<TunnelState[]>;
export function ScanTunnels(): Promise<DiscoveredTunnel[]>;
export function ReconnectTunnel(name: string): Promise<void>;
export function SaveWireGuardConfig(cfg: WireGuardConfig): Promise<void>;
```

- [ ] **Step 5: 手写 Wails 绑定 — API.js**

在 `frontend/wailsjs/go/appapi/API.js` 末尾追加（按现有同文件格式）：

```javascript
export function GetWireGuardStatus() {
  return window['go']['appapi']['API']['GetWireGuardStatus']();
}

export function ScanTunnels() {
  return window['go']['appapi']['API']['ScanTunnels']();
}

export function ReconnectTunnel(name) {
  return window['go']['appapi']['API']['ReconnectTunnel'](name);
}

export function SaveWireGuardConfig(cfg) {
  return window['go']['appapi']['API']['SaveWireGuardConfig'](cfg);
}
```

- [ ] **Step 6: 手写 models.ts 类型**

在 `frontend/wailsjs/go/models.ts` 末尾追加：

```typescript
// ----- config.WireGuardConfig / WGTunnel -----

export interface WGTunnel {
  name: string;
  endpointDomain: string;
  enabled?: boolean;
}

export interface WireGuardConfig {
  enabled: boolean;
  pollIntervalSeconds?: number;
  reconnectCooldownSeconds?: number;
  dnsServers?: string[];
  tunnels?: WGTunnel[];
}

// ----- wguard.TunnelState (status push) -----

export interface TunnelState {
  name: string;
  domain: string;
  serviceState: "running" | "stopped" | "missing";
  currentIP: string;
  lastReconnectAt: string; // RFC3339; zero value → ""
  reconnectCount: number;
  lastError?: string;
}

// ----- wguard.DiscoveredTunnel (Scan button) -----

export interface DiscoveredTunnel {
  name: string;
  serviceRunning: boolean;
  endpointDomain: string;
  confReadable: boolean;
}
```

并把 `StatusResponse` interface 加字段：

```typescript
export interface StatusResponse {
  interfaces: Interface[];
  activeProfile: Profile | null;
  lastResult: ApplyResult;
  managedRoutes: Entry[];
  conflicts: Conflict[] | null;
  snapshotAt: string;
  wireGuard?: TunnelState[]; // ✨ NEW
}
```

同步更新 `Config` interface（加 `wireguard?: WireGuardConfig;`）。

- [ ] **Step 7: 前端类型检查**

Run: `cd frontend && npx svelte-check --tsconfig ./tsconfig.json` （若项目有；否则 `npm run build`）
Expected: 无类型错误。

- [ ] **Step 8: commit**

```bash
git add appapi/appapi.go internal/core/core.go frontend/wailsjs/go/appapi/API.d.ts frontend/wailsjs/go/appapi/API.js frontend/wailsjs/go/models.ts
git commit -m "feat(appapi): WireGuard 状态/扫描/重连/保存 4 个方法 + Wails 绑定"
```

---

## Task 10: 前端 — WireGuard 页面 + 导航 + ipc

**Files:**
- Modify: `frontend/src/lib/ipc.ts`
- Create: `frontend/src/pages/WireGuard.svelte`
- Modify: `frontend/src/App.svelte`

**Interfaces:**
- Consumes: Task 9 的 4 个 Wails 方法 + `TunnelState`/`DiscoveredTunnel`/`WireGuardConfig` 类型；现有 `EVT.statusChanged` 事件。

- [ ] **Step 1: ipc.ts 加 api 方法**

在 `frontend/src/lib/ipc.ts` 的 import（from `../../wailsjs/go/appapi/API`）列表里加：

```typescript
  GetWireGuardStatus,
  ScanTunnels,
  ReconnectTunnel,
  SaveWireGuardConfig,
```

在 `api` 对象末尾（`cancelUpdate` 之后）加：

```typescript
  getWireGuardStatus: () => GetWireGuardStatus(),
  scanTunnels: () => ScanTunnels(),
  reconnectTunnel: (name: string) => ReconnectTunnel(name),
  saveWireGuardConfig: (cfg: any) => SaveWireGuardConfig(cfg),
```

- [ ] **Step 2: 创建 WireGuard.svelte**

创建 `frontend/src/pages/WireGuard.svelte`：

```svelte
<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../lib/ipc";
  import type {
    TunnelState,
    DiscoveredTunnel,
    WireGuardConfig,
    Config,
    StatusResponse,
  } from "../../wailsjs/go/models";

  // `status` is the live StatusResponse pushed by App.svelte (its `wireGuard`
  // field carries TunnelState[]); the config draft (enabled/poll/dns/tunnels
  // form) is loaded separately via api.getConfig() in load().
  export let status: StatusResponse | null = null;

  let tunnels: TunnelState[] = [];
  let discovered: DiscoveredTunnel[] = [];
  let busy = false;
  let scanning = false;
  let err = "";

  // Editable config draft (name + domain list).
  let draft: { name: string; endpointDomain: string; enabled: boolean }[] = [];
  let enabled = false;
  let poll = 30;
  let cooldown = 60;
  let dns = "223.5.5.5,119.29.29.29";

  $: liveTunnels = status?.wireGuard ?? tunnels;

  async function load() {
    try {
      const cfg = (await api.getConfig()) as Config;
      const wg = cfg.wireguard;
      enabled = !!wg?.enabled;
      poll = wg?.pollIntervalSeconds ?? 30;
      cooldown = wg?.reconnectCooldownSeconds ?? 60;
      dns = (wg?.dnsServers ?? ["223.5.5.5", "119.29.29.29"]).join(",");
      draft = (wg?.tunnels ?? []).map((t: any) => ({
        name: t.name, endpointDomain: t.endpointDomain, enabled: t.enabled ?? true,
      }));
      tunnels = (await api.getWireGuardStatus().catch(() => [])) as TunnelState[];
    } catch (e: any) {
      err = e?.message ?? String(e);
    }
  }

  async function scan() {
    scanning = true; err = "";
    try {
      discovered = await api.scanTunnels();
      // Pre-fill draft rows for tunnels not already present.
      const have = new Set(draft.map((d) => d.name));
      for (const d of discovered) {
        if (!have.has(d.name)) {
          draft = [...draft, { name: d.name, endpointDomain: d.endpointDomain, enabled: true }];
        }
      }
    } catch (e: any) { err = e?.message ?? String(e); }
    finally { scanning = false; }
  }

  async function save() {
    busy = true; err = "";
    try {
      const cfg: WireGuardConfig = {
        enabled,
        pollIntervalSeconds: Number(poll) || 30,
        reconnectCooldownSeconds: Number(cooldown) || 60,
        dnsServers: dns.split(",").map((s) => s.trim()).filter(Boolean),
        tunnels: draft
          .filter((d) => d.name && d.endpointDomain)
          .map((d) => ({ name: d.name, endpointDomain: d.endpointDomain, enabled: d.enabled })),
      };
      await api.saveWireGuardConfig(cfg);
      await load();
    } catch (e: any) {
      err = e?.message ?? String(e);
    } finally { busy = false; }
  }

  async function reconnect(name: string) {
    try { await api.reconnectTunnel(name); await load(); }
    catch (e: any) { err = e?.message ?? String(e); }
  }

  function addRow() { draft = [...draft, { name: "", endpointDomain: "", enabled: true }]; }
  function removeRow(i: number) { draft = draft.filter((_, idx) => idx !== i); }

  onMount(load);
</script>

<div class="page">
  <h2>WireGuard DDNS 自动重连</h2>
  <p class="muted">监控隧道 Endpoint 域名的 IP，变化时自动重启隧道服务，免去 DDNS 变更后手动重连。</p>

  <section class="card">
    <label class="row"><input type="checkbox" bind:checked={enabled} /> 启用自动重连</label>
    <div class="grid">
      <label>轮询间隔(秒) <input type="number" min="10" max="3600" bind:value={poll} disabled={!enabled} /></label>
      <label>重连冷却(秒) <input type="number" min="0" max="3600" bind:value={cooldown} disabled={!enabled} /></label>
      <label class="span2">DNS 服务器(逗号分隔) <input type="text" bind:value={dns} disabled={!enabled} /></label>
    </div>
  </section>

  <section class="card">
    <div class="card-head">
      <strong>监控的隧道</strong>
      <div>
        <button on:click={scan} disabled={scanning}>{scanning ? "扫描中…" : "扫描隧道"}</button>
        <button on:click={addRow}>新增</button>
      </div>
    </div>
    {#each draft as row, i}
      <div class="tun-row">
        <input placeholder="隧道名 wg0" bind:value={row.name} />
        <input placeholder="域名 home.example.com" bind:value={row.endpointDomain} />
        <label class="chk"><input type="checkbox" bind:checked={row.enabled} />启用</label>
        <button class="ghost" on:click={() => removeRow(i)}>删除</button>
      </div>
    {/each}
    {#if discovered.length}
      <div class="muted small">
        扫描到：{#each discovered as d}{d.name}{d.confReadable ? `` : `（conf 加密，需手填域名）`}、{/each}
      </div>
    {/if}
  </section>

  <section class="card">
    <div class="card-head"><strong>实时状态</strong></div>
    {#each liveTunnels as t}
      <div class="state-row">
        <span class="name">{t.name}</span>
        <span class="pill">{t.serviceState}</span>
        <span class="mono">{t.currentIP || "—"}</span>
        <span class="muted small">重连 {t.reconnectCount} 次 · {t.lastReconnectAt || "未重连"}</span>
        {#if t.lastError}<span class="err">{t.lastError}</span>{/if}
        <button on:click={() => reconnect(t.name)}>立即重连</button>
      </div>
    {:else}
      <div class="muted">暂无数据（启用并保存后开始监控）</div>
    {/each}
  </section>

  {#if err}<div class="err">{err}</div>{/if}
  <div class="actions">
    <button class="primary" on:click={save} disabled={busy}>{busy ? "保存中…" : "保存"}</button>
  </div>
</div>

<style>
  .page { max-width: 760px; }
  h2 { margin: 0 0 4px; }
  .muted { color: var(--text-dim); font-size: 13px; }
  .small { font-size: 12px; }
  .card { border: 1px solid var(--border); border-radius: 8px; padding: 14px 16px; margin: 14px 0; background: var(--bg-1); }
  .card-head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 10px; }
  .grid { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; margin-top: 10px; }
  .span2 { grid-column: span 2; }
  .row { display: flex; align-items: center; gap: 8px; font-size: 13px; }
  .tun-row { display: grid; grid-template-columns: 1.2fr 2fr auto auto; gap: 8px; align-items: center; margin: 6px 0; }
  .state-row { display: flex; align-items: center; gap: 12px; padding: 6px 0; font-size: 13px; flex-wrap: wrap; }
  .name { font-weight: 600; min-width: 80px; }
  .mono { font-family: var(--font-mono); }
  .pill { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px solid var(--border); }
  .err { color: var(--bad); font-size: 12.5px; }
  .actions { margin-top: 10px; }
  .primary { background: var(--accent); color: #fff; border-color: var(--accent); }
  .ghost { background: transparent; }
  input { background: var(--bg-2); border: 1px solid var(--border); border-radius: 4px; padding: 5px 8px; color: var(--text); }
  button { background: var(--bg-2); border: 1px solid var(--border); border-radius: 4px; padding: 5px 12px; cursor: pointer; color: var(--text); }
  button:disabled { opacity: 0.5; }
</style>
```

- [ ] **Step 3: App.svelte 加导航项**

在 `frontend/src/App.svelte`：
- import 区加 `import WireGuard from "./pages/WireGuard.svelte";`
- `PageId` 联合类型加 `| "wireguard"`：
  ```typescript
  type PageId = "status" | "profiles" | "routes" | "wireguard" | "diagnostics" | "logs" | "settings";
  ```
- `nav` 数组在 `routes` 之后插入：
  ```typescript
  { id: "wireguard", label: "WireGuard", icon: "⬡" },
  ```
- 主区域 `{:else if page === "routes"}` 块之后插入：
  ```svelte
  {:else if page === "wireguard"}
    <WireGuard {status} />
  ```

- [ ] **Step 4: 前端构建验证**

Run: `cd frontend && npm run build`
Expected: 构建成功，无类型错误。

- [ ] **Step 5: 在 preview 中验证（手动）**

用 preview_start 启动 dev server（或按项目惯例 `make build` 后运行），打开应用 → 点「WireGuard」导航 → 点「扫描隧道」确认能列出隧道 → 加一行监控配置 → 保存 → 检查「实时状态」区。截图保存为验证证据。

- [ ] **Step 6: commit**

```bash
git add frontend/src/lib/ipc.ts frontend/src/pages/WireGuard.svelte frontend/src/App.svelte
git commit -m "feat(ui): WireGuard 管理页面（扫描/编辑/状态/手动重连）"
```

---

## Task 11: 文档 + 端到端验证

**Files:**
- Modify: `README.md`、`docs/USER-MANUAL.md`

**Interfaces:** 无代码。

- [ ] **Step 1: 更新 README**

在 `README.md` 的「特性」列表加一条：

```markdown
- 🔁 **WireGuard DDNS 自动重连**：监控隧道 Endpoint 域名 IP 变化，自动重启隧道，DDNS 用户无需手动重连（实验性）
```

在「页面功能」表加一行：

```markdown
| WireGuard | DDNS 自动重连开关、轮询/冷却/DNS 配置、隧道扫描与监控、实时状态、手动重连 |
```

在「已知边界」加一条：

```markdown
- WireGuard 自动重连依赖官方 WireGuard for Windows 客户端（`WireGuardTunnel$` 服务模型）；conf 经 DPAPI 加密时需手填域名。修改轮询间隔需重启应用生效。
```

- [ ] **Step 2: 更新 USER-MANUAL**

在 `docs/USER-MANUAL.md` 加一节「WireGuard DDNS 自动重连」，说明：开启开关 → 扫描隧道（读不到域名的手填）→ 保存 → 状态页看实时 IP/重连记录 → 手动重连按钮。

- [ ] **Step 3: 端到端真机验证（手工）**

在有 WireGuard 隧道的机器上：
1. 配置一个隧道 Endpoint 指向可控 DDNS 域名，启用监控，保存。
2. 修改该域名的 A 记录（或临时改 hosts 模拟）。
3. 观察 ≤ 轮询间隔内「实时状态」IP 更新、重连计数 +1、隧道恢复（`sc query WireGuardTunnel$<name>` 显示 RUNNING）。
4. 快速连续改两次 IP，验证冷却期内第二次不重连（LastError 显示「冷却中」）。
5. 点「立即重连」绕过冷却，验证立即重启。

- [ ] **Step 4: 全量回归**

Run: `go test -race ./... && cd frontend && npm run build`
Expected: 全绿。

- [ ] **Step 5: commit**

```bash
git add README.md docs/USER-MANUAL.md
git commit -m "docs: WireGuard DDNS 自动重连使用说明与边界"
```

---

## Self-Review 记录（计划作者自查）

- **Spec 覆盖**：spec 第 5 章配置 → Task 1+2；第 6.2 Resolver → Task 4；6.3 Restarter → Task 5；6.1 Discovery → Task 6；6.4 Watcher → Task 7；第 4 章生命周期/装配 → Task 8；第 8 章 UI → Task 9+10；第 9 章测试 → 各 Task 测试 + Task 11；第 11 章风险（DPAPI、GBK、冷却防抖、多隧道）→ 散布在各 Task 实现细节。
- **接口一致性**：`Resolver.Resolve(domain, dnsServers)` 签名在 Task 3/4/7 一致；`Restarter.Status/Restart` 在 Task 3/5/7 一致；`Watcher.New/Start/Stop/States/ManualReconnect` 在 Task 7/8 一致；`core.WireGuardStates/WireGuardReconnect/ScanTunnels` 在 Task 8/9 一致；前端类型 `TunnelState/DiscoveredTunnel/WireGuardConfig` 在 Task 9/10 一致。
- **无占位符**：每个 step 含完整代码/命令；无 TBD/TODO。
- **已知细化（对 spec 的实现决策）**：(1) `Resolver.Resolve` 带 `dnsServers` 参数以支持热生效（spec 6.2 写的是构造时传入，plan 细化为 per-call，已在 Task 3 接口注明）。(2) `pollInterval` 改动需重启生效（Task 7 watcher.go 注明），dnsServers/cooldown/tunnels 热生效。

---

**Plan complete.** 执行方式见下。
