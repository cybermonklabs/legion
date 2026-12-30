package cireconcile

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// TestACIReconcileCompletesAnInstalledParentsPartialRecordUnderItsKey: an installed parent's pull
// request, whose row is keyed under the parent with the fork as head_repo and no read_via, asks a
// whole read at its head while the parent's record there is incomplete (RunsWhole false) and the
// fork's is whole. The pass lists the parent's check runs at the head with the parent's token,
// writes the parent's record under the row's key, clears the request, and lists none of the fork's
// check runs there, as main's worker read the parent's pull request under its key (review round 5,
// finding 3). TestACIReconcileAnswersAnInstalledParentsWholeReadFromItsFork stays the control: a
// row whose CI repair names the fork alone at its head (ci_fork_repair only_fork) is read from the fork.
//
// Mutant: the pass answers every whole read of a row whose head is another repository's from that
// repository (M-ParentPartialRecordReadUnderItsKey).
func TestACIReconcileCompletesAnInstalledParentsPartialRecordUnderItsKey(t *testing.T) {
	t.Parallel()
	testInstalledParentsPartialRecord(t, true)
}

func TestACIReconcileLegacyWholeReadWithBothRecordsPartialUsesTheParent(t *testing.T) {
	t.Parallel()
	testInstalledParentsPartialRecord(t, false)
}

func testInstalledParentsPartialRecord(t *testing.T, forkWhole bool) {
	t.Helper()
	h := newHarness(t, verdictAppID)
	const parentOwner, parentName, parentID = "acme-upstream", "widgets", 4343
	const parent = parentOwner + "/" + parentName
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.github.setRepository(parent, parent, parentID)
	pull := fakePull{number: 22420, sha: fmt.Sprintf("%040x", 22420)}
	h.seedHead(parent, pull.number, pull.sha, "open", h.databaseTime(time.Hour))
	h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4 where repo = $1 and number = $2`, parent, pull.number, gitHubRepository, repositoryID)
	h.putRecordAt(parentOwner, parentName, pull, cistore.State{})
	h.putRecordAt(gitHubOwner, gitHubName, pull, cistore.State{RunsWhole: forkWhole})
	h.github.setCheckRuns(parent, pull.sha, atHead(parent, pull.sha, checkRun(3, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
	h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(4, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
	h.issueInRepository(parent, pull.number)
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(pull.number), SHA: pull.sha}}); err != nil {
		t.Fatalf("ask a whole read of %s#%d: %v", parent, pull.number, err)
	}
	from := h.github.count()

	h.pass()

	if listed := h.github.sincePath(from, "/repos/"+parent+"/commits/"+pull.sha+"/check-runs"); len(listed) != 1 {
		t.Errorf("the pass listed the parent's check runs at %s#%d's head %d times, want once", parent, pull.number, len(listed))
	}
	if listed := h.github.sincePath(from, "/repos/"+gitHubRepository+"/commits/"+pull.sha+"/check-runs"); len(listed) != 0 {
		t.Errorf("the pass listed the fork's check runs at %s#%d's head %d times, want none for the legacy parent request", parent, pull.number, len(listed))
	}
	if record := h.stateAt(parent, pull.number, pull.sha); record == nil || record.Checks["ci"].CheckRunID != 3 {
		t.Errorf("the parent's record of #%d at %.7s is %+v, want the parent's run 3 of ci", pull.number, pull.sha, record)
	}
	if record := h.stateAt(gitHubRepository, pull.number, pull.sha); record == nil || record.RunsWhole != forkWhole || len(record.Checks) != 0 {
		t.Errorf("the fork's record after a legacy whole read is %+v, want whole=%t and no checks", record, forkWhole)
	}
	var sha *string
	if err := h.pool.QueryRow(h.ctx, `select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`, parent, pull.number).Scan(&sha); err != nil {
		t.Fatalf("read the whole-read request of %s#%d: %v", parent, pull.number, err)
	}
	if sha != nil {
		t.Errorf("after the parent's whole read %s#%d's request names %.7s, want it cleared", parent, pull.number, *sha)
	}
}

// TestACIReconcileCompletesAnInstalledParentsRecordMissingSuiteFactsUnderItsKey: the same row,
// whose parent record holds a whole run list (RunsWhole true) but not the suite facts of the run
// it holds, is read under the row's key too: a settler asks the repair for the missing facts, and
// only the parent's own read brings them. Reading the fork instead writes the fork's record and
// clears the request, leaving the parent's check without its facts (review round 6, blocker 1).
//
// Mutant: the read under the row's key asks for a run list alone, not for its facts
// (M-ParentWholeListMissingFacts).
func TestACIReconcileCompletesAnInstalledParentsRecordMissingSuiteFactsUnderItsKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	const parentOwner, parentName, parentID = "acme-upstream", "widgets", 4343
	const parent = parentOwner + "/" + parentName
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.github.setRepository(parent, parent, parentID)
	pull := fakePull{number: 22421, sha: fmt.Sprintf("%040x", 22421)}
	h.seedHead(parent, pull.number, pull.sha, "open", h.databaseTime(time.Hour))
	h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4 where repo = $1 and number = $2`, parent, pull.number, gitHubRepository, repositoryID)
	run := cistore.Check{Name: "ci", AppID: strconv.Itoa(githubActionsApp), SuiteID: "500", Status: "completed", Conclusion: "success"}
	run.CheckRunID = 5
	h.putRecordAt(parentOwner, parentName, pull, cistore.State{RunsWhole: true, Checks: map[string]cistore.Check{"ci": run}})
	h.putRecordAt(gitHubOwner, gitHubName, pull, cistore.State{RunsWhole: true})
	h.github.setCheckRuns(parent, pull.sha, atHead(parent, pull.sha, checkRun(5, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
	h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(6, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
	h.issueInRepository(parent, pull.number)
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(pull.number), SHA: pull.sha}}); err != nil {
		t.Fatalf("ask a whole read of %s#%d: %v", parent, pull.number, err)
	}
	from := h.github.count()

	h.pass()

	if listed := h.github.sincePath(from, "/repos/"+parent+"/commits/"+pull.sha+"/check-runs"); len(listed) != 1 {
		t.Errorf("the pass listed the parent's check runs at %s#%d's head %d times, want once", parent, pull.number, len(listed))
	}
	if listed := h.github.sincePath(from, "/repos/"+gitHubRepository+"/commits/"+pull.sha+"/check-runs"); len(listed) != 0 {
		t.Errorf("the pass listed the fork's check runs at %s#%d's head %d times, want none: the facts the check lacks are the parent's", parent, pull.number, len(listed))
	}
}
