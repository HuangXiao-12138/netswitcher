package wguard

import (
	"bytes"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/netswitcher/netswitcher/pkg/winutil"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// runner is the sc.exe execution seam. Production = realRunner (exec.Command +
// HideWindow + GBK decode). Tests inject a fake.
type runner func(name string, args ...string) ([]byte, error)

// ServiceRestarter implements Restarter via sc.exe (stop then start).
type ServiceRestarter struct {
	run       runner
	log       *slog.Logger
	pollRetry func() // called between status polls; tests set to a no-op for speed
}

// NewServiceRestarter builds a production Restarter (real sc.exe).
func NewServiceRestarter(log *slog.Logger) *ServiceRestarter {
	if log == nil {
		log = slog.Default()
	}
	return &ServiceRestarter{run: realRunner, log: log, pollRetry: func() { time.Sleep(500 * time.Millisecond) }}
}

// Status queries WireGuardTunnel$<name> state.
func (s *ServiceRestarter) Status(name string) (ServiceState, error) {
	out, err := s.run("sc.exe", "query", svc(name))
	text := decode(out)
	if isMissing(text, err) {
		return ServiceMissing, nil
	}
	if err != nil {
		return "", fmt.Errorf("sc query %s: %w", name, err)
	}
	switch {
	case strings.Contains(text, "RUNNING"):
		return ServiceRunning, nil
	case strings.Contains(text, "STOPPED"), strings.Contains(text, "STOP_PENDING"):
		return ServiceStopped, nil
	default:
		return ServiceStopped, nil
	}
}

// Restart stops then starts the service, polling until each settles.
func (s *ServiceRestarter) Restart(name string) error {
	if out, err := s.run("sc.exe", "stop", svc(name)); err != nil && !isMissing(decode(out), err) {
		// "not running" / access errors from stop are non-fatal; continue to start.
		s.log.Debug("sc stop returned", "tunnel", name, "err", err)
	}
	if err := s.waitFor(name, ServiceStopped, 30); err != nil {
		return fmt.Errorf("stop %s: %w", name, err)
	}
	if _, err := s.run("sc.exe", "start", svc(name)); err != nil {
		return fmt.Errorf("sc start %s: %w", name, err)
	}
	if err := s.waitFor(name, ServiceRunning, 30); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	return nil
}

// waitFor polls Status up to maxAttempts times (maxAttempts × pollRetry
// interval = 30 × 500ms = 15s in production) for want. Returns an error if the
// service is missing or the desired state is not reached within the budget.
func (s *ServiceRestarter) waitFor(name string, want ServiceState, maxAttempts int) error {
	for i := 0; i < maxAttempts; i++ {
		st, err := s.Status(name)
		if err == nil && st == want {
			return nil
		}
		if st == ServiceMissing {
			return fmt.Errorf("service %s missing", name)
		}
		s.pollRetry()
	}
	return fmt.Errorf("timed out waiting for %s to reach %s", name, want)
}

func svc(name string) string {
	const prefix = "WireGuardTunnel$"
	if strings.HasPrefix(name, prefix) {
		return name
	}
	return prefix + name
}

func isMissing(text string, err error) bool {
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	for _, m := range []string{"does not exist", "找不到", "无法找到", "指定的服务"} {
		if strings.Contains(text, m) || strings.Contains(errMsg, m) {
			return true
		}
	}
	return false
}

// realRunner runs cmd via exec with no console window; decodes GBK on zh Windows.
func realRunner(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	winutil.HideWindow(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.Bytes(), err
}

func decode(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	if s, err := simplifiedchinese.GBK.NewDecoder().Bytes(b); err == nil {
		return string(s)
	}
	return string(b)
}
