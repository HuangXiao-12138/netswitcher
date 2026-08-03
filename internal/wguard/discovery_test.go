package wguard

// NOTE: fakeRunner is defined in restarter_test.go (Task 5) and reused here —
// both files compile into the same package wguard test binary, so do NOT
// redeclare it.

import (
	"log/slog"
	"os"
	"path/filepath"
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
	d := &ServiceDiscovery{run: fr.run, confRoot: "/nope", log: slog.Default()}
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

func TestScan_ReadsPlaintextConf(t *testing.T) {
	dir := t.TempDir()
	// Place a plaintext conf for wg0 under confRoot/Configurations/wg0.conf
	confDir := filepath.Join(dir, "Configurations")
	_ = os.MkdirAll(confDir, 0o755)
	conf := "[Interface]\nPrivateKey = xxx\n[Peer]\nEndpoint = home.example.com:51820\nAllowedIPs = 0.0.0.0/0\n"
	_ = os.WriteFile(filepath.Join(confDir, "wg0.conf"), []byte(conf), 0o644)

	fr := &fakeRunner{outs: map[string]string{
		"query type= service state= all": "SERVICE_NAME: WireGuardTunnel$wg0\n        STATE : 4  RUNNING\n",
	}}
	d := &ServiceDiscovery{run: fr.run, confRoot: dir, log: slog.Default()}
	got, _ := d.Scan()
	if len(got) != 1 || got[0].EndpointDomain != "home.example.com" {
		t.Fatalf("expected domain from conf, got %+v", got)
	}
	if !got[0].ConfReadable {
		t.Error("ConfReadable should be true for plaintext conf")
	}
}

func TestScan_EncryptedConfUnreadable(t *testing.T) {
	dir := t.TempDir()
	confDir := filepath.Join(dir, "Configurations")
	_ = os.MkdirAll(confDir, 0o755)
	// DPAPI-encrypted confs are binary garbage; text parse yields no Endpoint.
	_ = os.WriteFile(filepath.Join(confDir, "wg0.conf"), []byte{0x00, 0x01, 0x02, 0xFF}, 0o644)
	fr := &fakeRunner{outs: map[string]string{
		"query type= service state= all": "SERVICE_NAME: WireGuardTunnel$wg0\n        STATE : 4  RUNNING\n",
	}}
	d := &ServiceDiscovery{run: fr.run, confRoot: dir, log: slog.Default()}
	got, _ := d.Scan()
	if len(got) != 1 {
		t.Fatal("expected 1 tunnel")
	}
	if got[0].ConfReadable || got[0].EndpointDomain != "" {
		t.Errorf("encrypted conf should be unreadable: %+v", got[0])
	}
}
