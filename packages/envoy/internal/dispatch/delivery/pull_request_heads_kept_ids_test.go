package delivery

import (
	"strings"
	"testing"
	"time"
)

// An overtaken head write (upsertPullRequestHeadInTx sets preserveProviderIDs on it) keeps the ids,
// the author and the commit keys the row holds, also where the write names another repository id
// and pull request id than the row, which for a write that is not overtaken is a pull request of a
// recreated repository (upsertHeadRecreatedRepo: `not $30::boolean and ...`). The control is the
// same write not overtaken, which stores the new ids and author and clears the commit keys.
func TestAnOvertakenHeadWriteKeepsTheStoredIDs(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		overtaken bool
	}{
		{name: "overtaken", overtaken: true},
		{name: "not overtaken", overtaken: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at,
					pull_repository_id, pull_request_id, pull_request_author, commit_keys_head, commit_keys, commit_keys_version)
				values ('acme/widgets', 7, $1, 'feature', 'main', 'open', $2, 11, 701, 'alice', $1, '{ENG-1}', 3)`, head, at); err != nil {
				t.Fatalf("store the head row: %v", err)
			}
			later := at.Add(time.Minute)
			write := PullRequestHead{
				Repo: "acme/widgets", Number: 7, HeadSHA: head, HeadRef: "feature", BaseRef: "main", State: "open",
				EventAt: &later, FromEvent: true, PullRepositoryID: 12, PullRequestID: 702, PullRequestAuthor: "bob",
				preserveProviderIDs: tc.overtaken,
			}
			row, err := upsertHeadRow(ctx, pool, write, false)
			if err != nil || !row.applied {
				t.Fatalf("write the head: %+v, %v; want it applied", row, err)
			}
			var repositoryID, pullID int64
			var author string
			var keysKept bool
			if err := pool.QueryRow(ctx, `select pull_repository_id, pull_request_id, pull_request_author,
					commit_keys_head is not null and commit_keys is not null and commit_keys_version is not null
				from pull_request_heads where repo = 'acme/widgets' and number = 7`).Scan(&repositoryID, &pullID, &author, &keysKept); err != nil {
				t.Fatalf("read the head row: %v", err)
			}
			wantRepositoryID, wantPullID, wantAuthor, wantKept := int64(12), int64(702), "bob", false
			if tc.overtaken {
				wantRepositoryID, wantPullID, wantAuthor, wantKept = 11, 701, "alice", true
			}
			if repositoryID != wantRepositoryID || pullID != wantPullID || author != wantAuthor || keysKept != wantKept {
				t.Errorf("the row holds ids %d and %d, author %q and commit keys %t; want %d, %d, %q and %t",
					repositoryID, pullID, author, keysKept, wantRepositoryID, wantPullID, wantAuthor, wantKept)
			}
		})
	}
}

// A standing keep (keptRead.stands) keeps the attribution the row stands at only where the row holds
// no other pull request than the keep's: readStandingHead reads no row whose pull_request_id is
// another pull request's (anotherPullRequest), so a keep made for a pull request that has since been
// replaced keeps nothing of the new one's row. The row's own pull request, and a keep that names no
// id, read the row.
func TestAStandingKeepReadsNoRowOfAnotherPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
			attribution_source, attribution_complete, checked_at, attribution_rule, pull_repository_id, pull_request_id)
		values ('acme/widgets', 7, $1, 'feature', 'main', 'open', 'commit_message', true, now(), 17, 11, 701)`,
		strings.Repeat("a", 40)); err != nil {
		t.Fatalf("store the head row: %v", err)
	}
	for _, tc := range []struct {
		name    string
		pullID  int64
		wantRow bool
	}{
		{name: "the row's own pull request", pullID: 701, wantRow: true},
		{name: "a keep that names no id", pullID: 0, wantRow: true},
		{name: "another pull request", pullID: 702, wantRow: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			kept, err := readStandingHead(ctx, tx, "Acme/Widgets", 7, tc.pullID)
			if err != nil {
				t.Fatalf("read the standing head: %v", err)
			}
			if (kept != nil) != tc.wantRow {
				t.Fatalf("the standing keep read %+v, want a row: %t", kept, tc.wantRow)
			}
			if kept != nil && (!kept.stands || kept.source != "commit_message" || !kept.complete || kept.rule != 17 || kept.checkedAt == nil) {
				t.Errorf("the standing keep read %+v, want the row's source, completeness, rule 17 and check time", kept)
			}
		})
	}
}
