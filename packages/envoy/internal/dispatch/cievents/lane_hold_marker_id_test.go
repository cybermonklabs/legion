package cievents

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A body-omitted marker keeps GitHub's id of the repository it carries, so the row it writes names
// the repository by id, and its batch takes the hold lock keyed by that id: a check-run marker and
// a check-suite marker of objects the record lacks store rows with the repository id the markers
// carry.
//
// Mutant (fails): a marker decoded without its repository id (both rows hold 0).
func TestAMarkerKeepsTheRepositoryIDItCarries(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(1601)
	applyEach(t, pool,
		markerOf(t, recorded(t, "completed", run, nil), 10),
		markerOfKind(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{
			"action": "completed", "check_suite": newTestSuite(1602, run.sha, 1, time.Now()).object(t), "repository": testRepository("main"),
		}), 11))
	if got := mustStored(t, pool, run.id).RepositoryID; got != testRepoID {
		t.Errorf("the check-run marker's row holds the repository id %d, want %d", got, testRepoID)
	}
	if got := rowText(t, pool, `select repository_id::text from ci_check_suites where check_suite_id = 1602`); got != "1296269" {
		t.Errorf("the suite marker's row holds the repository id %s, want %d", got, testRepoID)
	}
}
