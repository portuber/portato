package health

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/portuber/portato/internal/forward"
)

// scriptedLister serves one state per List call and then keeps repeating the
// last one, recording how many calls were made.
type scriptedLister struct {
	mu     sync.Mutex
	states []forward.State
	calls  int
	err    error
}

func (s *scriptedLister) List() ([]forward.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	s.calls++
	st := forward.Status{Name: "db", Type: "local", Local: "5432", Remote: "bastion:5432"}
	if len(s.states) == 0 {
		return []forward.Status{st}, nil
	}
	idx := s.calls - 1
	if idx >= len(s.states) {
		idx = len(s.states) - 1
	}
	st.State = s.states[idx]
	return []forward.Status{st}, nil
}

func (s *scriptedLister) callsCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestFind(t *testing.T) {
	l := &scriptedLister{states: []forward.State{forward.Connected, forward.Off}}
	st, err := Find(l, "db")
	if err != nil || st.State != forward.Connected {
		t.Fatalf("Find(db) = %+v, %v; want connected", st, err)
	}
	if _, err := Find(l, "nope"); err == nil {
		t.Fatal("Find(nope) should fail")
	} else {
		var unknown *UnknownTuber
		if !errors.As(err, &unknown) || unknown.Name != "nope" {
			t.Fatalf("Find(nope) err = %v, want UnknownTuber", err)
		}
	}
}

func TestWaitForConnectedImmediately(t *testing.T) {
	l := &scriptedLister{states: []forward.State{forward.Connected}}
	res, err := WaitFor(context.Background(), l, "db", time.Second)
	if err != nil {
		t.Fatalf("WaitFor: %v", err)
	}
	if res.Outcome != WaitConnected || res.Status.State != forward.Connected {
		t.Fatalf("res = %+v, want connected outcome", res)
	}
	if l.callsCount() != 1 {
		t.Errorf("calls = %d, want 1 (no extra poll after success)", l.callsCount())
	}
}

func TestWaitForConnectsAfterRetries(t *testing.T) {
	l := &scriptedLister{states: []forward.State{forward.Off, forward.Connecting, forward.Connected}}
	start := time.Now()
	res, err := WaitFor(context.Background(), l, "db", 5*time.Second)
	if err != nil {
		t.Fatalf("WaitFor: %v", err)
	}
	if res.Outcome != WaitConnected {
		t.Fatalf("outcome = %v, want connected", res.Outcome)
	}
	elapsed := time.Since(start)
	if elapsed < 400*time.Millisecond {
		t.Errorf("elapsed = %v; the cadence must back off between polls (200ms + 300ms)", elapsed)
	}
}

func TestWaitForTimeoutReportsLastState(t *testing.T) {
	l := &scriptedLister{states: []forward.State{forward.Connecting}}
	res, err := WaitFor(context.Background(), l, "db", 300*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitFor: %v", err)
	}
	if res.Outcome != WaitTimeout {
		t.Fatalf("outcome = %v, want timeout", res.Outcome)
	}
	if res.Status.State != forward.Connecting {
		t.Fatalf("last state = %s, want connecting", res.Status.State)
	}
}

func TestWaitForUnknownTuber(t *testing.T) {
	// An empty tuber list: every List returns nothing for the name.
	l := &emptyLister{}
	_, err := WaitFor(context.Background(), l, "db", time.Second)
	var unknown *UnknownTuber
	if !errors.As(err, &unknown) || unknown.Name != "db" {
		t.Fatalf("err = %v, want UnknownTuber db", err)
	}
}

type emptyLister struct{}

func (emptyLister) List() ([]forward.Status, error) { return []forward.Status{}, nil }

func TestWaitForListErrorAborts(t *testing.T) {
	boom := errors.New("daemon went away")
	l := &scriptedLister{states: []forward.State{forward.Connecting}, err: boom}
	if _, err := WaitFor(context.Background(), l, "db", time.Second); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the List error", err)
	}
}

func TestWaitForErrorPathLeavesOutcomeNone(t *testing.T) {
	// A caller that forgets to check err must not read a half-filled result
	// as a success: the outcome stays WaitNone on every error path.
	boom := errors.New("daemon went away")
	l := &scriptedLister{err: boom}
	res, err := WaitFor(context.Background(), l, "db", time.Second)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the List error", err)
	}
	if res.Outcome != WaitNone {
		t.Errorf("outcome = %v, want WaitNone on the error path", res.Outcome)
	}
}

func TestWaitForNegativeTimeoutRejected(t *testing.T) {
	l := &scriptedLister{states: []forward.State{forward.Connected}}
	_, err := WaitFor(context.Background(), l, "db", -time.Second)
	if err == nil || !strings.Contains(err.Error(), "negative timeout") {
		t.Fatalf("err = %v, want a negative-timeout rejection", err)
	}
}

func TestWaitForCanceled(t *testing.T) {
	l := &scriptedLister{states: []forward.State{forward.Connecting}}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	res, err := WaitFor(ctx, l, "db", 30*time.Second)
	if err != nil {
		t.Fatalf("WaitFor: %v", err)
	}
	if res.Outcome != WaitCanceled {
		t.Fatalf("outcome = %v, want canceled", res.Outcome)
	}
}

func TestWaitForZeroTimeoutWaitsForever(t *testing.T) {
	// timeout 0 must not spin: one poll, then the cadence sleeps until the
	// context ends.
	l := &scriptedLister{states: []forward.State{forward.Connecting}}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(250 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	res, err := WaitFor(ctx, l, "db", 0)
	if err != nil {
		t.Fatalf("WaitFor: %v", err)
	}
	if res.Outcome != WaitCanceled {
		t.Fatalf("outcome = %v, want canceled under a zero timeout", res.Outcome)
	}
	if l.callsCount() > 3 {
		t.Errorf("calls = %d under a zero timeout; the poll must back off, not busy-loop", l.callsCount())
	}
	if time.Since(start) < 200*time.Millisecond {
		t.Error("wait returned before the cancel; the zero timeout was not honoured as infinite")
	}
}

// pendingHostLister always reports a tuber in Error with an unknown host key
// pending (the state a dial with accept_new_hosts: false settles into).
type pendingHostLister struct{}

func (pendingHostLister) List() ([]forward.Status, error) {
	return []forward.Status{{
		Name:               "db",
		Type:               "local",
		Local:              "5432",
		Remote:             "bastion:5432",
		State:              forward.Error,
		Error:              "host key rejected",
		PendingHost:        "bastion:22",
		PendingFingerprint: "SHA256:abc",
	}}, nil
}

func TestWaitSettledOnPendingHost(t *testing.T) {
	// A pending host key settles immediately: no amount of further waiting
	// changes anything until the user decides, so the answer carries the
	// pending fields instead of the budget being burned.
	l := pendingHostLister{}
	res, err := WaitSettled(context.Background(), l, "db", 5*time.Second)
	if err != nil {
		t.Fatalf("WaitSettled: %v", err)
	}
	if res.Outcome != WaitPendingHost {
		t.Fatalf("outcome = %v, want pending-host", res.Outcome)
	}
	if res.Status.PendingHost != "bastion:22" || res.Status.PendingFingerprint != "SHA256:abc" {
		t.Fatalf("status = %+v, want the pending host fields", res.Status)
	}
}

func TestWaitSettledStillWaitsOnPlainError(t *testing.T) {
	// Error without a pending host key keeps waiting: the reconnect loop
	// backs off and retries, exactly like WaitFor.
	l := &scriptedLister{states: []forward.State{forward.Error}}
	res, err := WaitSettled(context.Background(), l, "db", 300*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitSettled: %v", err)
	}
	if res.Outcome != WaitTimeout {
		t.Fatalf("outcome = %v, want timeout", res.Outcome)
	}
	if res.Status.State != forward.Error {
		t.Fatalf("last state = %s, want error", res.Status.State)
	}
}

func TestWaitSettledConnected(t *testing.T) {
	l := &scriptedLister{states: []forward.State{forward.Off, forward.Connecting, forward.Connected}}
	res, err := WaitSettled(context.Background(), l, "db", 5*time.Second)
	if err != nil {
		t.Fatalf("WaitSettled: %v", err)
	}
	if res.Outcome != WaitConnected {
		t.Fatalf("outcome = %v, want connected", res.Outcome)
	}
}

func TestWaitForIgnoresPendingHost(t *testing.T) {
	// The CLI wait contract is unchanged: only Connected settles WaitFor; a
	// pending host key is a plain waitable state there.
	l := pendingHostLister{}
	res, err := WaitFor(context.Background(), l, "db", 300*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitFor: %v", err)
	}
	if res.Outcome != WaitTimeout {
		t.Fatalf("outcome = %v, want timeout", res.Outcome)
	}
	if res.Status.PendingHost != "bastion:22" {
		t.Fatalf("status = %+v, want the pending host carried through", res.Status)
	}
}
