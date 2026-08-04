// Package core is the service's heart (spec §7.1). It owns all subsystems
// (config, iface manager, route engine, conflict detector, watchers),
// serializes applies, and exposes the operations the IPC layer proxies.
//
// Lifecycle:
//
//	c := New(opts)
//	c.Start()   // non-blocking: load config, start watchers, applyOnce("startup")
//	… run …
//	c.Stop()    // stop watchers; routes are NOT torn down (§7.1)
//
// onNetworkChange and onConfigChange funnel through a 1500ms debouncer into
// applyOnce so a flappy reconnect yields one apply.
package core

import (
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/netswitcher/netswitcher/internal/config"
	"github.com/netswitcher/netswitcher/internal/conflict"
	"github.com/netswitcher/netswitcher/internal/ifacemgr"
	"github.com/netswitcher/netswitcher/internal/netwatch"
	"github.com/netswitcher/netswitcher/internal/nrpt"
	"github.com/netswitcher/netswitcher/internal/routeengine"
	"github.com/netswitcher/netswitcher/internal/state"
	"github.com/netswitcher/netswitcher/internal/wguard"
)

// Options configures a Core.
type Options struct {
	ConfigPath string
	StatePath  string
	LogLevel   string
	LogDir     string
	// PollInterval overrides the default 2s netwatch interval (mostly for tests).
	PollInterval time.Duration
	// Debounce overrides the default 1500ms apply debounce (mostly for tests).
	Debounce time.Duration
	// ApplyExec lets tests inject a mock route executor. Nil → real route.exe.
	ApplyExec routeengine.Executor
	// MetricSetter lets tests inject a mock. Nil → real netsh.
	MetricSetter routeengine.MetricSetter
	// NrptSetter lets tests inject a mock. Nil → real PowerShell NRPT setter.
	NrptSetter nrpt.Setter
	// WgResolver / WgController / WgDiscovery / WgPathFinder let tests inject
	// wguard mocks. Nil → production implementations.
	WgResolver   wguard.Resolver
	WgController wguard.TunnelController
	WgDiscovery  wguard.Discovery
	WgPathFinder wguard.PathFinder // nil → wguard.DefaultWgExePath
}

// StatusResponse is the data the IPC GetStatus / SubscribeStatus push to GUIs.
type StatusResponse struct {
	Interfaces    []ifacemgr.Interface    `json:"interfaces"`
	ActiveProfile *config.Profile         `json:"activeProfile"`
	LastResult    routeengine.ApplyResult `json:"lastResult"`
	ManagedRoutes []state.Entry           `json:"managedRoutes"`
	Conflicts     []conflict.Conflict     `json:"conflicts"`
	SnapshotAt    time.Time               `json:"snapshotAt"`
	WireGuard     []wguard.TunnelState    `json:"wireguard,omitempty"`
	WireGuardError string               `json:"wireguardError,omitempty"`
}

// Core owns the live service state.
type Core struct {
	opts Options
	log  *slog.Logger

	mu  sync.Mutex // serializes applyOnce / config mutation
	cfg *config.Config

	cfgWatcher *config.Watcher
	ifaceMgr   *ifacemgr.Manager
	store      *state.Store
	engine     *routeengine.Engine
	conflict   *conflict.Detector
	netwatch          *netwatch.Watcher
	wguard            *wguard.Watcher
	wgDisabledReason  string // wg.exe missing reason (empty = normal)
	debounce          *Debouncer

	statusMu     sync.RWMutex
	statusCbs    map[int64]func(StatusResponse)
	statusNextID int64
	lastStatus   StatusResponse

	started bool
}

// New constructs a Core. Call Start to begin operating.
func New(opts Options, log *slog.Logger) (*Core, error) {
	if opts.ConfigPath == "" {
		return nil, errors.New("core: ConfigPath required")
	}
	if opts.StatePath == "" {
		return nil, errors.New("core: StatePath required")
	}
	if log == nil {
		log = slog.Default()
	}

	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		// Spec §14: a bad config on disk is not fatal; start with empty and
		// log loudly. The GUI can re-save a corrected config.
		log.Error("config load failed; starting empty", "err", err, "path", opts.ConfigPath)
		cfg = &config.Config{Version: config.SchemaVersion, LogLevel: opts.LogLevel}
	}

	c := &Core{
		opts:     opts,
		log:      log,
		cfg:      cfg,
		ifaceMgr: ifacemgr.New(),
		store:    state.New(opts.StatePath),
		conflict: conflict.New(log),
	}

	debounce := opts.Debounce
	if debounce <= 0 {
		debounce = 1500 * time.Millisecond
	}
	c.debounce = NewDebouncer(debounce)

	exec := opts.ApplyExec
	if exec == nil {
		exec = &routeengine.Exec{}
	}
	ms := opts.MetricSetter
	if ms == nil {
		ms = &routeengine.NetshMetric{}
	}
	ns := opts.NrptSetter
	if ns == nil {
		ns = &nrpt.PowerShellSetter{}
	}
	c.engine = routeengine.New(exec, ms, c.store, log, routeengine.WithNrpt(ns))

	// WireGuard DDNS subsystem: wg.exe probe + assembly.
	// If wg.exe is not found the watcher stays nil and wgDisabledReason carries
	// a user-facing message (surfaced via StatusResponse.WireGuardError).
	resolver := opts.WgResolver
	if resolver == nil {
		resolver = wguard.NewDNSResolver(log)
	}
	finder := opts.WgPathFinder
	if finder == nil {
		finder = wguard.DefaultWgExePath
	}
	var wgWatcher *wguard.Watcher
	var wgReason string
	if wgPath := finder(); wgPath == "" {
		log.Warn("wg.exe not found; WireGuard auto-reconnect disabled")
		wgReason = "未检测到 wg.exe，自动重连不可用，请安装官方 WireGuard"
	} else {
		ctrl := opts.WgController
		if ctrl == nil {
			ctrl = wguard.NewWgExeController(log)
		}
		disc := opts.WgDiscovery
		if disc == nil {
			disc = wguard.NewServiceDiscovery(log)
		}
		wgWatcher = wguard.New(wguard.Options{
			Cfg: func() *config.WireGuardConfig {
				c.mu.Lock()
				defer c.mu.Unlock()
				if c.cfg == nil {
					return nil
				}
				return c.cfg.WireGuard
			},
			Resolver:  resolver,
			Ctrl:      ctrl,
			Discovery: disc,
			Log:       log,
			// 每轮 poll / 手动重连后回调：刷新 lastStatus 的 WireGuard 字段并重发，
			// 让前端无需等下次路由 apply 即可看到 wg 状态变化（IP 变、热更新、服务断开）。
			OnStateChange: c.onWireGuardStateChange,
		})
	}
	c.wguard = wgWatcher
	c.wgDisabledReason = wgReason

	return c, nil
}

// Start loads config, spins up watchers, and emits an initial apply.
func (c *Core) Start() error {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return errors.New("core already started")
	}
	c.started = true
	c.mu.Unlock()

	// Config watcher → reload + apply on external edits.
	w, err := config.NewWatcher(c.opts.ConfigPath, c.onConfigChange)
	if err != nil {
		c.log.Error("config watcher setup failed", "err", err)
	} else if err := w.Start(); err != nil {
		c.log.Error("config watcher start failed", "err", err)
	} else {
		c.cfgWatcher = w
	}

	// Network watcher → debounced apply.
	c.netwatch = netwatch.New(c.ifaceMgr, c.onNetworkChange, c.opts.PollInterval, c.log)
	c.netwatch.Start()

	// WireGuard DDNS watcher.
	if c.wguard != nil {
		c.wguard.Start()
		// 启动后立即轮询一次，不等首个轮询周期——否则已配置隧道要等 30s tick
		// 才有状态，期间前端误显示"保存后开始监控"。Poke 异步，poll 完成后经
		// OnStateChange 回调推送刷新后的 status。
		c.wguard.Poke()
	}

	// Initial apply.
	c.applyOnce("startup")
	// Settlement: at startup DHCP / interfaces may not be ready, leaving rules
	// skipped (no gateway yet). Re-apply after a delay, then periodically retry
	// until nothing is skipped (bounded) — covers slow DHCP / gateway arrival.
	go c.settleLoop()
	return nil
}

// settleLoop re-applies after startup to catch rules that were skipped because
// their interface / gateway wasn't ready yet (DHCP still negotiating, etc.).
// Stops once a pass has zero skipped rules, or after maxRetries (5 min cap).
// Triggered only by Start.
func (c *Core) settleLoop() {
	time.Sleep(3 * time.Second)
	const maxRetries = 10 // 10 × 30s = 5min cap
	for i := 0; i < maxRetries; i++ {
		st := c.ApplyOnce("settle_retry")
		if len(st.Skipped) == 0 {
			return
		}
		time.Sleep(30 * time.Second)
	}
	c.log.Warn("settle: skipped rules remained after retries", "retries", maxRetries)
}

// Stop tears down watchers. Per spec §7.1, routes are NOT cleaned up — a
// service stop must not sever the user's connectivity. The debouncer is
// flushed so a pending change-driven apply completes first.
func (c *Core) Stop() {
	if c.netwatch != nil {
		c.netwatch.Stop()
	}
	if c.wguard != nil {
		c.wguard.Stop()
	}
	c.debounce.Flush()
	if c.cfgWatcher != nil {
		_ = c.cfgWatcher.Close()
	}
}

// ApplyOnce is the IPC ApplyNow entrypoint. It is serialized against config
// changes and other applies.
func (c *Core) ApplyOnce(reason string) routeengine.ApplyResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.applyOnce(reason).LastResult
}

// applyOnce is the un-locked inner; caller holds c.mu. It snapshots,
// reconciles, checks cheap conflicts, and emits a status event.
func (c *Core) applyOnce(reason string) StatusResponse {
	snap, err := c.ifaceMgr.Snapshot()
	if err != nil {
		c.log.Error("interface snapshot failed; proceeding with empty", "err", err)
	}

	profile := c.cfg.ActiveProfileOrDefault()
	result := c.engine.Apply(profile, snap, reason)

	// Re-snapshot AFTER apply: applyMetrics changes interface metrics via netsh,
	// so the pre-apply snapshot above still holds the OLD metrics. Without this
	// the status push (and the Status page) shows stale metric values — the
	// "apply ran but metric didn't update" bug.
	if postSnap, err := c.ifaceMgr.Snapshot(); err == nil {
		snap = postSnap
	}

	wantsDefault := profile != nil && profile.AutoManage() &&
		(profile.DefaultRouteInterface != "" ||
			(profile.MetricPolicy != nil && profile.MetricPolicy.PreferredInterface != ""))
	conflicts := c.conflict.CheckVPN(snap, wantsDefault)

	st := StatusResponse{
		Interfaces:    snap.Interfaces,
		ActiveProfile: profile,
		LastResult:    result,
		ManagedRoutes: c.ManagedRoutes(),
		Conflicts:     conflicts,
		SnapshotAt:    snap.TakenAt,
	}
	if c.wgDisabledReason != "" {
		st.WireGuardError = c.wgDisabledReason
	}
	if c.wguard != nil {
		st.WireGuard = c.wguard.States()
	}
	c.setStatus(st)
	c.emitStatus(st)
	return st
}

func (c *Core) onNetworkChange(desc string) {
	c.debounce.Call(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.applyOnce("network_change: " + desc)
	})
}

func (c *Core) onConfigChange() {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Reload; on failure keep the cached config (§14).
	loaded, err := config.Load(c.opts.ConfigPath)
	if err != nil {
		c.log.Error("config reload failed; keeping previous", "err", err)
		return
	}
	c.cfg = loaded
	c.log.Info("config reloaded", "activeProfile", loaded.ActiveProfile)
	c.applyOnce("config_change")
}

// Config returns a pointer to the current config (read-only for callers).
func (c *Core) Config() *config.Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg
}

// ManagedRoutes returns the routes currently recorded in state.json (the set
// NetSwitcher last applied). Used by the IPC GetRouteTable handler to label
// rows as "managed" vs system/VPN.
func (c *Core) ManagedRoutes() []state.Entry {
	snap, err := c.store.Load()
	if err != nil {
		return nil
	}
	return snap.Entries
}

// SetActiveProfile switches the active profile and triggers an apply.
// Returns an error if the id does not exist.
// Deactivate clears the active profile (no profile active = manage nothing).
// The next apply removes any previously-managed routes; system/DHCP/VPN routes
// are left untouched. Empty activeProfile is a valid state (Validate allows it).
func (c *Core) Deactivate() error {
	c.mu.Lock()
	cfg := c.cfg
	c.mu.Unlock()

	cfg.ActiveProfile = ""
	if err := config.Save(c.opts.ConfigPath, cfg, c.cfgWatcher); err != nil {
		return err
	}
	c.mu.Lock()
	c.cfg = cfg
	c.mu.Unlock()
	c.ApplyOnce("deactivate")
	return nil
}

func (c *Core) SetActiveProfile(id string) error {
	c.mu.Lock()
	cfg := c.cfg
	c.mu.Unlock()

	found := false
	for _, p := range cfg.Profiles {
		if p.ID == id {
			found = true
			break
		}
	}
	if !found {
		return errors.New("unknown profile id: " + id)
	}

	// Save (suppressing the watcher echo) then apply.
	cfg.ActiveProfile = id
	if err := config.Save(c.opts.ConfigPath, cfg, c.cfgWatcher); err != nil {
		return err
	}
	c.mu.Lock()
	c.cfg = cfg
	c.mu.Unlock()
	c.ApplyOnce("set_active:" + id)
	return nil
}

// SaveConfig persists a new config (used by IPC SaveConfig). The watcher is
// suppressed around the write so this does not echo back as config_change;
// we still apply immediately since the caller wants the change now.
func (c *Core) SaveConfig(newCfg *config.Config) error {
	if err := config.Save(c.opts.ConfigPath, newCfg, c.cfgWatcher); err != nil {
		return err
	}
	c.mu.Lock()
	c.cfg = newCfg
	c.mu.Unlock()
	c.ApplyOnce("save_config")
	return nil
}

// Status returns the latest snapshot + apply result + conflicts. If stale or
// never applied, triggers a fresh snapshot (cheap) without applying.
func (c *Core) Status() StatusResponse {
	c.statusMu.RLock()
	st := c.lastStatus
	c.statusMu.RUnlock()
	if !st.SnapshotAt.IsZero() {
		return st
	}
	// No status yet (e.g. Start failed before initial apply). Build one.
	// 持 c.mu 保护 cfg / ifaceMgr；lastStatus 的读-改-写一律走 statusMu（L6），不再在
	// 持 c.mu 但未持 statusMu 的情况下裸读 lastStatus——否则与 setStatus / emitStatus
	// 的并发写竞争（go race detector 会报）。锁顺序 c.mu → statusMu 与 ApplyOnce 一致。
	c.mu.Lock()
	c.statusMu.RLock()
	zero := c.lastStatus.SnapshotAt.IsZero()
	c.statusMu.RUnlock()
	if zero {
		snap, _ := c.ifaceMgr.Snapshot()
		st = StatusResponse{
			Interfaces:    snap.Interfaces,
			ActiveProfile: c.cfg.ActiveProfileOrDefault(),
			ManagedRoutes: c.ManagedRoutes(),
			SnapshotAt:    snap.TakenAt,
		}
		if c.wgDisabledReason != "" {
			st.WireGuardError = c.wgDisabledReason
		}
		if c.wguard != nil {
			st.WireGuard = c.wguard.States()
		}
		c.setStatus(st)
	} else {
		// 另一个调用方刚刚建好了快照——直接读它，避免重复构建。
		c.statusMu.RLock()
		st = c.lastStatus
		c.statusMu.RUnlock()
	}
	c.mu.Unlock()
	return st
}

// SubscribeStatus registers cb for status events (apply completions). The
// returned function unsubscribes. Used by the IPC layer (§9 SubscribeStatus).
func (c *Core) SubscribeStatus(cb func(StatusResponse)) func() {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	if c.statusCbs == nil {
		c.statusCbs = make(map[int64]func(StatusResponse))
	}
	id := c.statusNextID
	c.statusNextID++
	c.statusCbs[id] = cb
	return func() {
		c.statusMu.Lock()
		delete(c.statusCbs, id)
		c.statusMu.Unlock()
	}
}

func (c *Core) setStatus(st StatusResponse) {
	c.statusMu.Lock()
	c.lastStatus = st
	c.statusMu.Unlock()
}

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

// onWireGuardStateChange is the wguard watcher callback: tunnel states may have
// changed (poll cycle / manual reconnect), so refresh the WireGuard field of the
// last status snapshot and re-emit, pushing fresh per-tunnel state to the UI
// without waiting for the next route apply. Takes only statusMu + the watcher's
// own stateMu — never c.mu — so it cannot deadlock with ApplyOnce.
func (c *Core) onWireGuardStateChange() {
	// 先在锁外读隧道快照（wguard.States 只取它自己的 stateMu，微秒级），再把读-改-写
	// 收拢到一次 statusMu.Lock（M11）：基于 Lock 当下的 lastStatus 只覆盖 WireGuard 字段，
	// 避免原先 RLock→释放→setStatus 的非原子序列把并发的 ApplyOnce 更新覆盖回去。
	var states []wguard.TunnelState
	if c.wguard != nil {
		states = c.wguard.States()
	}
	c.statusMu.Lock()
	st := c.lastStatus
	st.WireGuard = states
	c.lastStatus = st
	c.statusMu.Unlock()
	c.emitStatus(st)
}

// PokeWireGuard requests an immediate WireGuard poll. Used after saving a new
// WireGuard config so newly-added tunnels are polled within seconds instead of
// waiting up to PollIntervalSeconds; the poll's OnStateChange callback then
// pushes the refreshed status to the UI. Nil-safe.
func (c *Core) PokeWireGuard() {
	if c.wguard != nil {
		c.wguard.Poke()
	}
}

// ScanTunnels lists installed tunnels via the wguard discovery.
func (c *Core) ScanTunnels() ([]wguard.DiscoveredTunnel, error) {
	d := c.opts.WgDiscovery
	if d == nil {
		d = wguard.NewServiceDiscovery(c.log)
	}
	return d.Scan()
}

func (c *Core) emitStatus(st StatusResponse) {
	c.statusMu.RLock()
	cbs := make([]func(StatusResponse), 0, len(c.statusCbs))
	for _, cb := range c.statusCbs {
		cbs = append(cbs, cb)
	}
	c.statusMu.RUnlock()
	// 同步回调（M10）：原先 go func 异步扇出会打乱多次 emit 之间的顺序——ApplyOnce 与
	// onWireGuardStateChange 交叉时前端可能先收到旧快照。cb 是 IPC 层的 Wails 事件投递，
	// 本身非阻塞，同步调用即可保证投递顺序与调用顺序一致。
	for _, cb := range cbs {
		cb(st)
	}
}
