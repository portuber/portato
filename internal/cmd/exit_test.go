package cmd

import (
	"errors"
	"fmt"
	"testing"

	"github.com/portuber/portato/internal/forward"
)

func TestExitCodeVerdicts(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil never reaches main but stays 1", nil, 1},
		{"generic error", errors.New("boom"), 1},
		{"wrapped generic", fmt.Errorf("wrap: %w", errors.New("boom")), 1},
		{"daemon down", exitErr(ExitDaemonDown, errDaemonDown), ExitDaemonDown},
		{"state verdict without message", exitErr(ExitOff, nil), ExitOff},
		{"update verdict", exitErr(ExitUpdateAvailable, nil), ExitUpdateAvailable},
		{"verdict wrapped again", fmt.Errorf("outer: %w", exitErr(ExitNotComparable, nil)), ExitNotComparable},
		{"zero code never wraps a real error", exitErr(0, errors.New("x")), 1},
	}
	for _, tc := range cases {
		if got := ExitCode(tc.err); got != tc.want {
			t.Errorf("%s: ExitCode = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestExitErrorMessage(t *testing.T) {
	if got := exitErr(ExitStateError, nil).Error(); got != "" {
		t.Errorf("messageless verdict Error() = %q, want empty", got)
	}
	if got := exitErr(ExitDaemonDown, errDaemonDown).Error(); got != errDaemonDown.Error() {
		t.Errorf("wrapped verdict Error() = %q, want the daemon hint", got)
	}
}

func TestExitErrorUnwrap(t *testing.T) {
	inner := errors.New("inner")
	if !errors.Is(exitErr(ExitStateError, inner), inner) {
		t.Error("exitError must unwrap to its wrapped error")
	}
	if ee, ok := exitErr(ExitOff, nil).(*exitError); !ok || ee.Unwrap() != nil {
		t.Error("nil wrap must unwrap to nil")
	}
}

func TestStateExitCodeTable(t *testing.T) {
	cases := []struct {
		state forward.State
		want  int
	}{
		{forward.Connected, ExitConnected},
		{forward.Error, ExitStateError},
		{forward.Off, ExitOff},
		{forward.Connecting, ExitConnecting},
		{forward.Reconnecting, ExitConnecting},
	}
	for _, tc := range cases {
		if got := stateExitCode(tc.state); got != tc.want {
			t.Errorf("state %s: code = %d, want %d", tc.state, got, tc.want)
		}
	}
}
