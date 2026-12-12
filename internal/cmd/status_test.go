package cmd

import (
	"strings"
	"testing"

	"github.com/portuber/portato/internal/client"
	"github.com/portuber/portato/internal/forward"
)

func oneStatus(state forward.State, errText string) forward.Status {
	return forward.Status{
		Name:   "db",
		Type:   "local",
		Local:  "5432",
		Remote: "bastion:5432",
		State:  state,
		Error:  errText,
	}
}

func TestStatus_ExitCodeByState(t *testing.T) {
	cases := []struct {
		state forward.State
		code  int
	}{
		{forward.Connected, ExitConnected},
		{forward.Error, ExitStateError},
		{forward.Off, ExitOff},
		{forward.Connecting, ExitConnecting},
		{forward.Reconnecting, ExitConnecting},
	}
	for _, tc := range cases {
		s := newStubServer(t, []forward.Status{oneStatus(tc.state, "")})
		useStub(t, s)
		c, out, _ := captureCmd()
		err := statusRunE(c, []string{"db"})
		// A nil error is the connected success path: exit 0, no ExitCode call.
		got := ExitConnected
		if err != nil {
			got = ExitCode(err)
		}
		if got != tc.code {
			t.Errorf("state %s: exit code = %d, want %d", tc.state, got, tc.code)
		}
		if want := "db: " + tc.state.String(); !strings.Contains(out.String(), want) {
			t.Errorf("state %s: output missing %q\ngot:\n%s", tc.state, want, out.String())
		}
		if err != nil && err.Error() != "" {
			// A state verdict must not double-print: the stdout line is all.
			t.Errorf("state %s: unexpected error message %q", tc.state, err.Error())
		}
	}
}

func TestStatus_ErrorTextIncluded(t *testing.T) {
	s := newStubServer(t, []forward.Status{oneStatus(forward.Error, "dial tcp: connection refused")})
	useStub(t, s)
	c, out, _ := captureCmd()
	err := statusRunE(c, []string{"db"})
	if got := ExitCode(err); got != ExitStateError {
		t.Fatalf("exit code = %d, want %d", got, ExitStateError)
	}
	for _, want := range []string{"db: error", "dial tcp: connection refused"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q\ngot:\n%s", want, out.String())
		}
	}
}

func TestStatus_UnknownTuber(t *testing.T) {
	s := newStubServer(t, sampleStatuses())
	useStub(t, s)
	c, _, _ := captureCmd()
	err := statusRunE(c, []string{"nope"})
	if got := ExitCode(err); got != ExitUnknown {
		t.Fatalf("exit code = %d, want %d", got, ExitUnknown)
	}
	if !strings.Contains(err.Error(), "unknown tuber") {
		t.Errorf("error should name the tuber, got %q", err.Error())
	}
}

func TestStatus_DaemonDown(t *testing.T) {
	prev := dialDaemon
	dialDaemon = func() (*client.Client, error) { return nil, errDaemonDown }
	t.Cleanup(func() { dialDaemon = prev })

	c, _, _ := captureCmd()
	err := statusRunE(c, []string{"db"})
	if got := ExitCode(err); got != ExitDaemonDown {
		t.Fatalf("exit code = %d, want %d", got, ExitDaemonDown)
	}
	if !strings.Contains(err.Error(), "portato daemon is not running") {
		t.Errorf("error should carry the daemon hint, got %q", err.Error())
	}
}

func TestStatus_DaemonDiedBetweenDialAndList(t *testing.T) {
	// requireDaemon's healthz answers, the list call does not: the verdict
	// must be daemon-down (5), not a generic 1 that reads as "tuber error".
	s := newStubServer(t, sampleStatuses())
	s.failList()
	useStub(t, s)

	c, _, _ := captureCmd()
	err := statusRunE(c, []string{"db-stage"})
	if got := ExitCode(err); got != ExitDaemonDown {
		t.Fatalf("exit code = %d, want %d (the daemon stopped answering mid-command)", got, ExitDaemonDown)
	}
	for _, want := range []string{"status:", "engine is shutting down"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should wrap the list failure (%q missing): %q", want, err.Error())
		}
	}
}

func TestStatus_ExactOneArg(t *testing.T) {
	if err := statusCmd.Args(statusCmd, nil); err == nil {
		t.Error("status with no args should be rejected")
	}
	if err := statusCmd.Args(statusCmd, []string{"a", "b"}); err == nil {
		t.Error("status with two args should be rejected")
	}
}
