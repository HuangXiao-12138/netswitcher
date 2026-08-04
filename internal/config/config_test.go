package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/netswitcher/netswitcher/internal/config"
)

// validOffice returns a config matching the spec §6.2 example.
func validOffice() *config.Config {
	t := true
	return &config.Config{
		Version:       1,
		ActiveProfile: "office",
		Profiles: []config.Profile{{
			ID:                    "office",
			Name:                  "办公区",
			DefaultRouteInterface: "WLAN",
			AutoManageMetrics:     &t,
			Rules: []config.Rule{
				{ID: "r1", Destination: "168.168.0.0/16", ViaInterface: "以太网", ViaGateway: "auto", Metric: 1, Enabled: &t},
				{ID: "r2", Destination: "172.16.0.0/16", ViaInterface: "以太网", ViaGateway: "auto", Metric: 1, Enabled: &t},
			},
		}},
		LogLevel: "info",
	}
}

func TestValidate_OK(t *testing.T) {
	if errs := config.Validate(validOffice()); len(errs) != 0 {
		t.Fatalf("expected no errors, got %+v", errs)
	}
}

func TestValidate_BadCIDR(t *testing.T) {
	c := validOffice()
	c.Profiles[0].Rules[0].Destination = "168.168.0.0/40" // invalid mask
	errs := config.Validate(c)
	if !hasCode(errs, config.CodeInvalidCIDR) {
		t.Fatalf("expected INVALID_CIDR, got %+v", errs)
	}
}

func TestValidate_DuplicateRule(t *testing.T) {
	c := validOffice()
	r := c.Profiles[0].Rules[0]
	r.ID = "r3"
	c.Profiles[0].Rules = append(c.Profiles[0].Rules, r) // same dest+iface
	errs := config.Validate(c)
	if !hasCode(errs, config.CodeDuplicateRule) {
		t.Fatalf("expected DUPLICATE_RULE, got %+v", errs)
	}
}

func TestValidate_UnknownActiveProfile(t *testing.T) {
	c := validOffice()
	c.ActiveProfile = "nope"
	errs := config.Validate(c)
	if !hasCode(errs, config.CodeUnknownProfile) {
		t.Fatalf("expected UNKNOWN_PROFILE, got %+v", errs)
	}
}

func TestValidate_InvalidGateway(t *testing.T) {
	c := validOffice()
	c.Profiles[0].Rules[0].ViaGateway = "not-an-ip"
	errs := config.Validate(c)
	if !hasCode(errs, config.CodeInvalidGateway) {
		t.Fatalf("expected INVALID_GATEWAY, got %+v", errs)
	}
}

func TestValidate_AutoGatewayAccepted(t *testing.T) {
	c := validOffice()
	c.Profiles[0].Rules[0].ViaGateway = "auto"
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("auto gateway should pass, got %+v", errs)
	}
}

func TestValidate_ExplicitGatewayAccepted(t *testing.T) {
	c := validOffice()
	c.Profiles[0].Rules[0].ViaGateway = "172.16.0.1"
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("explicit IPv4 gateway should pass, got %+v", errs)
	}
}

func TestValidate_DuplicateProfileID(t *testing.T) {
	c := validOffice()
	c.Profiles = append(c.Profiles, config.Profile{ID: "office", Name: "dup"})
	errs := config.Validate(c)
	if !hasCode(errs, config.CodeDuplicateRule) {
		t.Fatalf("expected duplicate id error, got %+v", errs)
	}
}

func TestValidate_MissingFields(t *testing.T) {
	c := &config.Config{
		ActiveProfile: "",
		Profiles:      []config.Profile{{ID: "", Name: ""}},
	}
	errs := config.Validate(c)
	if !hasCode(errs, config.CodeMissingField) {
		t.Fatalf("expected MISSING_FIELD, got %+v", errs)
	}
}

func TestDefaults_Applied(t *testing.T) {
	// Enabled omitted, Metric omitted, ViaGateway omitted.
	c := &config.Config{
		Version:       1,
		ActiveProfile: "p",
		Profiles: []config.Profile{{
			ID:   "p",
			Name: "P",
			Rules: []config.Rule{
				{ID: "r1", Destination: "10.0.0.0/24", ViaInterface: "X"},
			},
		}},
	}
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("unexpected errors: %+v", errs)
	}
	r := c.Profiles[0].Rules[0]
	if !r.IsEnabled() {
		t.Error("default Enabled should be true")
	}
	if r.EffectiveMetric() != config.DefaultMetric {
		t.Errorf("default metric = %d, want %d", r.EffectiveMetric(), config.DefaultMetric)
	}
	if r.ViaGateway != "auto" {
		t.Errorf("default gateway = %q, want \"auto\"", r.ViaGateway)
	}
	if !c.Profiles[0].AutoManage() {
		t.Error("default AutoManageMetrics should be true")
	}
}

func TestLoad_MissingFile_OKEmpty(t *testing.T) {
	c, err := config.Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if c.ActiveProfile != "" {
		t.Errorf("expected empty active profile, got %q", c.ActiveProfile)
	}
}

func TestSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	c := validOffice()
	if err := config.SaveSimple(path, c); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.ActiveProfile != "office" {
		t.Errorf("active = %q", loaded.ActiveProfile)
	}
	if len(loaded.Profiles[0].Rules) != 2 {
		t.Errorf("rules = %d", len(loaded.Profiles[0].Rules))
	}
}

func TestSave_RejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	c := validOffice()
	c.Profiles[0].Rules[0].Destination = "NOT-CIDR"
	if err := config.SaveSimple(path, c); err == nil {
		t.Fatal("save should reject invalid config")
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Fatal("invalid config should not have been written to disk")
	}
}

func TestSave_Atomic_NoTmpLeftBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := config.SaveSimple(path, validOffice()); err != nil {
		t.Fatalf("save: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("tmp file left behind: %s", e.Name())
		}
	}
}

func TestSaveJSON_DoesNotPanicOnEdgeCases(t *testing.T) {
	c := &config.Config{Version: 1, ActiveProfile: "p", Profiles: []config.Profile{{ID: "p", Name: "P"}}}
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("empty rules profile should be valid: %+v", errs)
	}
	bs, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(bs), `"id":"p"`) {
		t.Errorf("unexpected json: %s", string(bs))
	}
}

func TestWireGuardDefaults(t *testing.T) {
	c := &config.Config{
		Version: 1, ActiveProfile: "p",
		Profiles: []config.Profile{{ID: "p", Name: "P"}},
		WireGuard: &config.WireGuardConfig{
			Enabled: true,
			Tunnels: []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com"}},
		},
	}
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("expected valid, got %+v", errs)
	}
	wg := c.WireGuard
	if wg.PollIntervalSeconds != 30 {
		t.Errorf("default pollInterval = %d, want 30", wg.PollIntervalSeconds)
	}
	if wg.ReconnectCooldownSeconds != 60 {
		t.Errorf("default cooldown = %d, want 60", wg.ReconnectCooldownSeconds)
	}
	if len(wg.DnsServers) != 2 || wg.DnsServers[0] != "223.5.5.5" {
		t.Errorf("default dnsServers = %+v", wg.DnsServers)
	}
	if !wg.Tunnels[0].IsEnabled() {
		t.Error("default tunnel Enabled should be true")
	}
}

func TestWireGuardNilIsOK(t *testing.T) {
	c := validOffice() // c.WireGuard == nil
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("nil wireguard should be valid: %+v", errs)
	}
}

// helpers

func hasCode(errs config.ValidationErrors, code string) bool {
	for _, e := range errs {
		if e.Code == code {
			return true
		}
	}
	return false
}

func wgValid() *config.WireGuardConfig {
	t := true
	return &config.WireGuardConfig{
		Enabled: true, PollIntervalSeconds: 30, ReconnectCooldownSeconds: 60,
		DnsServers: []string{"223.5.5.5"},
		Tunnels:    []config.WGTunnel{{Name: "wg0", EndpointDomain: "home.example.com", Enabled: &t}},
	}
}

func TestValidate_WireGuardDisabledSkipsChecks(t *testing.T) {
	c := validOffice()
	c.WireGuard = &config.WireGuardConfig{Enabled: false, PollIntervalSeconds: 1, DnsServers: nil}
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("disabled wg should skip checks: %+v", errs)
	}
}

func TestValidate_WireGuardPollIntervalRange(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.PollIntervalSeconds = 5 // < 10
	if !hasCode(config.Validate(c), config.CodeInvalidConfig) {
		t.Fatal("expected INVALID_CONFIG for pollInterval<10")
	}
}

func TestValidate_WireGuardBadDnsServer(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.DnsServers = []string{"not-an-ip"}
	if !hasCode(config.Validate(c), config.CodeInvalidConfig) {
		t.Fatal("expected INVALID_CONFIG for bad dns server")
	}
}

func TestValidate_WireGuardBadDomain(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.Tunnels[0].EndpointDomain = "no-dot" // must contain a '.'
	if !hasCode(config.Validate(c), config.CodeInvalidConfig) {
		t.Fatal("expected INVALID_CONFIG for domain without dot")
	}
}

func TestValidate_WireGuardDuplicateTunnelName(t *testing.T) {
	c := validOffice()
	c.WireGuard = wgValid()
	c.WireGuard.Tunnels = append(c.WireGuard.Tunnels, config.WGTunnel{Name: "wg0", EndpointDomain: "other.example.com"})
	if !hasCode(config.Validate(c), config.CodeDuplicateRule) {
		t.Fatal("expected DUPLICATE_RULE for repeated tunnel name")
	}
}

// TestClone_DeepCopyIsIndependent 验证 M12：Clone 后改副本任何一层（slice 元素、
// *bool、嵌套 slice）都不影响原件——这是 SaveWireGuardConfig 能安全在副本上跑
// applyDefaults/Validate 而不与并发 ApplyOnce 竞争的前提。
func TestClone_DeepCopyIsIndependent(t *testing.T) {
	t1 := true
	orig := &config.Config{
		Version: 1, ActiveProfile: "office",
		Profiles: []config.Profile{{
			ID:                "office",
			Name:              "办公",
			AutoManageMetrics: &t1,
			Rules:     []config.Rule{{ID: "r1", Destination: "10.0.0.0/8", Metric: 5, Enabled: &t1}},
			NrptRules: []config.NrptRule{{ID: "n1", Domain: "x.com", NameServers: []string{"1.1.1.1"}, Enabled: &t1}},
		}},
		WireGuard: &config.WireGuardConfig{
			Enabled: true, DnsServers: []string{"8.8.8.8"},
			Tunnels: []config.WGTunnel{{Name: "wg0", EndpointDomain: "h.example.com", Enabled: &t1}},
		},
	}
	cp := orig.Clone()

	// 改副本各层，原应纹丝不动。
	cp.Profiles[0].ID = "X"
	cp.Profiles[0].Rules[0].Metric = 999
	cp.Profiles[0].NrptRules[0].NameServers[0] = "9.9.9.9"
	*cp.Profiles[0].AutoManageMetrics = false
	*cp.Profiles[0].Rules[0].Enabled = false
	*cp.Profiles[0].NrptRules[0].Enabled = false
	cp.WireGuard.DnsServers[0] = "X"
	cp.WireGuard.Tunnels[0].Name = "X"
	*cp.WireGuard.Tunnels[0].Enabled = false

	if orig.Profiles[0].ID != "office" {
		t.Errorf("orig profile id mutated to %q", orig.Profiles[0].ID)
	}
	if orig.Profiles[0].Rules[0].Metric != 5 {
		t.Errorf("orig rule metric mutated to %d", orig.Profiles[0].Rules[0].Metric)
	}
	if orig.Profiles[0].NrptRules[0].NameServers[0] != "1.1.1.1" {
		t.Errorf("orig nrpt nameservers mutated: %+v", orig.Profiles[0].NrptRules[0].NameServers)
	}
	if !*orig.Profiles[0].AutoManageMetrics {
		t.Error("orig AutoManageMetrics mutated to false")
	}
	if !*orig.Profiles[0].Rules[0].Enabled || !*orig.Profiles[0].NrptRules[0].Enabled {
		t.Error("orig rule/nrpt Enabled mutated to false")
	}
	if orig.WireGuard.DnsServers[0] != "8.8.8.8" {
		t.Errorf("orig wg dns mutated: %+v", orig.WireGuard.DnsServers)
	}
	if orig.WireGuard.Tunnels[0].Name != "wg0" || !*orig.WireGuard.Tunnels[0].Enabled {
		t.Errorf("orig wg tunnel mutated: %+v", orig.WireGuard.Tunnels[0])
	}
}

// TestApplyDefaults_NormalizesWireGuard 验证 L8：applyDefaults 对 DNS 做 trim+丢空+去重，
// 对隧道名/域名做 trim——落盘 config.json 干净、reload 后 dirty 比对不失真。
func TestApplyDefaults_NormalizesWireGuard(t *testing.T) {
	c := &config.Config{
		Version: 1, ActiveProfile: "p",
		Profiles: []config.Profile{{ID: "p", Name: "P"}},
		WireGuard: &config.WireGuardConfig{
			Enabled: true,
			DnsServers: []string{"  8.8.8.8 ", "8.8.8.8", " 1.1.1.1", "", "  "},
			Tunnels: []config.WGTunnel{
				{Name: "  wg0  ", EndpointDomain: "  home.example.com  "},
			},
		},
	}
	if errs := config.Validate(c); len(errs) != 0 {
		t.Fatalf("expected valid after normalize, got %+v", errs)
	}
	wg := c.WireGuard
	// trim + 丢空 + 去重 + 保序 → ["8.8.8.8", "1.1.1.1"]
	if len(wg.DnsServers) != 2 || wg.DnsServers[0] != "8.8.8.8" || wg.DnsServers[1] != "1.1.1.1" {
		t.Errorf("dns not normalized: %+v", wg.DnsServers)
	}
	if wg.Tunnels[0].Name != "wg0" {
		t.Errorf("tunnel name not trimmed: %q", wg.Tunnels[0].Name)
	}
	if wg.Tunnels[0].EndpointDomain != "home.example.com" {
		t.Errorf("domain not trimmed: %q", wg.Tunnels[0].EndpointDomain)
	}
}
