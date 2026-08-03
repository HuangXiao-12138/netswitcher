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
	mu    sync.Mutex
	ip    string
	err   error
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
	mu       sync.Mutex
	state    ServiceState
	restarts int
	fail     error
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

// panicResolver satisfies Resolver and panics on Resolve — exercises safeTick's
// recovery (spec §7).
type panicResolver struct{}

func (p *panicResolver) Resolve(string, []string) (netip.Addr, error) { panic("boom") }

func TestSafeTick_RecoversFromPanic(t *testing.T) {
	w := New(Options{
		Cfg: func() *config.WireGuardConfig {
			return &config.WireGuardConfig{
				Enabled: true, DnsServers: []string{"8.8.8.8"},
				Tunnels: []config.WGTunnel{{Name: "wg0", EndpointDomain: "x.example.com"}},
			}
		},
		Resolver:  &panicResolver{},
		Restarter: &mockRestarter{state: ServiceRunning},
		Clock:     (&fakeClock{}).now,
		Log:       slog.Default(),
	})
	// If safeTick fails to recover, the panic propagates and fails the test.
	w.safeTick()
}

func TestManualReconnect_ClearsPrevIP_NoRedundantRestart(t *testing.T) {
	w, rr, rs, clk := newTestWatcher(t)
	w.pollOnce("wg0") // seed prevIP=1.1.1.1
	rr.set("2.2.2.2", nil)
	w.ManualReconnect("wg0") // restart #1 + clears prevIP + sets lastReconn
	if rs.count() != 1 {
		t.Fatalf("expected 1 restart from manual reconnect, got %d", rs.count())
	}
	// Advance past cooldown so the next poll isn't cooldown-gated.
	clk.add(61 * time.Second)
	// prevIP was cleared → next automatic poll seeds 2.2.2.2 only, no restart.
	w.pollOnce("wg0")
	if rs.count() != 1 {
		t.Fatalf("prevIP should be re-seeded after manual reconnect, got %d", rs.count())
	}
	// prevIP now 2.2.2.2; a further change still restarts.
	clk.add(61 * time.Second)
	rr.set("3.3.3.3", nil)
	w.pollOnce("wg0")
	if rs.count() != 2 {
		t.Fatalf("after re-seed, a real IP change should restart, got %d", rs.count())
	}
}

func TestAutoRetry_AfterRestartFailure(t *testing.T) {
	w, rr, rs, _ := newTestWatcher(t)
	w.pollOnce("wg0") // seed prevIP=1.1.1.1
	rr.set("2.2.2.2", nil)
	rs.fail = errors.New("boom")
	w.pollOnce("wg0") // restart attempted, fails; prevIP stays 1.1.1.1
	if rs.count() != 1 {
		t.Fatalf("expected 1 failed restart attempt, got %d", rs.count())
	}
	// Next automatic poll: IP still differs, prevIP unchanged → retries (no
	// cooldown gates a failed restart — lastReconn is only set on success).
	rs.fail = nil
	w.pollOnce("wg0")
	if rs.count() != 2 {
		t.Fatalf("expected automatic retry to succeed, got %d", rs.count())
	}
	if got := w.States()[0].CurrentIP; got != "2.2.2.2" {
		t.Errorf("prevIP should advance to 2.2.2.2, got %s", got)
	}
	if got := w.States()[0].LastError; got != "" {
		t.Errorf("success should clear LastError, got %q", got)
	}
}

// blockingRestarter's Restart signals entry then blocks on release until the
// test lets it go — used to prove States() stays responsive while a slow
// restart holds restartMu (spec §11 regression guard).
type blockingRestarter struct {
	state    ServiceState
	started  chan struct{} // closed when Restart is entered
	release  chan struct{} // closed by the test to let Restart return
	restarts int
}

func (b *blockingRestarter) Status(string) (ServiceState, error) {
	return b.state, nil
}
func (b *blockingRestarter) Restart(string) error {
	close(b.started)
	<-b.release
	b.restarts++
	return nil
}

// TestStates_NotBlockedByRestart proves the §11 invariant: States() takes only
// stateMu, so it returns promptly even while pollOnceWith is mid-Restart
// (holding restartMu). Synchronization is via channels — no sleep-based timing.
func TestStates_NotBlockedByRestart(t *testing.T) {
	rs := &blockingRestarter{
		state:   ServiceRunning,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	rr := &mockResolver{ip: "1.1.1.1"}
	clk := &fakeClock{}
	cfg := &config.WireGuardConfig{
		Enabled: true, PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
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

	// Seed prevIP=1.1.1.1 so the next poll observes a change → triggers Restart.
	w.pollOnce("wg0")
	rr.set("2.2.2.2", nil)

	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		w.pollOnce("wg0") // reaches Restart and blocks there (restartMu held)
	}()

	// Wait until pollOnceWith is inside Restart — at this point restartMu is
	// held by the poll goroutine.
	select {
	case <-rs.started:
		// Restart is now blocking with restartMu held.
	case <-time.After(2 * time.Second):
		close(rs.release)
		<-pollDone
		t.Fatal("pollOnceWith never entered Restart")
	}

	// States() must return while restartMu is still held. If States() tried to
	// acquire restartMu (the pre-fix bug), this select would hit the deadline.
	statesDone := make(chan []TunnelState, 1)
	go func() { statesDone <- w.States() }()

	select {
	case got := <-statesDone:
		if got == nil {
			t.Error("States() returned nil snapshot")
		}
	case <-time.After(2 * time.Second):
		close(rs.release)
		<-pollDone
		t.Fatal("States() was blocked while Restart held restartMu (stateMu deadlock?)")
	}

	// Release Restart and wait for the poll goroutine to finish (no leak).
	close(rs.release)
	<-pollDone
	if rs.restarts != 1 {
		t.Errorf("expected 1 restart after release, got %d", rs.restarts)
	}
}
