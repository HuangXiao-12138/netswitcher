package wguard

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/netswitcher/netswitcher/internal/config"
)

// Options configures a Watcher.
type Options struct {
	Cfg       func() *config.WireGuardConfig // read latest config each tick (hot-reload)
	Resolver  Resolver
	Ctrl      TunnelController // replaces Restarter (Status/Endpoints/SetEndpoint)
	Discovery Discovery         // tick uses Scan for service-state lookup
	Clock     func() time.Time // injectable; nil -> time.Now
	Log       *slog.Logger
}

// Watcher polls each enabled tunnel's Endpoint domain and hot-updates the
// WireGuard peer endpoint when the resolved IP changes (via wg set, zero
// downtime). Two locks (spec §11 / I-1):
//   - restartMu serializes the hot-update paths (pollOnceWith), held across
//     the slow Endpoints/Resolve/SetEndpoint so they don't fight over a tunnel.
//   - stateMu guards only lastReconn / states (short read-modify-write
//     critical sections), so States() returns in microseconds even while a
//     hot-update is mid-flight (apply / Status must not block on the watcher).
//
// Lock order is one-way: restartMu -> stateMu. States() acquires only stateMu,
// so there is no AB-BA cycle. Cooldown prevents flapping; baseline IP is read
// from `wg show endpoints` (no in-memory prevIP map).
type Watcher struct {
	cfg       func() *config.WireGuardConfig
	resolver  Resolver
	ctrl      TunnelController
	discovery Discovery
	clock     func() time.Time
	log       *slog.Logger

	restartMu  sync.Mutex // serializes hot-update paths (pollOnceWith)
	stateMu    sync.Mutex // guards lastReconn / states (short sections)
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
		cfg: o.Cfg, resolver: o.Resolver, ctrl: o.Ctrl, discovery: o.Discovery,
		clock: o.Clock, log: o.Log,
		lastReconn: map[string]time.Time{}, states: map[string]TunnelState{},
		stop: make(chan struct{}), stopped: make(chan struct{}),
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

// safeTick runs tick under panic recovery (spec §7): a panicking tick is
// logged and swallowed so the poll loop survives to the next tick instead
// of dying silently and leaving the user with no auto-reconnect.
func (w *Watcher) safeTick() {
	defer func() {
		if r := recover(); r != nil {
			w.log.Error("watcher tick panicked; continuing next tick", "panic", r)
		}
	}()
	w.tick()
}

// tick polls every enabled tunnel once. Configuration-driven: reads config
// for tunnel list, then Scan for service-state辅助.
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
	dmap := map[string]bool{} // name -> running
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
	// Scan-discovered but not configured running tunnels: hint.
	for _, dt := range discovered {
		if dt.ServiceRunning && !configured[dt.Name] {
			w.setState(dt.Name, TunnelState{
				Name: dt.Name, Domain: "", ServiceState: ServiceRunning,
				LastError: "发现未配置隧道（无域名，跳过）",
			})
		}
	}
}

// pollOnceWith polls a single tunnel. Full branch coverage (spec §6.3):
// (a) service state from dmap, (b) domain guard, (c) wg show endpoints (baseline),
// (d) DNS resolve, (e) compare + cooldown, (f) wg set hot-update, (g) bookkeeping.
func (w *Watcher) pollOnceWith(name, domain string, dmap map[string]bool, dnsServers []string, cooldownSec int) {
	w.restartMu.Lock()
	defer w.restartMu.Unlock()

	st := TunnelState{Name: name, Domain: domain}

	// (a) Service state from dmap (Scan result).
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

	// (b) Domain guard.
	if domain == "" {
		st.LastError = "无域名，跳过"
		w.setState(name, st)
		return
	}

	// (c) Read endpoint (baseline) via wg show — slow call, under restartMu.
	ep, err := w.ctrl.Endpoints(name)
	if err != nil {
		st.LastError = "读取端点失败: " + err.Error()
		w.setState(name, st)
		return
	}
	st.CurrentIP = ep.IP.String()

	// (d) Resolve domain via DNS — slow call, under restartMu.
	newIP, rerr := w.resolver.Resolve(domain, dnsServers)
	if rerr != nil {
		st.LastError = "DNS 解析失败: " + rerr.Error()
		w.setState(name, st)
		return
	}

	// (e) Compare + cooldown.
	if newIP == ep.IP {
		w.setState(name, st) // no change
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

	// (f) Hot-update via wg set — slow call, under restartMu.
	if serr := w.ctrl.SetEndpoint(name, ep.PublicKey, newIP, ep.Port); serr != nil {
		st.LastError = "热更新失败: " + serr.Error()
		w.setState(name, st)
		return
	}

	// (g) Success bookkeeping.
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

// States returns a snapshot of all tunnel states (for status events / UI).
// Takes only stateMu, so it returns in microseconds even while a hot-update
// is mid-flight under restartMu (spec §11: watcher must not block apply).
func (w *Watcher) States() []TunnelState {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	out := make([]TunnelState, 0, len(w.states))
	for _, st := range w.states {
		out = append(out, st)
	}
	return out
}

// setState stores one tunnel's state atomically under stateMu.
func (w *Watcher) setState(name string, st TunnelState) {
	w.stateMu.Lock()
	w.states[name] = st
	w.stateMu.Unlock()
}

// ManualReconnect performs a manual hot-update of a tunnel, ignoring cooldown.
// Acquires restartMu to serialize with automatic pollOnceWith operations.
// Returns error if the tunnel is not running, has no domain configured, DNS fails,
// or SetEndpoint fails. On success, updates state (increment ReconnectCount,
// clear LastError, update CurrentIP/LastReconnectAt).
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
