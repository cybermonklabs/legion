package cievents

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A writer that fills the commit of a stored row the record holds with none takes the hold locks of
// the head the row then names: the stored row's name with the commit the writer brings. The record
// holds suite 9801 under the repository's old name with no commit and no repository id, and no
// check run names that name; while another transaction holds the lock of the old name and commit
// A, as HoldHead of the old name takes it, the batch of a delivery of 9801 at A under the
// repository's new name waits, and leaves the row with no commit; once the lock is let go, it fills
// the row's commit, so the row names A under the old name.
//
// Mutant (fails): the stored row's head locked only where the row names a commit (the batch fills
// the commit at once).
func TestAWriterThatFillsAStoredRowsCommitTakesTheLockOfTheRowsName(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	a := headSHA(111)
	const oldName, newName = "octo-org/octo-old", "octo-org/octo-new"
	seedSuite(t, pool, 9801, oldName, 0, "")
	live := rawOf(t, deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{
		"action": "completed", "check_suite": newTestSuite(9801, a, 1, time.Now()).object(t),
		"repository": map[string]any{"id": testRepoID, "full_name": newName, "name": "octo-new", "default_branch": "main"},
	}), 10))
	head := func() string {
		return rowText(t, pool, `select repo || '@' || head_sha from ci_check_suites where check_suite_id = 9801`)
	}
	err := applyWhileHeadHeld(t, pool, oldName, a, live, func() {
		if got := head(); got != oldName+"@" {
			t.Errorf("while another transaction holds the old name's lock at A, suite 9801 names %s, want %s@ as it was", got, oldName)
		}
	})
	if err != nil {
		t.Fatalf("the batch: %v", err)
	}
	if got, want := head(), oldName+"@"+a; got != want {
		t.Errorf("after the batch suite 9801 names %s, want %s", got, want)
	}
}
