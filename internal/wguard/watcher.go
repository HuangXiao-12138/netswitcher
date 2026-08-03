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
// service when the resolved IP changes. Two locks (spec §11):
//   - restartMu serializes the restart paths (pollOnceWith + ManualReconnect),
//     held across the slow Resolve+Restart so they don't fight over a tunnel.
//   - stateMu guards only the three maps below (short read-modify-write
//     critical sections), so States() returns in microseconds even while a
//     restart is mid-flight (apply / Status must not block on the watcher).
//
// Lock order is one-way: restartMu → stateMu. States() acquires only stateMu,
// so there is no AB-BA cycle. Cooldown prevents flapping; first resolve seeds
// prevIP without restarting; Restart failure leaves prevIP untouched so the
// next poll retries.
type Watcher struct {
	cfg       func() *config.WireGuardConfig
	resolver  Resolver
	restarter Restarter
	clock     func() time.Time
	log       *slog.Logger

	restartMu  sync.Mutex // serializes restart paths (pollOnceWith + ManualReconnect)
	stateMu    sync.Mutex // guards prevIP / lastReconn / states (short sections)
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
	w.restartMu.Lock()
	defer w.restartMu.Unlock()

	st := TunnelState{Name: name, Domain: domain, ServiceState: ServiceMissing}
	// Status: slow sc.exe query — under restartMu, NOT stateMu.
	svcState, err := w.restarter.Status(name)
	if err == nil {
		st.ServiceState = svcState
	} else {
		st.ServiceState = ServiceMissing
	}
	if st.ServiceState == ServiceMissing {
		st.LastError = "隧道服务未安装"
		w.setState(name, st)
		return
	}

	// Resolve: slow DNS query — under restartMu, NOT stateMu.
	newIP, rerr := w.resolver.Resolve(domain, dnsServers)
	if rerr != nil {
		// Keep prevIP; surface error but don't restart.
		prev := w.getState(name)
		st.CurrentIP = prev.CurrentIP
		st.LastReconnectAt = prev.LastReconnectAt
		st.ReconnectCount = prev.ReconnectCount
		st.LastError = "DNS 解析失败: " + rerr.Error()
		w.setState(name, st)
		return
	}
	st.CurrentIP = newIP.String()

	// Decision + early returns: map reads/writes grouped atomically under
	// stateMu. restartMu (held above) guarantees no other writer can change
	// the maps between these short sections.
	now := w.clock()
	w.stateMu.Lock()
	prev, hadPrev := w.prevIP[name]
	if !hadPrev {
		// First observation: seed only, never restart on startup.
		w.prevIP[name] = newIP
		w.states[name] = st
		w.stateMu.Unlock()
		return
	}
	prevSt := w.states[name]
	if newIP == prev {
		st.LastReconnectAt = prevSt.LastReconnectAt
		st.ReconnectCount = prevSt.ReconnectCount
		w.states[name] = st
		w.stateMu.Unlock()
		return
	}
	if last, ok := w.lastReconn[name]; ok && now.Sub(last) < time.Duration(cooldownSec)*time.Second {
		st.LastReconnectAt = prevSt.LastReconnectAt
		st.ReconnectCount = prevSt.ReconnectCount
		st.LastError = "冷却中，跳过本次重连"
		w.states[name] = st
		w.stateMu.Unlock()
		return
	}
	w.stateMu.Unlock()

	// Restart: slow stop+start — under restartMu, NOT stateMu. States() and
	// other stateMu-only readers stay responsive while this blocks.
	if err := w.restarter.Restart(name); err != nil {
		// Failure: leave prevIP so the next poll (after cooldown) retries.
		w.stateMu.Lock()
		cur := w.states[name]
		st.LastReconnectAt = cur.LastReconnectAt
		st.ReconnectCount = cur.ReconnectCount
		st.LastError = "重启失败: " + err.Error()
		w.states[name] = st
		w.stateMu.Unlock()
		return
	}
	w.stateMu.Lock()
	cur := w.states[name]
	w.prevIP[name] = newIP
	w.lastReconn[name] = now
	st.LastReconnectAt = now
	st.ReconnectCount = cur.ReconnectCount + 1
	st.LastError = ""
	w.states[name] = st
	w.stateMu.Unlock()
}

// ManualReconnect restarts a tunnel immediately, bypassing cooldown. Used by
// the UI "立即重连" button.
func (w *Watcher) ManualReconnect(name string) error {
	w.restartMu.Lock()
	defer w.restartMu.Unlock()
	if err := w.restarter.Restart(name); err != nil {
		w.stateMu.Lock()
		st := w.states[name]
		st.LastError = "手动重启失败: " + err.Error()
		w.states[name] = st
		w.stateMu.Unlock()
		return err
	}
	now := w.clock()
	w.stateMu.Lock()
	w.lastReconn[name] = now
	// Drop the baseline so the next automatic poll re-seeds prevIP instead of
	// restarting again — the endpoint IP often drifts before the user clicks
	// 立即重连, and a stale prevIP would make the next tick see old != fresh
	// and needlessly restart a second time. CurrentIP keeps its last value
	// until the next poll re-seeds it.
	delete(w.prevIP, name)
	st := w.states[name]
	st.LastReconnectAt = now
	st.ReconnectCount = st.ReconnectCount + 1
	st.LastError = ""
	w.states[name] = st
	w.stateMu.Unlock()
	return nil
}

// States returns a snapshot of all tunnel states (for status events / UI).
// Takes only stateMu, so it returns in microseconds even while a restart is
// mid-flight under restartMu (spec §11: watcher must not block apply).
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

// getState returns a copy of one tunnel's state atomically under stateMu.
func (w *Watcher) getState(name string) TunnelState {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	return w.states[name]
}
