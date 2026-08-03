package wguard

import (
	"fmt"
	"log/slog"
	"testing"
)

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
