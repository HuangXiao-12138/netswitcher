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
	// OnStateChange is invoked after each poll cycle / manual reconnect to signal
	// that tunnel states may have changed — the host re-reads States() and pushes
	// a fresh status event to the UI. Optional; nil-safe. Called outside watcher
	// locks, so the callback must not block on the watcher.
	OnStateChange func()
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

	stop          chan struct{}
	stopped       chan struct{}
	poke          chan struct{} // buffered(1): Poke() requests an immediate poll
	onStateChange func()        // host callback after states may have changed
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
		poke: make(chan struct{}, 1), onStateChange: o.OnStateChange,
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

// Poke requests an immediate poll cycle without waiting for the next ticker
// interval. Non-blocking and coalescing: if a poll is already pending the
// request is ignored (one Poke ⇒ at most one extra poll). Used after a config
// save so newly-configured tunnels are polled within seconds instead of waiting
// up to PollIntervalSeconds. Safe to call after Stop (the loop has exited, so
// any queued request just sits in the buffer unconsumed).
func (w *Watcher) Poke() {
	select {
	case w.poke <- struct{}{}:
	default:
	}
}

// notify signals the host that tunnel states may have changed so it can re-read
// States() and push a fresh status event. Called after every poll cycle and
// manual reconnect. Nil-safe; invoked outside watcher locks.
func (w *Watcher) notify() {
	if w.onStateChange != nil {
		w.onStateChange()
	}
}

// markDisabled records the "监控已禁用" state for a tunnel whose monitoring is
// turned off (global enabled=false or per-tunnel enabled=false). Without this
// the UI keeps showing the stale running snapshot from the last poll after the
// user disables monitoring.
func (w *Watcher) markDisabled(name string) {
	w.setState(name, TunnelState{Name: name, ServiceState: ServiceDisabled, LastError: "监控已禁用"})
}

func (w *Watcher) loop() {
	defer close(w.stopped)
	interval := w.pollInterval()
	ticker := time.NewTicker(interval)
	// 闭包捕获 ticker 变量：下面的间隔热更新会重建 ticker，退出时 defer 停的是
	// 最后一个；被替换下来的旧 ticker 已就地 Stop，避免泄漏。
	defer func() { ticker.Stop() }()
	for {
		select {
		case <-w.stop:
			return
		case <-w.poke:
			w.safeTick()
		case <-ticker.C:
			w.safeTick()
		}
		// 热更新轮询间隔（M8）：保存配置改了 pollIntervalSeconds，下一轮即生效，
		// 无需重启应用。select 处理完再比较当前间隔，变了就 Stop 旧 ticker 建新的。
		if ni := w.pollInterval(); ni != interval {
			interval = ni
			ticker.Stop()
			ticker = time.NewTicker(interval)
		}
	}
}

// pollInterval 返回当前配置的轮询间隔；未配置或非法（<=0）时回落到默认 30s。
// loop 的初始化与热更新共用，避免 magic 30 散落两处漂移。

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
func (w *Watcher) pollInterval() time.Duration {
	const def = 30 * time.Second
	if c := w.cfg(); c != nil && c.PollIntervalSeconds > 0 {
		return time.Duration(c.PollIntervalSeconds) * time.Second
	}
	return def
}

func (w *Watcher) tick() {
	c := w.cfg()
	if c == nil {
		return
	}
	// 先对齐状态集合（H4）：删掉已不配置的隧道残留状态，再做后续处理——
	// 保证全局禁用 / 轮询 / 单条禁用分支面对的都是"当前配置隧道"。
	w.reconcile(c)
	// 全局禁用：把所有已配置隧道标记为"已禁用"，避免残留上次 poll 的 running
	// 快照误导前端（关闭开关后仍显示 running）。
	if !c.Enabled {
		any := false
		for i := range c.Tunnels {
			w.markDisabled(c.Tunnels[i].Name)
			any = true
		}
		if any {
			w.notify()
		}
		return
	}
	// Scan 失败不再连坐整轮（M9）：降级为逐隧道查服务状态构建 dmap，让 DNS 解析、
	// 单条禁用标记照常进行；查不到服务状态的隧道由 pollOnceWith 走 missing 分支。
	dmap := map[string]bool{} // name -> running
	if discovered, err := w.discovery.Scan(); err != nil {
		w.log.Warn("scan failed; falling back to per-tunnel status", "err", err)
		for i := range c.Tunnels {
			t := &c.Tunnels[i]
			if ss, serr := w.ctrl.Status(t.Name); serr == nil {
				dmap[t.Name] = ss == ServiceRunning
			}
		}
	} else {
		for _, dt := range discovered {
			dmap[dt.Name] = dt.ServiceRunning
		}
	}
	any := false
	for i := range c.Tunnels {
		t := &c.Tunnels[i]
		if !t.IsEnabled() {
			w.markDisabled(t.Name) // 单条禁用：标记，避免残留旧状态
			any = true
			continue
		}
		w.pollOnceWith(t.Name, t.EndpointDomain, dmap, c.DnsServers, c.ReconnectCooldownSeconds)
		any = true
	}
	// 只在确实处理了隧道时通知 host——避免无隧道时推送空状态干扰订阅者。
	if any {
		w.notify()
	}
}

// reconcile 按当前配置的隧道名集合清理残留状态（H4）：删除 states / lastReconn 中
// 不再配置的隧道条目。避免删除某条隧道后其旧 running 快照仍残留（前端显示幽灵隧道
// + 旧 IP）、同名隧道重新添加时读到陈旧计数 / 旧 IP，并回收 map 内存。仅持 stateMu
// （不取 restartMu），与 ManualReconnect 的 restartMu→stateMu 单向，无 AB-BA；
// 每轮 tick 开头、处理任何隧道之前调用一次。
func (w *Watcher) reconcile(c *config.WireGuardConfig) {
	want := make(map[string]struct{}, len(c.Tunnels))
	for i := range c.Tunnels {
		want[c.Tunnels[i].Name] = struct{}{}
	}
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	for name := range w.states {
		if _, ok := want[name]; !ok {
			delete(w.states, name)
			delete(w.lastReconn, name)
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
		// 失败也写一条完整状态（L7）：用当前服务状态填 ServiceState + 旧基准 IP，
		// 避免 LastError 落在空壳状态上（前端会把空 ServiceState 显示成与实际不符的态）。
		ss, _ := w.ctrl.Status(name)
		w.setState(name, TunnelState{
			Name:         name,
			Domain:       domain,
			ServiceState: ss,
			CurrentIP:    ep.IP.String(),
			LastError:    "手动热更新失败: " + err.Error(),
		})
		w.notify() // 失败也更新了状态 → 通知 host 推送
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
	w.notify() // 手动热更新成功 → 通知 host 推送新状态
	return nil
}
