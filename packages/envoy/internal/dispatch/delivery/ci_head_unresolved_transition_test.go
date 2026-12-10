package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/cievidence"
)

// Intake can retain a completed observation while marking its conflicting pair unresolved.
// Receiving that full record must revoke the copy's resolved state too.
func TestAnUnresolvedOnlyRevisionRevokesTheCopiedRunsResolvedState(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(1301)
	run := ciTestRun(81, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)
	rig.publish(t, ciTestRevision(head, 1, []cievidence.CheckRun{run}))
	reader.next(t, ciRevisionApplied, "the resolved observation")
	if copied := rig.copiedRun(t, head); copied.Unresolved {
		t.Fatalf("initial success is unresolved: %+v", copied)
	}

	run.Unresolved, run.Seq = true, 2
	conflict := ciTestRevision(head, 2, []cievidence.CheckRun{run})
	conflict.Settled = false
	rig.publish(t, conflict)
	reader.next(t, ciRevisionApplied, "the unresolved-only revision")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)
	copied := rig.copiedRun(t, head)
	if !copied.Unresolved {
		t.Errorf("revision 2 was committed and acknowledged but run %d remains resolved; intake's retained observation is unresolved: %+v", copied.CheckRunID, copied)
	}
	if copied.Seq != run.Seq {
		t.Errorf("copied source sequence is %d, want unresolved observation's %d", copied.Seq, run.Seq)
	}
}
