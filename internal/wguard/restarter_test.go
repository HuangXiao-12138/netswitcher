package wguard

import (
	"fmt"
	"log/slog"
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

func TestStatus_Running(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"query": scOut("4  RUNNING"),
	}}
	s := &ServiceRestarter{run: fr.run, log: slog.Default()}
	st, err := s.Status("wg0")
	if err != nil {
		t.Fatal(err)
	}
	if st != ServiceRunning {
		t.Errorf("got %s, want running", st)
	}
}

func TestStatus_Stopped(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"query": scOut("1  STOPPED"),
	}}
	s := &ServiceRestarter{run: fr.run, log: slog.Default()}
	if st, _ := s.Status("wg0"); st != ServiceStopped {
		t.Errorf("got %s, want stopped", st)
	}
}

func TestStatus_Missing(t *testing.T) {
	fr := &fakeRunner{outs: map[string]string{
		"query": "The specified service does not exist", // 中文系统也可能: 找不到
	}}
	s := &ServiceRestarter{run: fr.run, log: slog.Default()}
	if st, _ := s.Status("wg0"); st != ServiceMissing {
		t.Errorf("got %s, want missing", st)
	}
}

// TestStatus_MissingViaError covers isMissing's error-message path: real sc.exe
// returns a non-zero exit code (err != nil) carrying the missing marker.
func TestStatus_MissingViaError(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{},
		errs: map[string]error{"query WireGuardTunnel$wg0": fmt.Errorf("The specified service does not exist as an installed service")},
	}
	s := &ServiceRestarter{run: fr.run, log: slog.Default()}
	if st, _ := s.Status("wg0"); st != ServiceMissing {
		t.Errorf("got %s, want missing (via error path)", st)
	}
}

func TestRestart_StopThenStart(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{
			"stop WireGuardTunnel$wg0":  "",
			"start WireGuardTunnel$wg0": "",
		},
		querySeq: []string{
			scOut("1  STOPPED"), // stop-phase wait: service is stopped
			scOut("4  RUNNING"), // start-phase wait: service is now running
		},
	}
	s := &ServiceRestarter{run: fr.run, log: slog.Default(), pollRetry: func() {}}
	if err := s.Restart("wg0"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	joined := strings.Join(fr.calls, "\n")
	if !strings.Contains(joined, "stop WireGuardTunnel$wg0") {
		t.Errorf("expected sc stop, calls=%s", joined)
	}
	if !strings.Contains(joined, "start WireGuardTunnel$wg0") {
		t.Errorf("expected sc start, calls=%s", joined)
	}
}

// TestRestart_StartTimeout verifies waitFor reports a timeout error when the
// service never reaches RUNNING (previously a silent best-effort nil).
func TestRestart_StartTimeout(t *testing.T) {
	fr := &fakeRunner{
		outs: map[string]string{
			"stop WireGuardTunnel$wg0":  "",
			"start WireGuardTunnel$wg0": "",
		},
		querySeq: []string{
			scOut("1  STOPPED"), // stop-phase: stopped
			scOut("1  STOPPED"), // start-phase: stays stopped, never RUNNING
		},
	}
	s := &ServiceRestarter{run: fr.run, log: slog.Default(), pollRetry: func() {}}
	err := s.Restart("wg0")
	if err == nil {
		t.Fatal("expected timeout error when service never reaches RUNNING")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("expected timeout error, got %v", err)
	}
}
