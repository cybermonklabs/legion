//go:build testhooks

package docs

import "context"

// ResetForTest restores the step to the state NewDecisionStep leaves it in: its own horizon reset,
// no marks, no catch-up read, and the catch-up and the backfill owed again, so the next Tick reads
// the event log from its first event, as a step that has just started does. The test reset hook
// calls it with the test gate closed: Tick enters the gate before it reads or writes any of these
// (testgate.Enter), so no Tick runs while it writes them.
func (s *DecisionStep) ResetForTest(_ context.Context) error {
	s.horizon.Reset()
	s.marks = nil
	s.caughtUpThrough = 0
	s.caughtUpAbove = nil
	s.windowOpens = 0
	s.windowRead = false
	s.catchUpOwed = true
	s.backfillUnknown = true
	return nil
}
