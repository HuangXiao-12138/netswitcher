// Package config defines NetSwitcher's configuration model (spec §6) and the
// load / save / validate / watch operations on it.
//
// The on-disk format is a single JSON file at
// %ProgramData%\NetSwitcher\config.json. All write operations are atomic
// (write to .tmp, fsync, rename) and validated up front: a config that fails
// any §6.4 rule is rejected wholesale with field-level errors so the GUI can
// point at the offending input.
package config

import (
	"fmt"
	"strings"
)

// SchemaVersion is the current config schema version (spec §6.3).
const SchemaVersion = 1

// Config is the top-level configuration document.
type Config struct {
	SchemaRef     string    `json:"$schema,omitempty"`
	Version       int       `json:"version"`
	ActiveProfile string    `json:"activeProfile"`
	Profiles      []Profile `json:"profiles"`
	LogLevel      string    `json:"logLevel,omitempty"`
	WireGuard     *WireGuardConfig `json:"wireguard,omitempty"`
	loadedPath    string    // populated by Load; not serialized
}

// Profile is one named rule set. Exactly one profile (the active one) drives
// routing at a time.
type Profile struct {
	ID                    string        `json:"id"`
	Name                  string        `json:"name"`
	Rules                 []Rule        `json:"rules"`
	DefaultRouteInterface string        `json:"defaultRouteInterface,omitempty"`
	AutoManageMetrics     *bool         `json:"autoManageMetrics,omitempty"` // default true
	MetricPolicy          *MetricPolicy `json:"metricPolicy,omitempty"`
	NrptRules             []NrptRule    `json:"nrptRules,omitempty"`
}

// NrptRule maps a domain suffix to a DNS server via the Windows Name Resolution
// Policy Table. Add-DnsClientNrptRule makes *.{Domain} resolve via NameServers,
// so — combined with an IP route covering the resolved range — traffic for that
// domain exits the desired interface. e.g. Domain="luculent.vip" +
// NameServers=["168.168.1.1"] + a route for 168.168.0.0/16 → 以太网3 makes
// *.luculent.vip resolve to internal IPs and route over Ethernet.
type NrptRule struct {
	ID          string   `json:"id"`
	Domain      string   `json:"domain"`      // e.g. "luculent.vip" → NRPT namespace ".luculent.vip"
	NameServers []string `json:"nameServers"` // DNS server IPs, e.g. ["168.168.1.1"]
	Enabled     *bool    `json:"enabled,omitempty"`
}

// IsEnabled returns whether an NRPT rule is enabled (default true when unset).
func (r *NrptRule) IsEnabled() bool {
	if r == nil {
		return false
	}
	if r.Enabled != nil {
		return *r.Enabled
	}
	return true
}

// Rule maps one destination CIDR to one interface.
type Rule struct {
	ID           string `json:"id"`
	Destination  string `json:"destination"`  // CIDR, e.g. "168.168.0.0/16"
	ViaInterface string `json:"viaInterface"` // Windows interface name or Description
	ViaGateway   string `json:"viaGateway"`   // "auto" or an IPv4 literal
	Metric       int    `json:"metric,omitempty"`
	Enabled      *bool  `json:"enabled,omitempty"` // default true
}

// MetricPolicy controls how AutoManageMetrics sets interface metrics so the
// preferred interface wins the default route (spec §7.5).
type MetricPolicy struct {
	PreferredInterface string `json:"preferredInterface,omitempty"`
	PreferredMetric    int    `json:"preferredMetric,omitempty"`
	OthersMetric       int    `json:"othersMetric,omitempty"`
}

// WireGuardConfig drives the wguard subsystem: monitoring Endpoint domains of
// installed WireGuardTunnel$<name> services and auto-restarting a tunnel when
// its domain's resolved IP changes (so DDNS users don't reconnect by hand).
// Nil/empty means the subsystem is disabled.
type WireGuardConfig struct {
	Enabled                  bool       `json:"enabled"`
	PollIntervalSeconds      int        `json:"pollIntervalSeconds,omitempty"`
	ReconnectCooldownSeconds int        `json:"reconnectCooldownSeconds,omitempty"`
	DnsServers               []string   `json:"dnsServers,omitempty"`
	Tunnels                  []WGTunnel `json:"tunnels,omitempty"`
}

// WGTunnel pairs a WireGuard tunnel (service name <name> in
// WireGuardTunnel$<name>) with the DDNS domain to monitor.
type WGTunnel struct {
	Name           string `json:"name"`
	EndpointDomain string `json:"endpointDomain"`
	Enabled        *bool  `json:"enabled,omitempty"` // default true
}

// IsEnabled reports whether this tunnel is monitored (default true when unset).
func (t *WGTunnel) IsEnabled() bool {
	if t == nil {
		return false
	}
	if t.Enabled != nil {
		return *t.Enabled
	}
	return true
}

// Defaults.
const (
	DefaultMetric          = 1
	DefaultPreferredMetric = 10
	DefaultOthersMetric    = 50
)

// ActiveProfileOrDefault returns the active profile, or nil if activeProfile
// is unset / points at a missing id (caller should treat nil as "no rules").
func (c *Config) ActiveProfileOrDefault() *Profile {
	if c == nil {
		return nil
	}
	for i := range c.Profiles {
		if c.Profiles[i].ID == c.ActiveProfile {
			return &c.Profiles[i]
		}
	}
	return nil
}

// AutoManage returns whether the profile wants metric management (default true).
func (p *Profile) AutoManage() bool {
	if p == nil {
		return false
	}
	if p.AutoManageMetrics != nil {
		return *p.AutoManageMetrics
	}
	return true
}

// IsEnabled returns whether a rule is enabled (default true when unset).
func (r *Rule) IsEnabled() bool {
	if r == nil {
		return false
	}
	if r.Enabled != nil {
		return *r.Enabled
	}
	return true
}

// EffectiveMetric returns the rule metric, defaulting to DefaultMetric.
func (r *Rule) EffectiveMetric() int {
	if r == nil || r.Metric <= 0 {
		return DefaultMetric
	}
	return r.Metric
}

// applyDefaults normalizes zero values to their documented defaults so the
// rest of the code never has to re-derive them.
func (c *Config) applyDefaults() {
	if c.Version == 0 {
		c.Version = SchemaVersion
	}
	for i := range c.Profiles {
		p := &c.Profiles[i]
		if p.AutoManageMetrics == nil {
			t := true
			p.AutoManageMetrics = &t
		}
		if p.MetricPolicy == nil && p.AutoManage() {
			p.MetricPolicy = &MetricPolicy{}
		}
		if p.MetricPolicy != nil {
			if p.MetricPolicy.PreferredMetric == 0 {
				p.MetricPolicy.PreferredMetric = DefaultPreferredMetric
			}
			if p.MetricPolicy.OthersMetric == 0 {
				p.MetricPolicy.OthersMetric = DefaultOthersMetric
			}
		}
		for j := range p.Rules {
			r := &p.Rules[j]
			if r.Enabled == nil {
				t := true
				r.Enabled = &t
			}
			if r.Metric == 0 {
				r.Metric = DefaultMetric
			}
			if r.ViaGateway == "" {
				r.ViaGateway = "auto"
			}
		}
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	if c.WireGuard != nil {
		w := c.WireGuard
		// 规范化（L8）：trim 每项 + 丢空 + 去重 + 保序，再 trim 隧道名 / 域名——避免保存的
		// config.json 残留空白 / 重复 DNS 或带空白的域名，否则 reload 后 dirty 比对失真、
		// watcher 拿到重复 DNS。先规范化再判空填默认。
		w.DnsServers = normalizeDnsServers(w.DnsServers)
		if w.PollIntervalSeconds == 0 {
			w.PollIntervalSeconds = 30
		}
		if w.ReconnectCooldownSeconds == 0 {
			w.ReconnectCooldownSeconds = 60
		}
		if len(w.DnsServers) == 0 {
			w.DnsServers = []string{"223.5.5.5", "119.29.29.29"}
		}
		for i := range w.Tunnels {
			w.Tunnels[i].Name = strings.TrimSpace(w.Tunnels[i].Name)
			w.Tunnels[i].EndpointDomain = strings.TrimSpace(w.Tunnels[i].EndpointDomain)
			if w.Tunnels[i].Enabled == nil {
				t := true
				w.Tunnels[i].Enabled = &t
			}
		}
	}
}

// Clone returns a deep copy of the config (M12): all slices (Profiles, Rules,
// NrptRules, DnsServers, Tunnels) and pointer fields (*bool, *MetricPolicy,
// *WireGuardConfig) are duplicated, so mutating the copy never races with
// concurrent readers of the original. appapi.SaveWireGuardConfig clones before
// applyDefaults/Validate mutate the to-be-saved document — without this the
// shallow `*Config()` copy shares the Profiles backing array with the live
// c.cfg that ApplyOnce may be reading concurrently.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	cp := *c
	if c.Profiles != nil {
		cp.Profiles = make([]Profile, len(c.Profiles))
		for i := range c.Profiles {
			cp.Profiles[i] = c.Profiles[i].clone()
		}
	}
	if c.WireGuard != nil {
		wc := c.WireGuard.clone()
		cp.WireGuard = &wc
	}
	return &cp
}

// clone returns a deep copy of a profile (helper for Config.Clone).
func (p Profile) clone() Profile {
	cp := p // cp.*Rules 仍 alias 原 slice（只读源）
	if p.Rules != nil {
		rules := make([]Rule, len(p.Rules))
		for i := range p.Rules {
			r := p.Rules[i]
			if r.Enabled != nil {
				e := *r.Enabled
				r.Enabled = &e
			}
			rules[i] = r
		}
		cp.Rules = rules
	}
	if p.NrptRules != nil {
		nr := make([]NrptRule, len(p.NrptRules))
		for i := range p.NrptRules {
			n := p.NrptRules[i]
			if n.Enabled != nil {
				e := *n.Enabled
				n.Enabled = &e
			}
			if n.NameServers != nil {
				n.NameServers = append([]string(nil), p.NrptRules[i].NameServers...)
			}
			nr[i] = n
		}
		cp.NrptRules = nr
	}
	if p.AutoManageMetrics != nil {
		v := *p.AutoManageMetrics
		cp.AutoManageMetrics = &v
	}
	if p.MetricPolicy != nil {
		mp := *p.MetricPolicy
		cp.MetricPolicy = &mp
	}
	return cp
}

// clone returns a deep copy of a WireGuardConfig (helper for Config.Clone).
func (w WireGuardConfig) clone() WireGuardConfig {
	cp := w
	if w.DnsServers != nil {
		cp.DnsServers = append([]string(nil), w.DnsServers...)
	}
	if w.Tunnels != nil {
		ts := make([]WGTunnel, len(w.Tunnels))
		for i := range w.Tunnels {
			t := w.Tunnels[i]
			if t.Enabled != nil {
				e := *t.Enabled
				t.Enabled = &e
			}
			ts[i] = t
		}
		cp.Tunnels = ts
	}
	return cp
}

// normalizeDnsServers 规范化 DNS 列表（L8）：trim 每项、丢空、去重、保序。
// applyDefaults 在判空填默认之前调用，保证落盘的 config.json 干净、reload 一致。
func normalizeDnsServers(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// ValidationError is a single field-level validation problem (spec §6.4.6).
type ValidationError struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidationErrors is a collection of validation problems.
type ValidationErrors []ValidationError

func (e ValidationErrors) Error() string {
	if len(e) == 0 {
		return "no validation errors"
	}
	parts := make([]string, 0, len(e))
	for _, ve := range e {
		parts = append(parts, fmt.Sprintf("%s: %s", ve.Path, ve.Message))
	}
	return strings.Join(parts, "; ")
}

// Validation error codes (spec §9 error codes reused where applicable).
const (
	CodeInvalidCIDR    = "INVALID_CIDR"
	CodeInvalidGateway = "INVALID_GATEWAY"
	CodeDuplicateRule  = "DUPLICATE_RULE"
	CodeUnknownProfile = "UNKNOWN_PROFILE"
	CodeInvalidConfig  = "INVALID_CONFIG"
	CodeMissingField   = "MISSING_FIELD"
)
