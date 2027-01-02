package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StoreHeadRepository gives the row of a pull request the repository of its branch, "" for a deleted one,
// as GitHub's answer for the commit and the event that the row holds.
func StoreHeadRepository(t testing.TB, pool *store.Pool, repo string, number int, headRepository string) {
	t.Helper()
	storeOnHead(t, pool, repo, number, headRepository, `update pull_request_heads set verified_head_repository = $3,
		verified_repository_head_sha = head_sha, verified_repository_event_at = event_at,
		verified_repository_pull_repository_id = pull_repository_id, verified_repository_pull_request_id = pull_request_id
		where repo = $1 and number = $2`)
}

// StoreNamedIssue gives the row of a pull request the issue that its text names, "" for none, at the
// commit and the event that the row holds.
func StoreNamedIssue(t testing.TB, pool *store.Pool, repo string, number int, issue string) {
	t.Helper()
	storeOnHead(t, pool, repo, number, issue, `update pull_request_heads set named_issue_key = $3,
		named_issue_head_sha = head_sha, named_issue_event_at = event_at where repo = $1 and number = $2`)
}

func storeOnHead(t testing.TB, pool *store.Pool, repo string, number int, value, statement string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), statement, repo, number, value)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store %q on the row of %s#%d: %d rows, %v", value, repo, number, tag.RowsAffected(), err)
	}
}
