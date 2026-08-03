package wguard

// NOTE: fakeRunner and scOut are defined in wgexe_test.go (migrated from
// restarter_test.go in Task 7) and reused here — both files compile into the
// same package wguard test binary, so do NOT redeclare them.

import (
	"log/slog"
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
	d := &ServiceDiscovery{run: fr.run, log: slog.Default()}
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
