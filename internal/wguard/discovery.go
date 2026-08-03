package wguard

import (
	"bufio"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const wireguardServicePrefix = "WireGuardTunnel$"

// ServiceDiscovery implements Discovery by enumerating services (sc query) and
// best-effort reading plaintext .conf files under confRoot.
type ServiceDiscovery struct {
	run      runner
	confRoot string // typically %ProgramFiles%\WireGuard\Data
	log      *slog.Logger
}

// NewServiceDiscovery builds a production Discovery.
func NewServiceDiscovery(log *slog.Logger) *ServiceDiscovery {
	root := os.Getenv("ProgramFiles")
	if root == "" {
		root = `C:\Program Files`
	}
	return &ServiceDiscovery{
		run:      realRunner,
		confRoot: filepath.Join(root, "WireGuard", "Data"),
		log:      log,
	}
}

// Scan lists installed WireGuard tunnels. One `sc query` call is parsed for both
// the service name AND its RUNNING/STOPPED state — cheaper than per-tunnel
// queries and avoids depending on Status()'s sc.exe key-fallback semantics
// (which would otherwise mis-label tunnels under a shared fake runner).
func (d *ServiceDiscovery) Scan() ([]DiscoveredTunnel, error) {
	out, err := d.run("sc.exe", "query", "type=", "service", "state=", "all")
	if err != nil {
		return nil, err
	}
	entries := parseServiceEntries(decode(out))
	res := make([]DiscoveredTunnel, 0, len(entries))
	for _, e := range entries {
		name := strings.TrimPrefix(e.Name, wireguardServicePrefix)
		dom, readable := d.readEndpointDomain(name)
		res = append(res, DiscoveredTunnel{
			Name:           name,
			ServiceRunning: e.Running,
			EndpointDomain: dom,
			ConfReadable:   readable,
		})
	}
	return res, nil
}

// svcEntry is one parsed WireGuardTunnel$ row.
type svcEntry struct {
	Name    string
	Running bool
}

// parseServiceEntries extracts WireGuardTunnel$* services with their RUNNING
// state from `sc query type= service state= all` output. A STATE line is only
// attributed to the most recent service when that service was a WireGuard
// tunnel (so a subsequent non-WG service's RUNNING state doesn't leak into the
// prior tunnel). sc prints "STATE : 4  RUNNING" on en/zh Windows alike.
func parseServiceEntries(text string) []svcEntry {
	var out []svcEntry
	tracking := false // is the current SERVICE_NAME block a WG tunnel?
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if rest, ok := strings.CutPrefix(line, "SERVICE_NAME:"); ok {
			name := strings.TrimSpace(rest)
			tracking = strings.HasPrefix(name, wireguardServicePrefix)
			if tracking {
				out = append(out, svcEntry{Name: name})
			}
			continue
		}
		if tracking && strings.Contains(line, "STATE") && strings.Contains(line, "RUNNING") {
			out[len(out)-1].Running = true
		}
	}
	return out
}

// readEndpointDomain reads <confRoot>/Configurations/<name>.conf (plaintext),
// finds the [Peer] Endpoint = host:port line, returns host. Returns ("",false)
// when the file is missing / unreadable (e.g. DPAPI-encrypted .conf.dpapi).
func (d *ServiceDiscovery) readEndpointDomain(name string) (string, bool) {
	path := filepath.Join(d.confRoot, "Configurations", name+".conf")
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "Endpoint") {
			if host := endpointHost(line); host != "" {
				return host, true
			}
		}
	}
	return "", false
}

// endpointHost parses "Endpoint = home.example.com:51820" → "home.example.com".
// Returns "" if the line has no valid host:port (e.g. binary garbage line).
func endpointHost(line string) string {
	i := strings.Index(line, "=")
	if i < 0 {
		return ""
	}
	val := strings.TrimSpace(line[i+1:])
	// Strip [bracketed]:port (IPv6) or host:port.
	host := val
	if j := strings.LastIndex(val, ":"); j > 0 {
		host = strings.TrimSpace(val[:j])
	}
	host = strings.Trim(host, "[]")
	if host == "" || !strings.Contains(host, ".") {
		return ""
	}
	return host
}
