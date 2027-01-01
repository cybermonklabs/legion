//go:build testhooks

package mergebotstore

import "time"

// OperatorStopSendsForTest is, for a test, how long a send that SendUnlessStopped records may run
// (Limit) and the margin that SetOperatorStops waits past it (Margin), each the deployment's where
// zero; Waits runs where SetOperatorStops has read the sends of repos and begins to wait them out, and
// Recorded runs where SendUnlessStopped has recorded its send to repo and not yet read the stop.
type OperatorStopSendsForTest struct {
	Limit, Margin time.Duration
	Waits         func(repos []string, sends int)
	Recorded      func(repo string)
}

// WithOperatorStopSendsForTest is s with sends in place of the deployment's.
func (s *Store) WithOperatorStopSendsForTest(sends OperatorStopSendsForTest) *Store {
	copy := *s
	copy.sends = operatorStopSends{limit: sends.Limit, margin: sends.Margin, waits: sends.Waits, recorded: sends.Recorded}
	return &copy
}
