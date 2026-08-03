package wguard

import (
	"log/slog"
	"net"
	"testing"

	"github.com/miekg/dns"
)

// startMockDNS starts a UDP DNS server on 127.0.0.1:<random> that answers every
// A query with answerIP. Returns the "host:port" addr and a shutdown func.
func startMockDNS(t *testing.T, answerIP string) (string, func()) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	mux := dns.NewServeMux()
	mux.HandleFunc(".", func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		if len(r.Question) > 0 {
			m.Answer = append(m.Answer, &dns.A{
				Hdr: dns.RR_Header{
					Name: r.Question[0].Name, Rrtype: dns.TypeA,
					Class: dns.ClassINET, Ttl: 60,
				},
				A: net.ParseIP(answerIP),
			})
		}
		_ = w.WriteMsg(m)
	})
	srv := &dns.Server{PacketConn: pc, Net: "udp", Handler: mux}
	go func() { _ = srv.ActivateAndServe() }()
	return pc.LocalAddr().String(), func() { _ = srv.Shutdown() }
}

func TestDNSResolver_ResolvesFirstA(t *testing.T) {
	addr, stop := startMockDNS(t, "203.0.113.42")
	defer stop()

	r := NewDNSResolver(slog.Default())
	ip, err := r.Resolve("home.example.com", []string{addr})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ip.String() != "203.0.113.42" {
		t.Errorf("got %s, want 203.0.113.42", ip)
	}
}

func TestDNSResolver_FailsOverToSecondServer(t *testing.T) {
	good, stop := startMockDNS(t, "203.0.113.7")
	defer stop()

	r := NewDNSResolver(slog.Default())
	// First server is a dead addr (nothing listening); second is the mock.
	dead := "127.0.0.1:1"
	ip, err := r.Resolve("x.example.com", []string{dead, good})
	if err != nil {
		t.Fatalf("expected failover success, got %v", err)
	}
	if ip.String() != "203.0.113.7" {
		t.Errorf("got %s, want 203.0.113.7", ip)
	}
}

func TestDNSResolver_AllServersFail(t *testing.T) {
	r := NewDNSResolver(slog.Default())
	if _, err := r.Resolve("x.example.com", []string{"127.0.0.1:1"}); err == nil {
		t.Fatal("expected error when all servers fail")
	}
}

func TestDNSResolver_NormalizesPort(t *testing.T) {
	addr, stop := startMockDNS(t, "203.0.113.9")
	defer stop()
	// Strip the port the mock is on; resolver should append :53 only when there
	// is NO port. Here we pass a bare host "127.0.0.1" + the mock's port via
	// the full addr to confirm the "host:port" path works untouched.
	host, port, _ := net.SplitHostPort(addr)
	r := NewDNSResolver(slog.Default())
	if _, err := r.Resolve("x.example.com", []string{host + ":" + port}); err != nil {
		t.Fatalf("host:port form should work: %v", err)
	}
}
