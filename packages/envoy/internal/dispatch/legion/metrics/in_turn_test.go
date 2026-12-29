package metrics

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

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
