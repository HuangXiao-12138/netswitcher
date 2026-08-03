package wguard

import (
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
)

// fakeRunner records calls and returns canned outputs keyed by the joined args.
type fakeRunner struct {
	outs  map[string]string
	errs  map[string]error
	calls []string
	// querySeq, when non-empty, returns successive responses for "query" calls
	// (cycling), letting a test simulate stop->STOPPED then start->RUNNING.
	querySeq []string
	qi       int
}

func (f *fakeRunner) run(name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, key)
	var out string
	if args[0] == "query" && len(f.querySeq) > 0 {
		out = f.querySeq[f.qi%len(f.querySeq)]
		f.qi++
	} else {
		out = f.outs[strings.Join(args, " ")]
		if out == "" {
			out = f.outs[args[0]]
		}
	}
	return []byte(out), f.errs[strings.Join(args, " ")]
}

func scOut(state string) string {
	return "SERVICE_NAME: WireGuardTunnel$wg0\n        TYPE               : 10  STATE              : " + state + "\n"
}

func TestWgExeStatus_Running(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{"query": scOut("4  RUNNING")}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	st, err := c.Status("wg0")
	if err != nil {
		t.Fatal(err)
	}
	if st != ServiceRunning {
		t.Errorf("got %s, want running", st)
	}
}

func TestWgExeStatus_Stopped(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{"query": scOut("1  STOPPED")}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if st, _ := c.Status("wg0"); st != ServiceStopped {
		t.Errorf("got %s, want stopped", st)
	}
}

func TestWgExeStatus_Missing(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{"query": "The specified service does not exist"}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if st, _ := c.Status("wg0"); st != ServiceMissing {
		t.Errorf("got %s, want missing", st)
	}
}

func TestWgExeStatus_MissingViaError(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{},
		errs: map[string]error{"query WireGuardTunnel$wg0":
			fmt.Errorf("The specified service does not exist as an installed service")},
	}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if st, _ := c.Status("wg0"); st != ServiceMissing {
		t.Errorf("got %s, want missing (via error path)", st)
	}
}

// 路径探测：注入 PathFinder，测三种结果。
func TestWgExePath_Found(t *testing.T) {
	c := &WgExeController{path: func() string { return `C:\wg.exe` }}
	if p := c.WgExePath(); p != `C:\wg.exe` {
		t.Errorf("got %q", p)
	}
}

func TestWgExePath_NotFound(t *testing.T) {
	c := &WgExeController{path: func() string { return "" }}
	if p := c.WgExePath(); p != "" {
		t.Errorf("got %q, want empty", p)
	}
}

func TestEndpoints_ParsesIPv4(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"show wg0 endpoints": "Yc+Ck4NYbMSu8DQOpXE7oVPAhID+J2JQy15haY6+Igo=\t1.2.3.4:51820\n",
	}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	ep, err := c.Endpoints("wg0")
	if err != nil { t.Fatal(err) }
	if ep.PublicKey != "Yc+Ck4NYbMSu8DQOpXE7oVPAhID+J2JQy15haY6+Igo=" {
		t.Errorf("pubkey=%q", ep.PublicKey)
	}
	if ep.IP.String() != "1.2.3.4" { t.Errorf("ip=%v", ep.IP) }
	if ep.Port != 51820 { t.Errorf("port=%d", ep.Port) }
}

func TestEndpoints_NonePeer(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"show wg0 endpoints": "Yc+Ck4NYbMSu8DQOpXE7oVPAhID+J2JQy15haY6+Igo=\t(none)\n",
	}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if _, err := c.Endpoints("wg0"); err == nil {
		t.Fatal("expected error for (none) endpoint")
	}
}

func TestEndpoints_MultiplePeersFirst(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"show wg0 endpoints": "AAA=\t1.1.1.1:1111\nBBB=\t2.2.2.2:2222\n",
	}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	ep, err := c.Endpoints("wg0")
	if err != nil { t.Fatal(err) }
	if ep.PublicKey != "AAA=" { t.Errorf("expected first peer, got %q", ep.PublicKey) }
}

func TestEndpoints_Empty(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{"show wg0 endpoints": ""}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if _, err := c.Endpoints("wg0"); err == nil {
		t.Fatal("expected error for empty output")
	}
}

func TestEndpoints_WgFail(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{},
		errs: map[string]error{"show wg0 endpoints": fmt.Errorf("exit 1")},
	}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	if _, err := c.Endpoints("wg0"); err == nil {
		t.Fatal("expected error on wg failure")
	}
}

func TestSetEndpoint_CommandArgs(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{}, errs: map[string]error{}}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	ip := netip.MustParseAddr("9.9.9.9")
	if err := c.SetEndpoint("wg0", "PUBKEY=", ip, 51820); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(fr.calls, "\n")
	want := "wg.exe set wg0 peer PUBKEY= endpoint 9.9.9.9:51820"
	if !strings.Contains(joined, want) {
		t.Errorf("expected cmd %q in calls:\n%s", want, joined)
	}
}

func TestSetEndpoint_WgFail(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{},
		errs: map[string]error{"set wg0 peer PUBKEY= endpoint 9.9.9.9:51820":
			fmt.Errorf("exit 1: some wg error")},
	}
	c := &WgExeController{run: fr.run, log: slog.Default()}
	ip := netip.MustParseAddr("9.9.9.9")
	err := c.SetEndpoint("wg0", "PUBKEY=", ip, 51820)
	if err == nil { t.Fatal("expected error") }
	if !strings.Contains(err.Error(), "some wg error") {
		t.Errorf("error should wrap wg stderr, got %v", err)
	}
}
