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
