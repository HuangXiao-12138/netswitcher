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
