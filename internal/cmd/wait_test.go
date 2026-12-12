package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/portuber/portato/internal/client"
	"github.com/portuber/portato/internal/forward"
)

func TestWait_AlreadyConnected(t *testing.T) {
	s := newStubServer(t, sampleStatuses()) // db-stage is connected
	useStub(t, s)

	c, out, _ := captureCmd()
	err := waitRunE(c, []string{"db-stage"})
	if err != nil {
		t.Fatalf("waitRunE: %v", err)
	}
	if !strings.Contains(out.String(), "db-stage: connected") {
		t.Errorf("output missing the state line\ngot:\n%s", out.String())
	}
}

func TestWait_TimeoutReportsState(t *testing.T) {
	s := newStubServer(t, []forward.Status{oneStatus(forward.Connecting, "")})
	useStub(t, s)

	prev := waitTimeout
	waitTimeout = 150 * time.Millisecond
	t.Cleanup(func() { waitTimeout = prev })

	start := time.Now()
	c, out, _ := captureCmd()
	err := waitRunE(c, []string{"db"})
	if got := ExitCode(err); got != ExitConnecting {
		t.Fatalf("exit code = %d, want %d (the last-seen state's code)", got, ExitConnecting)
	}
	for _, want := range []string{"timed out after 150ms", "db: connecting"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q\ngot:\n%s", want, out.String())
		}
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("wait took %v; --timeout was not honoured", elapsed)
	}
}

func TestWait_TimeoutOnErrorState(t *testing.T) {
	s := newStubServer(t, []forward.Status{oneStatus(forward.Error, "dial tcp: refused")})
	useStub(t, s)

	prev := waitTimeout
	waitTimeout = 150 * time.Millisecond
	t.Cleanup(func() { waitTimeout = prev })

	c, out, _ := captureCmd()
	err := waitRunE(c, []string{"db"})
	if got := ExitCode(err); got != ExitStateError {
		t.Fatalf("exit code = %d, want %d (an errored tuber is distinguishable from a connecting one)", got, ExitStateError)
	}
	if !strings.Contains(out.String(), "db: error dial tcp: refused") {
		t.Errorf("output should carry the error text\ngot:\n%s", out.String())
	}
}

func TestWait_UnknownTuber(t *testing.T) {
	s := newStubServer(t, sampleStatuses())
	useStub(t, s)

	c, _, _ := captureCmd()
	err := waitRunE(c, []string{"nope"})
	if got := ExitCode(err); got != ExitUnknown {
		t.Fatalf("exit code = %d, want %d", got, ExitUnknown)
	}
	if !strings.Contains(err.Error(), "unknown tuber") {
		t.Errorf("error should name the tuber, got %q", err.Error())
	}
}

func TestWait_DaemonDown(t *testing.T) {
	prev := dialDaemon
	dialDaemon = func() (*client.Client, error) { return nil, errDaemonDown }
	t.Cleanup(func() { dialDaemon = prev })

	c, _, _ := captureCmd()
	err := waitRunE(c, []string{"db"})
	if got := ExitCode(err); got != ExitDaemonDown {
		t.Fatalf("exit code = %d, want %d", got, ExitDaemonDown)
	}
	if !strings.Contains(err.Error(), "portato daemon is not running") {
		t.Errorf("error should carry the daemon hint, got %q", err.Error())
	}
}

func TestWait_DaemonDiedMidWait(t *testing.T) {
	// The healthz probe passes, the first list call fails: the wait aborts
	// with the daemon-down verdict, mirroring status.
	s := newStubServer(t, sampleStatuses())
	s.failList()
	useStub(t, s)

	c, _, _ := captureCmd()
	err := waitRunE(c, []string{"db-stage"})
	if got := ExitCode(err); got != ExitDaemonDown {
		t.Fatalf("exit code = %d, want %d (the daemon stopped answering mid-wait)", got, ExitDaemonDown)
	}
	if !strings.Contains(err.Error(), "wait:") {
		t.Errorf("error should wrap the list failure: %q", err.Error())
	}
}

func TestWait_NegativeTimeoutRejected(t *testing.T) {
	prev := waitTimeout
	waitTimeout = -time.Second
	t.Cleanup(func() { waitTimeout = prev })

	c, _, _ := captureCmd()
	err := waitRunE(c, []string{"db"})
	if err == nil || !strings.Contains(err.Error(), "invalid --timeout") {
		t.Fatalf("err = %v, want an invalid --timeout rejection", err)
	}
	if got := ExitCode(err); got != 1 {
		t.Errorf("a usage error is a generic failure: exit code = %d, want 1", got)
	}
}

func TestWait_ExactOneArg(t *testing.T) {
	if err := waitCmd.Args(waitCmd, nil); err == nil {
		t.Error("wait with no args should be rejected")
	}
	if err := waitCmd.Args(waitCmd, []string{"a", "b"}); err == nil {
		t.Error("wait with two args should be rejected")
	}
}
