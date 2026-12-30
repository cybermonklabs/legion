package cievents

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A batch that creates an object's row under one name with no commit and then fills its commit
// from a later message under another name takes the hold locks of the head the row then names: the
// first name with the later commit. The record lacks suite 9821; one batch holds a 404 to its read
// under the repository's old name that names no commit, which stores a stub under the old name, and
// then a delivery of 9821 at A under the repository's new name, which fills the stub's commit and
// keeps its name. While another transaction holds the lock of the old name and A, as HoldHead of
// the old name takes it, the batch waits and the record holds no row of 9821; once the lock is let
// go, the row names A under the old name.
//
// Mutant (fails): the heads of a batch paired only within each message (the batch writes at once).
func TestABatchThatCreatesAStubAndFillsItsCommitLocksTheStubsName(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	a := headSHA(151)
	const oldName, newName = "octo-org/octo-old", "octo-org/octo-new"
	headless := rawOf(t, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckSuite, Repo: oldName, ObjectID: 9821, Need: "4", Reason: contracts.RepairUnresolved,
		Boundary: 1, BoundaryEpoch: testEpoch, ReadAt: time.Now(), Status: 404, Phase: contracts.RepairPhaseObject,
	}, 10))
	live := rawOf(t, deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{
		"action": "completed", "check_suite": newTestSuite(9821, a, 1, time.Now()).object(t),
		"repository": map[string]any{"id": testRepoID, "full_name": newName, "name": "octo-new", "default_branch": "main"},
	}), 11))
	rows := func() string {
		return rowText(t, pool, `select count(*)::text from ci_check_suites where check_suite_id = 9821`)
	}
	err := applyBatchWhileHeld(t, pool, headKeyLock, []any{oldName, a}, []Raw{headless, live}, func() {
		if got := rows(); got != "0" {
			t.Errorf("while another transaction holds the old name's lock at A, the record holds %s rows of suite 9821, want none", got)
		}
	})
	if err != nil {
		t.Fatalf("the batch: %v", err)
	}
	if got, want := rowText(t, pool, `select repo || '@' || head_sha from ci_check_suites where check_suite_id = 9821`), oldName+"@"+a; got != want {
		t.Errorf("after the batch suite 9821 names %s, want %s", got, want)
	}
}
