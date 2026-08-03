package wguard

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// DNSResolver implements Resolver by querying the given dnsServers directly
// with miekg/dns, completely bypassing the OS DNS cache and resolver chain
// (spec §3.4). Stateless apart from the logger; dnsServers is passed per call
// so config changes take effect immediately.
type DNSResolver struct {
	log *slog.Logger
}

// NewDNSResolver constructs a DNSResolver. log may be nil (defaults to slog.Default).
func NewDNSResolver(log *slog.Logger) *DNSResolver {
	if log == nil {
		log = slog.Default()
	}
	return &DNSResolver{log: log}
}

// Resolve tries each dnsServer in order; the first to return an A record wins.
// A bare "host" gets ":53" appended. UDP first; on UDP truncation it retries
// the same server over TCP.
func (r *DNSResolver) Resolve(domain string, dnsServers []string) (netip.Addr, error) {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(strings.TrimSuffix(strings.TrimSpace(domain), ".")), dns.TypeA)
	m.RecursionDesired = true

	client := &dns.Client{Net: "udp", Timeout: 3 * time.Second}
	for _, srv := range dnsServers {
		addr := normalizeAddr(srv)
		for _, proto := range []string{"udp", "tcp"} {
			client.Net = proto
			reply, _, err := client.Exchange(m, addr)
			if err != nil {
				r.log.Debug("dns server failed", "server", srv, "err", err)
				continue // server unreachable / timed out → try next
			}
			if reply != nil && reply.Rcode == dns.RcodeSuccess {
				if ip := firstA(reply); ip.IsValid() {
					return ip, nil
				}
			}
			// Success code but no A record → not this server's job; keep trying.
			if proto == "udp" && reply != nil && reply.Truncated {
				continue // retry same server over TCP
			}
			break // rcode/no-answer: move to next server
		}
	}
	return netip.Addr{}, fmt.Errorf("no A record for %q from any of %v", domain, dnsServers)
}

func normalizeAddr(srv string) string {
	s := strings.TrimSpace(srv)
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	return net.JoinHostPort(s, "53")
}

func firstA(msg *dns.Msg) netip.Addr {
	for _, rr := range msg.Answer {
		if a, ok := rr.(*dns.A); ok && a.A != nil {
			if ip, ok := netip.AddrFromSlice(a.A); ok {
				return ip
			}
		}
	}
	return netip.Addr{}
}
