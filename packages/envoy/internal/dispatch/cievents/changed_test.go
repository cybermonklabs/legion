package cievents

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// Applied.Changed says a reader's view of the record changed, so the settler reads the head again.
// A suite's runs listing that places a held run in an attempt, with its state unchanged, changes
// Head.Placed and so whether the suite is short (Suite.Short): it is a change. Mutant: the listed
// attempt left out of what a run's row serves (Changed false; fails).
func TestAListingThatPlacesAHeldRunReportsAChange(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	sha := strings.Repeat("c", 40)
	run := testRun{id: 4101, suite: 4100, sha: sha, repo: testRepo}
	body := recorded(t, "completed", run, nil)
	applyEach(t, pool, delivery(t, body, 1))
	answer := readAnswer(run, restAnswer(t, body), 1, at(2))
	answer.Need, answer.Reason, answer.Attempt = "3", contracts.RepairOverdue, 2
	if applied := applyEach(t, pool, repairOf(t, answer, 2)); !applied.Changed {
		t.Fatalf("the listing that placed run %d in attempt 2 applied %+v, want a change", run.id, applied)
	}
	if row, held := stored(t, pool, run.id); !held || row.ListedAttempt == nil || *row.ListedAttempt != 2 {
		t.Fatalf("run %d held %t, listed_attempt %v; want held, 2", run.id, held, row.ListedAttempt)
	}
}

// An attempt that GitHub answers 404 to its own read is gone, which the reader serves: it is a
// change. Mutant: gone left out of what an attempt's row serves (Changed false; fails).
func TestAnAttemptGitHubNoLongerHasReportsAChange(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("d", 40)
	applyEach(t, pool, newTestAttempt(9301, 1, 8301, sha, stamp(10)).delivery(t, seq.take()))
	gone := repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubWorkflowRun, Repo: testRepo, ObjectID: 9301, Attempt: 1, Need: "8", HeadSHA: sha,
		Reason: contracts.RepairOverdue, BoundaryEpoch: testEpoch, ReadAt: stamp(60), Status: 404, Phase: contracts.RepairPhaseObject,
	}, seq.take())
	if applied := applyEach(t, pool, gone); !applied.Changed {
		t.Fatalf("the 404 to attempt 1 of run 9301 applied %+v, want a change", applied)
	}
}
