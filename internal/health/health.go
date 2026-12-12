// Package health answers "is this tunnel healthy?" over the daemon's status
// surface. It is the core shared by the status/wait CLI commands and by the
// MCP server's tools: both drive it through the Lister interface, which
// *client.Client and the MCP daemon client both satisfy.
package health

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/portuber/portato/internal/forward"
)

// Lister is the daemon surface the health helpers need: the current status
// of every tuber. The wait poll deliberately asks for nothing else, so the
// interface stays satisfiable by every daemon client in the tree.
type Lister interface {
	List() ([]forward.Status, error)
}

// UnknownTuber reports a name the daemon does not know; the CLI maps it to
// exit code 4.
type UnknownTuber struct {
	Name string
}

func (e *UnknownTuber) Error() string {
	return fmt.Sprintf("unknown tuber %q", e.Name)
}

// Find returns the named tuber's current status in one List round-trip.
func Find(l Lister, name string) (forward.Status, error) {
	statuses, err := l.List()
	if err != nil {
		return forward.Status{}, err
	}
	for _, s := range statuses {
		if s.Name == name {
			return s, nil
		}
	}
	return forward.Status{}, &UnknownTuber{Name: name}
}

// WaitOutcome says why a wait ended. It is meaningful only when WaitFor
// returned a nil error; on the error paths the zero value (WaitNone) stays,
// so a half-filled result never reads as a success.
type WaitOutcome int

const (
	WaitNone        WaitOutcome = iota // no outcome: the wait aborted with an error
	WaitConnected                      // the tuber reached Connected
	WaitTimeout                        // the timeout elapsed first
	WaitCanceled                       // the context was canceled (interrupt)
	WaitPendingHost                    // the tuber is blocked on an unknown host key
)

func (o WaitOutcome) String() string {
	switch o {
	case WaitConnected:
		return "connected"
	case WaitTimeout:
		return "timeout"
	case WaitCanceled:
		return "canceled"
	case WaitPendingHost:
		return "pending-host"
	default:
		return "none"
	}
}

// WaitResult is the outcome of a wait poll: the last observed status and why
// the wait ended. Status is the zero Status when no poll ever answered.
type WaitResult struct {
	Status  forward.Status
	Outcome WaitOutcome
}

// The poll cadence: 200ms growing by half to a 1s cap. Short enough to feel
// instant right after `portato enable`, gentle enough not to busy-loop the
// daemon across a long CI wait.
const (
	pollStart = 200 * time.Millisecond
	pollMax   = time.Second
)

// WaitFor polls l until name is Connected, the timeout elapses, or ctx is
// done. Only Connected ends the wait early: Error backs off and retries, and
// Off is the transient state right after an enable, so every other state is
// waitable. An unknown tuber aborts immediately (UnknownTuber), and a List
// error aborts the wait (usually the daemon went away mid-wait). A timeout
// of 0 means "wait forever"; a negative timeout is rejected - the daemon is
// not the only caller, and none of them should have to re-validate. The
// context is then the only way out.
func WaitFor(ctx context.Context, l Lister, name string, timeout time.Duration) (WaitResult, error) {
	return waitFor(ctx, l, name, timeout, settleConnected)
}

// WaitSettled is WaitFor with one more early exit: a tuber blocked on an
// unknown SSH host key (PendingHost set) settles too, because the dial keeps
// failing until the user decides in the TUI. The Phase 62 MCP toggle tools
// use it so enable_tuber can answer "pending host key" with the fingerprint
// instead of spending its whole wait budget on a decision only the human can
// make. A passphrase or password prompt (state Connecting while blocked)
// still waits like any other state.
func WaitSettled(ctx context.Context, l Lister, name string, timeout time.Duration) (WaitResult, error) {
	return waitFor(ctx, l, name, timeout, settleConnectedOrPendingHost)
}

// settleConnected is WaitFor's early exit: only Connected settles.
func settleConnected(st forward.Status) (WaitOutcome, bool) {
	if st.State == forward.Connected {
		return WaitConnected, true
	}
	return WaitNone, false
}

// settleConnectedOrPendingHost also settles on a pending unknown host key.
func settleConnectedOrPendingHost(st forward.Status) (WaitOutcome, bool) {
	if st.PendingHost != "" {
		return WaitPendingHost, true
	}
	return settleConnected(st)
}

func waitFor(ctx context.Context, l Lister, name string, timeout time.Duration, settle func(forward.Status) (WaitOutcome, bool)) (WaitResult, error) {
	if timeout < 0 {
		return WaitResult{}, fmt.Errorf("negative timeout %s (0 waits forever)", timeout)
	}
	var last forward.Status
	deadline := time.Time{}
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	delay := pollStart
	for {
		if err := ctx.Err(); err != nil {
			return WaitResult{Status: last, Outcome: WaitCanceled}, nil
		}
		st, err := Find(l, name)
		if err != nil {
			var unknown *UnknownTuber
			if errors.As(err, &unknown) {
				return WaitResult{}, err
			}
			return WaitResult{Status: last}, err
		}
		last = st
		if out, ok := settle(st); ok {
			return WaitResult{Status: st, Outcome: out}, nil
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return WaitResult{Status: last, Outcome: WaitTimeout}, nil
		}
		wait := delay
		if !deadline.IsZero() {
			if remain := time.Until(deadline); remain < wait {
				wait = remain
			}
		}
		if canceled := sleepCtx(ctx, wait); canceled {
			return WaitResult{Status: last, Outcome: WaitCanceled}, nil
		}
		delay += delay / 2
		if delay > pollMax {
			delay = pollMax
		}
	}
}

// sleepCtx waits for d or until ctx is done, reporting which ended it. A
// non-positive d returns immediately (false): the caller re-checks its own
// conditions on the next loop turn.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return true
	case <-t.C:
		return false
	}
}
