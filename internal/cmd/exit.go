package cmd

import (
	"errors"
)

// CLI exit codes: the documented contract for scripts, CI and systemd
// units (the table lives in the status/wait help text and SPEC 3).
// Two disjoint classes - tunnel verdicts (status / wait) and update
// verdicts (update check) - so a caller can branch on a code without
// ambiguity. Every other command keeps the cobra default: 0 success,
// 1 error.
const (
	// Tunnel verdicts: portato status / portato wait. The names mirror the
	// forward states they report.
	ExitConnected  = 0 // connected
	ExitStateError = 1 // error (also the generic failure code)
	ExitOff        = 2 // off
	ExitConnecting = 3 // connecting or reconnecting
	ExitUnknown    = 4 // the daemon does not know this tuber
	ExitDaemonDown = 5 // no reachable daemon

	// Update verdicts: portato update check. A separate class from the
	// tunnel codes.
	ExitUpdateAvailable = 10 // a newer release exists
	ExitNotComparable   = 11 // dev build, or a latest tag that is not a strict vX.Y.Z
)

// exitError carries a verdict exit code up through the cobra return path:
// RunE returns it, Execute hands it to main, and main maps it via ExitCode
// instead of exiting 1 unconditionally. err is optional: when nil the
// command has already printed everything the user needs (its message is
// empty and printSilencedError stays quiet); when set it is printed to
// stderr exactly once, like any other error.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

// exitErr builds an exitError. code 0 is never wrapped (a connected verdict
// is a plain nil return), so the mapping in ExitCode stays total.
func exitErr(code int, err error) error {
	return &exitError{code: code, err: err}
}

// ExitCode maps an Execute error to the process exit code: a verdict
// code for exitError, 1 for anything else. main.go is the only
// caller; nil never reaches it.
func ExitCode(err error) int {
	var ee *exitError
	if errors.As(err, &ee) && ee.code > 0 {
		return ee.code
	}
	return 1
}
