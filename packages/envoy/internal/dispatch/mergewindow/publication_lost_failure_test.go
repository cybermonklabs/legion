package mergewindow_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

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
