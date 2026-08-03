package wguard

import (
	"bufio"
	"log/slog"
	"strings"
)

const wireguardServicePrefix = "WireGuardTunnel$"

// ServiceDiscovery implements Discovery by enumerating services (sc query).
type ServiceDiscovery struct {
	run runner
	log *slog.Logger
}

// NewServiceDiscovery builds a production Discovery.
func NewServiceDiscovery(log *slog.Logger) *ServiceDiscovery {
	if log == nil {
		log = slog.Default()
	}
	return &ServiceDiscovery{
		run: realRunner,
		log: log,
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
		res = append(res, DiscoveredTunnel{
			Name:           strings.TrimPrefix(e.Name, wireguardServicePrefix),
			ServiceRunning: e.Running,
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
