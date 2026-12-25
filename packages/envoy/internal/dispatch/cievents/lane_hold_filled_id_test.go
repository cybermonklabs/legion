package cievents

import (
	"testing"
)

// A writer that fills the repository id of a stored row takes the hold lock keyed by that id at the
// row's commit. The record holds run 1801 at A under the repository's old name with no repository
// id, and no check run gives the old name an id; a body-omitted marker of the run under the
// repository's new name, naming no commit, carries the repository's id, which its apply fills into
// the row. While another transaction holds only the lock of that id at A, as HoldHead under another
// name of the repository takes it, the marker's batch waits and leaves the row as it was; once the
// lock is let go, the row holds the id.
//
// Mutant (fails): a message's repository id paired only with the commit the message names (the
// batch fills the id at once).
func TestAWriterThatFillsAStoredRowsRepositoryIDTakesThatIDsLockAtTheRowsCommit(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	a := headSHA(152)
	const oldName, newName = "octo-org/octo-old", "octo-org/octo-new"
	if _, err := pool.Exec(t.Context(), `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name,
		app_id, app_slug, check_suite_id, status, conclusion, html_url, first_stored_at, first_delivery_at,
		last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (1801, 0, $1, $2, 'build', $3, $4, 9881, 'completed', 'success', 'https://github.com/octo-org/octo-old/runs/1',
		$5, $5, $5, $5, 1, $6, 'seeded')`, oldName, a, testApp, testAppSlug, at(1), testEpoch); err != nil {
		t.Fatal(err)
	}
	marker := rawOf(t, markerOf(t, recorded(t, "completed", testRun{id: 1801, suite: 9881, sha: a, repo: newName},
		func(_, checkRun map[string]any) { checkRun["head_sha"] = "" }), 10))
	row := func() string {
		return rowText(t, pool, `select row_to_json(r)::text from ci_check_runs r where check_run_id = 1801`)
	}
	before := row()
	idKeyLock := `select pg_advisory_xact_lock(hashtext('ci_lane_head_holds'), hashtext('id:' || $1::bigint || '@' || $2))`
	err := applyBatchWhileHeld(t, pool, idKeyLock, []any{int64(testRepoID), a}, []Raw{marker}, func() {
		if got := row(); got != before {
			t.Errorf("while another transaction holds the repository id's lock at A, run 1801 changed:\n%s\nwant\n%s", got, before)
		}
	})
	if err != nil {
		t.Fatalf("the batch: %v", err)
	}
	if got := rowText(t, pool, `select repository_id::text || '@' || head_sha from ci_check_runs where check_run_id = 1801`); got != "1296269@"+a {
		t.Errorf("after the batch run 1801 holds %s, want the repository id at %s", got, a)
	}
}
