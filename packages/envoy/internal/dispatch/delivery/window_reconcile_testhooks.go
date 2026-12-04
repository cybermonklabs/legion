//go:build testhooks

package delivery

import "context"

// makeResetSignals makes the two one-signal channels ResetForTest sends on (resetCh, resetWake).
// NewWindowReconcile calls it.
func (r *WindowReconcile) makeResetSignals() {
	r.resetCh = make(chan struct{}, 1)
	r.resetWake = make(chan struct{}, 1)
}

// ResetForTest has the running reconcile's loop owe a full pass at its next turn, and wakes it for
// that turn, without waiting for the loop, which the test gate may hold (each send drops where a
// signal already waits). After the test reset hook has emptied the window facts, a process that had
// just started would pass at once; this does the same, rather than leave the facts empty until the
// next tick. It also forgets the branch rules it read, under rulesMu.
func (r *WindowReconcile) ResetForTest(_ context.Context) error {
	if r == nil {
		return nil
	}
	r.rulesMu.Lock()
	r.rulesCache = nil
	r.rulesMu.Unlock()
	select {
	case r.resetCh <- struct{}{}:
	default:
	}
	select {
	case r.resetWake <- struct{}{}:
	default:
	}
	return nil
}
