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

// mockResolver resolves to a configurable IP. Retained from old watcher_test.go.
type mockResolver struct {
	mu    sync.Mutex
	ip    string
	err   error
	calls int
}

func (m *mockResolver) Resolve(domain string, dns []string) (netip.Addr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.err != nil {
		return netip.Addr{}, m.err
	}
	return netip.ParseAddr(m.ip)
}

func (m *mockResolver) set(ip string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ip = ip
	m.err = err
}

// mockController implements TunnelController for tests.
type mockController struct {
	mu       sync.Mutex
	state    ServiceState
	endpoint Endpoint
	epErr    error
	sets     int
	setFail  error
}

func (m *mockController) Status(string) (ServiceState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state, nil
}

func (m *mockController) Endpoints(string) (Endpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.endpoint, m.epErr
}

func (m *mockController) SetEndpoint(name, pub string, ip netip.Addr, port int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets++
	return m.setFail
}

func (m *mockController) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sets
}

// mockDiscovery implements Discovery for tests.
type mockDiscovery struct {
	outs []DiscoveredTunnel
	err  error
}

func (d *mockDiscovery) Scan() ([]DiscoveredTunnel, error) { return d.outs, d.err }

// blockingController blocks in SetEndpoint — used for lock-invariant tests.
type blockingController struct {
	state    ServiceState
	endpoint Endpoint
	started  chan struct{} // closed when SetEndpoint is entered
	release  chan struct{} // closed by test to let SetEndpoint return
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

// panicResolver satisfies Resolver and panics on Resolve — exercises safeTick recovery.
type panicResolver struct{}

func (p *panicResolver) Resolve(string, []string) (netip.Addr, error) { panic("boom") }

// --- helpers ---

// fakeClock provides a controllable clock. Retained from old watcher_test.go.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.t }
func (f *fakeClock) add(d time.Duration) { f.mu.Lock(); defer f.mu.Unlock(); f.t = f.t.Add(d) }

// newTestWatcher returns a watcher pre-configured with wg0 tunnel + home.example.com.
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

// --- pollOnceWith branch tests ---

func TestPoll_RunningIPChange_SetEndpoint(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 1 {
		t.Fatalf("expected 1 SetEndpoint, got %d", ctrl.count())
	}
	if got := w.States()[0].CurrentIP; got != "2.2.2.2" {
		t.Errorf("currentIP=%s", got)
	}
	if got := w.States()[0].ReconnectCount; got != 1 {
		t.Errorf("count=%d", got)
	}
}

func TestPoll_RunningNoChange_NoSet(t *testing.T) {
	w, rr, ctrl, _ := newTestWatcher(t)
	rr.set("1.1.1.1", nil) // same as ep.IP
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 {
		t.Fatalf("expected 0 SetEndpoint, got %d", ctrl.count())
	}
}

func TestPoll_Stopped_Skipped(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": false}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 {
		t.Fatal("stopped must not SetEndpoint")
	}
	if got := w.States()[0].LastError; got == "" {
		t.Error("expected stopped LastError")
	}
}

func TestPoll_Missing_Skipped(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 {
		t.Fatal("missing must not SetEndpoint")
	}
}

func TestPoll_NoDomain_Skipped(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.pollOnceWith("wg0", "", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 {
		t.Fatal("no-domain must not SetEndpoint")
	}
}

func TestPoll_Cooldown_SkipsSet(t *testing.T) {
	w, _, ctrl, clk := newTestWatcher(t)
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60) // set #1
	if ctrl.count() != 1 {
		t.Fatal("first set")
	}
	clk.add(10 * time.Second) // < 60s cooldown
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 1 {
		t.Fatal("cooldown should block")
	}
	if got := w.States()[0].LastError; got == "" {
		t.Error("expected cooldown LastError")
	}
}

func TestPoll_DNSFail_SkipsSet(t *testing.T) {
	w, rr, ctrl, _ := newTestWatcher(t)
	rr.set("", errors.New("dns down"))
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 {
		t.Fatal("dns fail must not SetEndpoint")
	}
}

func TestPoll_EndpointsFail_SkipsSet(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	ctrl.epErr = errors.New("wg show failed")
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 0 {
		t.Fatal("endpoints fail must not SetEndpoint")
	}
}

func TestPoll_SetFail_NoCountInc(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	ctrl.setFail = errors.New("wg set failed")
	w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	if ctrl.count() != 1 {
		t.Fatal("attempted")
	}
	if got := w.States()[0].ReconnectCount; got != 0 {
		t.Errorf("count should stay 0, got %d", got)
	}
	if got := w.States()[0].LastError; got == "" {
		t.Error("expected failure LastError")
	}
}
// --- lock invariant test ---

// TestStates_NotBlockedBySetEndpoint proves the I-1 invariant: States() takes only
// stateMu, so it returns promptly even while pollOnceWith is mid-SetEndpoint
// (holding restartMu). No AB-BA deadlock possible.
func TestStates_NotBlockedBySetEndpoint(t *testing.T) {
	ctrl := &blockingController{
		state:    ServiceRunning,
		endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820},
		started:  make(chan struct{}),
		release:  make(chan struct{}),
	}
	rr := &mockResolver{ip: "2.2.2.2"} // differs from ep.IP -> triggers SetEndpoint
	clk := &fakeClock{}
	cfg := &config.WireGuardConfig{
		Enabled: true, PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
		DnsServers: []string{"8.8.8.8"},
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

	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		w.pollOnceWith("wg0", "home.example.com", map[string]bool{"wg0": true}, []string{"8.8.8.8"}, 60)
	}()

	// Wait until pollOnceWith enters SetEndpoint (restartMu held).
	select {
	case <-ctrl.started:
	case <-time.After(2 * time.Second):
		close(ctrl.release)
		<-pollDone
		t.Fatal("never entered SetEndpoint")
	}

	// States() must return while restartMu is held — only takes stateMu.
	statesDone := make(chan []TunnelState, 1)
	go func() { statesDone <- w.States() }()
	select {
	case got := <-statesDone:
		if got == nil {
			t.Error("nil snapshot")
		}
	case <-time.After(2 * time.Second):
		close(ctrl.release)
		<-pollDone
		t.Fatal("States() blocked while SetEndpoint held restartMu")
	}

	close(ctrl.release)
	<-pollDone
	if ctrl.sets != 1 {
		t.Errorf("expected 1 set, got %d", ctrl.sets)
	}
}

// --- safeTick panic recovery test ---

func TestSafeTick_RecoversFromPanic(t *testing.T) {
	w := New(Options{
		Cfg: func() *config.WireGuardConfig {
			return &config.WireGuardConfig{
				Enabled: true, DnsServers: []string{"8.8.8.8"},
				Tunnels: []config.WGTunnel{{Name: "wg0", EndpointDomain: "x.example.com"}},
			}
		},
		Resolver:  &panicResolver{},
		Ctrl:      &mockController{state: ServiceRunning, endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820}},
		Discovery: &mockDiscovery{outs: []DiscoveredTunnel{{Name: "wg0", ServiceRunning: true}}},
		Clock:     (&fakeClock{}).now,
		Log:       slog.Default(),
	})
	w.safeTick() // panic must not propagate
}

// --- ManualReconnect tests (Task 6) ---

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

// --- Poke / notify tests (save → immediate poll + status push) ---

// TestPoke_TriggersImmediatePoll verifies Poke() delivers an immediate poll
// cycle without waiting for the ticker interval: a newly-configured tunnel is
// polled within seconds. The resolver IP differs from the endpoint baseline so
// the poll performs a SetEndpoint we can observe.
func TestPoke_TriggersImmediatePoll(t *testing.T) {
	w, _, ctrl, _ := newTestWatcher(t)
	w.Start()
	defer w.Stop()
	w.Poke()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ctrl.count() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if ctrl.count() < 1 {
		t.Fatalf("Poke did not trigger a poll within timeout; sets=%d", ctrl.count())
	}
}

// TestNotify_AfterSafeTick verifies the host callback fires once after a normal
// poll cycle (so core can re-emit status with fresh tunnel states).
func TestNotify_AfterSafeTick(t *testing.T) {
	w, _, _, _ := newTestWatcher(t)
	calls := 0
	w.onStateChange = func() { calls++ }
	w.safeTick()
	if calls != 1 {
		t.Errorf("expected onStateChange called once after safeTick, got %d", calls)
	}
}

// TestNotify_AfterManualReconnect verifies the callback fires after a manual
// reconnect so the UI reflects the new IP / count without a route apply.
func TestNotify_AfterManualReconnect(t *testing.T) {
	w, rr, _, _ := newTestWatcher(t)
	calls := 0
	w.onStateChange = func() { calls++ }
	rr.set("3.3.3.3", nil)
	if err := w.ManualReconnect("wg0"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("expected onStateChange called once after manual reconnect, got %d", calls)
	}
}

// --- disabled marking tests (fix: 关闭开关后清理残留 running) ---

// stateFor finds one tunnel's state in a States() snapshot.
func stateFor(w *Watcher, name string) TunnelState {
	for _, s := range w.States() {
		if s.Name == name {
			return s
		}
	}
	return TunnelState{}
}

// TestTick_GlobalDisabled_MarksDisabled: 全局 enabled=false → 所有隧道标记 disabled，
// 清掉残留 running（修复"关掉启用开关后仍显示 running"）。
func TestTick_GlobalDisabled_MarksDisabled(t *testing.T) {
	cfg := &config.WireGuardConfig{
		Enabled: true, PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
		DnsServers: []string{"8.8.8.8"},
		Tunnels:    []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com"}},
	}
	notified := 0
	w := New(Options{
		Cfg:       func() *config.WireGuardConfig { return cfg },
		Resolver:  &mockResolver{ip: "1.1.1.1"},
		Ctrl:      &mockController{state: ServiceRunning, endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820}},
		Discovery: &mockDiscovery{outs: []DiscoveredTunnel{{Name: "wg0", ServiceRunning: true}}},
		Clock:     (&fakeClock{}).now,
		Log:       slog.Default(),
		OnStateChange: func() { notified++ },
	})
	w.tick()
	if st := stateFor(w, "wg0"); st.ServiceState != ServiceRunning {
		t.Fatalf("pre: expected running, got %s", st.ServiceState)
	}
	cfg.Enabled = false
	notified = 0
	w.tick()
	if st := stateFor(w, "wg0"); st.ServiceState != ServiceDisabled {
		t.Errorf("post: expected disabled, got %s", st.ServiceState)
	}
	if notified != 1 {
		t.Errorf("expected notify on disable, got %d", notified)
	}
}

// TestTick_TunnelDisabled_MarkedDisabled: 单条 enabled=false → 该隧道 disabled，
// 其他启用隧道正常 poll 不受影响。
func TestTick_TunnelDisabled_MarkedDisabled(t *testing.T) {
	off := false
	cfg := &config.WireGuardConfig{
		Enabled:                  true,
		ReconnectCooldownSeconds: 60,
		DnsServers:               []string{"8.8.8.8"},
		Tunnels: []config.WGTunnel{
			{Name: "wg0", EndpointDomain: "home.example.com"},
			{Name: "wg1", EndpointDomain: "wg1.example.com", Enabled: &off},
		},
	}
	w := New(Options{
		Cfg:       func() *config.WireGuardConfig { return cfg },
		Resolver:  &mockResolver{ip: "1.1.1.1"},
		Ctrl:      &mockController{state: ServiceRunning, endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820}},
		Discovery: &mockDiscovery{outs: []DiscoveredTunnel{{Name: "wg0", ServiceRunning: true}, {Name: "wg1", ServiceRunning: true}}},
		Clock:     (&fakeClock{}).now,
		Log:       slog.Default(),
	})
	w.tick()
	if st := stateFor(w, "wg1"); st.ServiceState != ServiceDisabled {
		t.Errorf("wg1: expected disabled, got %s", st.ServiceState)
	}
	if st := stateFor(w, "wg0"); st.ServiceState != ServiceRunning {
		t.Errorf("wg0: expected running (unaffected), got %s", st.ServiceState)
	}
}

// TestTick_Reconcile_RemovesDeletedTunnel 验证 H4：删掉配置里某条隧道后，下一轮
// tick 会把它的残留状态从 states 清掉——前端不再显示"幽灵隧道 + 旧 IP"，同名重添
// 也不会读到陈旧计数。两隧道先各 tick 一次建立状态，再删 wg1，tick 后 wg1 应消失。
func TestTick_Reconcile_RemovesDeletedTunnel(t *testing.T) {
	cfg := &config.WireGuardConfig{
		Enabled: true, PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
		DnsServers: []string{"8.8.8.8"},
		Tunnels: []config.WGTunnel{
			{Name: "wg0", EndpointDomain: "home.example.com"},
			{Name: "wg1", EndpointDomain: "wg1.example.com"},
		},
	}
	w := New(Options{
		Cfg:       func() *config.WireGuardConfig { return cfg },
		Resolver:  &mockResolver{ip: "1.1.1.1"},
		Ctrl:      &mockController{state: ServiceRunning, endpoint: Endpoint{PublicKey: "PUB=", IP: netip.MustParseAddr("1.1.1.1"), Port: 51820}},
		Discovery: &mockDiscovery{outs: []DiscoveredTunnel{{Name: "wg0", ServiceRunning: true}, {Name: "wg1", ServiceRunning: true}}},
		Clock:     (&fakeClock{}).now,
		Log:       slog.Default(),
	})
	w.tick()
	if stateFor(w, "wg0").Name != "wg0" || stateFor(w, "wg1").Name != "wg1" {
		t.Fatalf("pre: both tunnels should have state, got wg0=%q wg1=%q", stateFor(w, "wg0").Name, stateFor(w, "wg1").Name)
	}
	// 删除 wg1，只留 wg0。
	cfg.Tunnels = []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com"}}
	w.tick()
	if stateFor(w, "wg0").Name != "wg0" {
		t.Errorf("wg0 should remain after reconcile")
	}
	if st := stateFor(w, "wg1"); st.Name == "wg1" {
		t.Errorf("wg1 state should be reconciled away, still present: %+v", st)
	}
}
