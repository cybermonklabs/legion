package cireconcile

import (
	"strconv"
	"testing"
)

// verdictApp is the verdict App's id, as GitHub's own JSON carries it: the App that writes
// `legion-verdict` and that GitHub makes a check suite for on every push.
const verdictApp = 5341240

// A read of a head leaves the verdict App's suite out of the record, as the listener does
// (DISPATCH_VERDICT_APP_ID): it is no CI result, and written into a settled record it would re-arm
// it, so the head would be published a second time once the App's run completes its suite. The
// pass reads an unread head no webhook reached, whose GitHub answer holds both its CI suite and
// the verdict App's completed one: the record takes the first and not the second, and the head
// settles once.
func TestAReadLeavesTheVerdictAppsCompletedSuiteOutOfTheRecord(t *testing.T) {
	t.Parallel()
	h := newHarnessBeforeTheListener(t, reviewerAppID)
	h.verdict = strconv.Itoa(verdictApp)
	h.reconciler.VerdictAppID = h.verdict
	h.startListener()
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	suite := checkSuite(900, "completed", "success", otherApp, "2026-11-05T03:01:05Z")
	verdictCompleted := checkSuite(901, "completed", "success", verdictApp, "2026-11-05T03:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.github.setCheckSuites(gitHubRepository, headSHA, suite, verdictCompleted)
	settlements := h.subscribe()

	h.pass()

	settled := h.settlement(settlements, "after the pass read the head")
	if settled.SHA != headSHA || settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want the head settled on its one passing check", settled)
	}
	state, _, ok := h.record()
	if !ok {
		t.Fatal("the head has no record after the pass")
	}
	if _, held := state.Suites["901"]; held {
		t.Fatalf("the record holds the verdict App's suite: %+v", state.Suites)
	}
	if _, held := state.Suites["900"]; !held {
		t.Fatalf("the record lacks the head's own CI suite, so the read recorded no suite at all: %+v", state.Suites)
	}
	h.noSettlement(settlements, "after the one settlement")
}
