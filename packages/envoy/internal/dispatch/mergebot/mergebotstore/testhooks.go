//go:build testhooks

package mergebotstore

import (
	"cmp"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// OperatorStopSendsForTest sets the send limit, stop margin, and clock. Zero durations and a nil
// clock select the production defaults. Committed runs after the stop's commit and before its first
// read, Waits runs after the first read, Recorded runs before the sender reads the stop, and
// Rechecked runs after each classification with the count still pending. Saved runs after each save
// that succeeded, with what the save names; an error it answers stands for a reply the database
// lost after the save committed.
type OperatorStopSendsForTest struct {
	Limit, Margin time.Duration
	Clock         clock.Clock
	Committed     func(repos []string)
	Waits         func(repos []string, sends int)
	Recorded      func(repo string)
	Rechecked     func(pending int)
	Saved         func(what string) error
}

// WithOperatorStopSendsForTest is s with sends in place of the deployment's.
func (s *Store) WithOperatorStopSendsForTest(sends OperatorStopSendsForTest) *Store {
	copy := *s
	copy.clock = cmp.Or(sends.Clock, clock.Real())
	copy.sends = operatorStopSends{limit: sends.Limit, margin: sends.Margin, committed: sends.Committed,
		waits: sends.Waits, recorded: sends.Recorded, rechecked: sends.Rechecked, saved: sends.Saved}
	return &copy
}
