package metrics

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// From the daemon API's claim-words entry a claim's word says nothing of a turn — `running` is an
// agent in a turn and one between turns alike — and `in_turn.<role>` says whether it is in one.
// The in-a-turn segment and the idle hours by role read a role in a turn where its newest in_turn
// mark is true, and, of the marks a daemon before the entry made, where its newest claim mark is
// `working`. The root's implementer works from hour 0 under a daemon before the entry, which is
// upgraded at hour 1 while the turn goes on, so the claim's word arrives with an in_turn of true;
// the turn ends at hour 2, and another runs from hour 4 to 5. So three of the bar's six hours are
// in a turn and three are idle, by both rules.
func TestARoleIsInATurnByItsInTurnMarksAndByAnOlderDaemonsWorking(t *testing.T) {
	root := newIssue("INFRA-1").openedAt(hour(-1)).worked("implementer", hour(0)).closedAt(hour(6)).
		statusAt(hour(0), "in_progress").
		observe(legion.FieldSlot, hour(0), "0").
		observe(legion.FieldSlot, hour(6), "null").
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(6), "done").
		observeString(legion.ClaimFieldPrefix+"implementer", hour(0), "working").
		observeString(legion.ClaimFieldPrefix+"implementer", hour(1), "running").
		observe(legion.InTurnFieldPrefix+"implementer", hour(1), "true").
		observe(legion.InTurnFieldPrefix+"implementer", hour(2), "false").
		observe(legion.InTurnFieldPrefix+"implementer", hour(4), "true").
		observe(legion.InTurnFieldPrefix+"implementer", hour(5), "false")

	facts := factsAt(fixture(hour(-24), hour(24), root), nil)["INFRA-1"]
	if bar := facts.Bars["implementer"]; bar.Hours != 6 || bar.Segments.InATurn != 3 || bar.Segments.Idle != 3 {
		t.Errorf("the implementer's bar is %+v, want 6 hours, 3 of them in a turn and 3 idle", bar)
	}
	if idle := facts.IdleByRole["implementer"]; idle != 3 {
		t.Errorf("the implementer's idle hours are %g, want the 3 it held the slot out of a turn", idle)
	}
}
