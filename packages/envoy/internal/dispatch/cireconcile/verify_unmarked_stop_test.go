package cireconcile

import (
	"testing"
)

// Beside a listener that writes no mark, only an overflowed record carries its head on by itself,
// and a stopped one does not, overflowed or not (carriesHead): no listener claims the head while
// the stop lasts, and a give-up made once the record was TTL old lasts for good. So the pass reads
// a stopped, overflowed head whose pull request is open at it again, and clears the stop it read
// once its named pull request read proves the head current. A pass that took the overflow alone
// for carriage would stamp the head read with no read of GitHub, and the stop would stand.
func TestBesideAnOlderListenerAStoppedOverflowedHeadIsReadAndItsStopCleared(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	stopped := h.completedRecord()
	stopped.Overflowed = true
	stopped.VerifyStopped, stopped.VerifyStops, stopped.VerifyRetryAt = "a given-up snapshot", 1, 0
	h.putOlderListenerRecord(stopped)
	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))

	for passes := 1; ; passes++ {
		h.pass()
		state, _, ok := h.record()
		if !ok {
			t.Fatal("the head's record is gone")
		}
		if state.VerifyStopped == "" {
			if state.VerifyStops != 0 || state.VerifyRetryAt != 0 || !state.Overflowed {
				t.Fatalf("the clear changed more than the stop: %+v", state)
			}
			break
		}
		if passes == 2 {
			t.Fatalf("after %d passes the stop stands: %+v; check-run reads %d, named pull reads %d",
				passes, state, h.github.countPath(checkRunsPath), h.github.countPath(namedPullPath))
		}
		advance(Interval)
	}
	if got := len(h.lines(verifyReactivated)); got != 1 {
		t.Fatalf("the pass logged %d reactivations, want 1", got)
	}
	if got := h.github.countPath(namedPullPath); got == 0 {
		t.Fatal("the stop was cleared with no named pull request read")
	}
}
