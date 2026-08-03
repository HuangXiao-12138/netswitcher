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

// Endpoint 是一个 peer 的当前端点（来自 wg show endpoints）。
type Endpoint struct {
	PublicKey string     // base64 公钥（wg set peer 参数）
	IP        netip.Addr // 当前连接 IP（基准）
	Port      int        // 端口（wg set endpoint 复用）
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
