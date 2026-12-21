package mergewindow_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// A create of a failure whose answer is lost and the next pass make one run, as a lost create of a
// success does: the pass reads the head, finds the run by the external_id the create sent, takes it
// as the head's posted run, confirmed, retires the create's attempt and writes nothing to GitHub. A
// failure's create holds back no later create at its head, so this read alone keeps the pass from
// making a second failure run. Here Q holds P, then P is free, then Q holds P again, and GitHub
// takes P's failure create but its answer cannot be read. Negative control: a read that records no
// lost create's run makes P's failure a second time.
func TestALostFailureCreateAndTheNextPassMakeOneRun(t *testing.T) {
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Approve(2, x.q)
	h.Pass()
	w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	w.require(t, "P free", create(x.p, "success", freeTitle(1)), patch(x.q))
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "failure", LoseResponse: true})
	h.Settle(2, x.q)
	h.Pass()
	w.require(t, "Q holds P again, P's failure taken and its answer lost", create(x.p, "failure", "Held by #2"), patch(x.q))
	lost := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	h.Clock.Advance(time.Minute)
	attempts, posted := h.GitHub.Attempts(), len(h.Posted())
	logged := logJSON(h.Evaluator)

	h.Pass()

	requireLostCreateAdopted(t, h, logged, lost, attempts, posted)
}
