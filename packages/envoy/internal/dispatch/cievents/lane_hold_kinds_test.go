package cievents

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A head's hold by its checks and its hold by its statuses alone are kept apart, so neither masks
// nor pins the other. H is held by its statuses alone after a read cut its status list; a later
// read holds H before its first answer, a check run, publishes that run and stops: the check
// selection's view of H (Head.Checks) reads H held, by words that name no fact made before the
// activation as the only cause. C is held by its checks after a read stopped before it read them
// whole; a later read holds C before its first answer, reads every check list and cuts C's status
// list: C reads held by its statuses alone, a hold the check selection's view leaves out.
//
// Mutants (each fails): one hold per head whose first writer keeps its kind (H reads held by its
// statuses alone, so the selection takes the stopped read's checks as whole; C stays held by its
// checks); the head hold worded as a fact made before the activation alone.
func TestAHeadsCheckHoldAndItsStatusHoldAreKeptApart(t *testing.T) {
	pool, _ := bareTestPool(t)
	activateBackfilled(t, pool, 1, "first", 1)
	late := latestActivation(t, pool).Add(time.Hour)
	reading := func(sha, run string) string { return "backfill:reading:" + testRepo + ":" + sha + ":" + run }
	cut := func(sha, run string) string { return "backfill:status_list:" + testRepo + ":" + sha + ":" + run }
	hold := func(sha, kind, cause, replaces string) {
		t.Helper()
		if err := HoldHead(t.Context(), pool, 1, testRepo, sha, kind, cause, replaces); err != nil {
			t.Fatalf("hold %.12s by %s (%s): %v", sha, kind, cause, err)
		}
	}
	byChecks := Gap{Reason: GapHeadBeforeActivation}
	byStatuses := Gap{Reason: GapHeadBeforeActivation, FromStatus: true}

	h := headSHA(80)
	hold(h, contracts.GithubStatusKind, cut(h, "1"), reading(h, "1"))
	if got := laneHead(t, pool, h).Missing; !slices.Contains(got, byStatuses) {
		t.Fatalf("after the cut list H reads %+v, want %+v: the hold the instrument reads", got, byStatuses)
	}
	hold(h, contracts.GithubCheckRun, reading(h, "2"), "")
	applyEach(t, pool, runAt(t, testRun{id: 810, suite: 8100, sha: h, repo: testRepo}, late, late, 2))
	head := laneHead(t, pool, h)
	if got := head.Checks().Missing; !slices.Contains(got, byChecks) {
		t.Errorf("after a read held H before its check run and stopped, the check selection's view of H reads %+v, want %+v: its checks may be unread",
			got, byChecks)
	}
	const words = "the head held a fact made before the CI lane's latest activation, or a backfill read did not read it whole, " +
		"so a delivery of it may be missing, and no complete backfill read since has covered it"
	input, _ := SelectionInput(Head{Known: true, Missing: []Gap{byChecks}}, DispatchChecks{})
	if reason, touched := input.Unread("build", testApp); !touched || reason != words {
		t.Errorf("a head held by its checks reads build touched %t for %q, want %q", touched, reason, words)
	}

	c := headSHA(81)
	hold(c, contracts.GithubCheckRun, reading(c, "1"), "")
	if got := laneHead(t, pool, c).Checks().Missing; !slices.Contains(got, byChecks) {
		t.Fatalf("after a read stopped before C's checks, the check selection's view of C reads %+v, want %+v", got, byChecks)
	}
	hold(c, contracts.GithubCheckRun, reading(c, "2"), "")
	hold(c, contracts.GithubStatusKind, cut(c, "2"), reading(c, "2"))
	head = laneHead(t, pool, c)
	if !slices.Contains(head.Missing, byStatuses) || slices.Contains(head.Missing, byChecks) {
		t.Errorf("after a later read read C's checks whole and cut its status list, C reads %+v, want %+v alone of its holds",
			head.Missing, byStatuses)
	}
	if got := head.Checks().Missing; slices.ContainsFunc(got, func(gap Gap) bool { return gap.Reason == GapHeadBeforeActivation }) {
		t.Errorf("after a later read read C's checks whole and cut its status list, the check selection's view of C reads %+v, want no hold", got)
	}
}
