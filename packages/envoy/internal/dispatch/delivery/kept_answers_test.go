package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAReadKeepsNoAnswerThatItWouldWaitFor holds the write of a head open. What a read would store about its commit or its
// number needs a lock of that write, so the read gives up and leaves nothing, and the next one stores it.
func TestAReadKeepsNoAnswerThatItWouldWaitFor(t *testing.T) {
	t.Parallel()
	const repo, number, commit, merge, tries, bound = "acme/widgets", 88, "head-88", "merge-88", 5, 100 * time.Millisecond
	pool, ctx := deliveryTestPool(t)
	now := time.Now()
	for _, tc := range []struct {
		name, stored string
		keep         func() error
	}{
		{"whether the commit is on a branch", `select count(*) from branch_commits where sha = 'head-88'`,
			func() error { return recordBranchComparison(ctx, pool, repo, "main", commit, false, now) }},
		{"whether the commit holds a merge", `select count(*) from commit_holds where commit_sha = 'head-88'`,
			func() error { return keepCommitHolds(ctx, pool, repo, commit, merge, false, now) }},
		{"that the commit's pull requests are stored", `select count(*) from commit_pull_reads where sha = 'head-88'`,
			func() error { return RecordCommitPullAnswered(ctx, pool, repo, commit, now.Add(time.Hour), now, false) }},
		{"that a pull request was seen", `select count(*) from pull_request_items where number = 88`,
			func() error { return QueueObservedPullRequest(ctx, pool, repo, number) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := func() int {
				t.Helper()
				var rows int
				if err := pool.QueryRow(ctx, tc.stored).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			release := holdHeadWrite(t, ctx, pool, repo, number, commit)
			fastest := time.Hour
			for range tries {
				began := time.Now()
				if err := tc.keep(); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
					t.Fatalf("beside the open write of the head it answers %v, want a lock that is not free", err)
				}
				fastest = min(fastest, time.Since(began))
			}
			if fastest > bound {
				t.Errorf("the fastest of %d tries gave up after %s, want at most %s", tries, fastest, bound)
			}
			if rows := stored(); rows != 0 {
				t.Errorf("a read that gave up left %d rows, want none", rows)
			}
			release()
			if err := tc.keep(); err != nil {
				t.Fatalf("after the write of the head ended: %v", err)
			}
			if rows := stored(); rows != 1 {
				t.Errorf("the next read left %d rows, want 1", rows)
			}
		})
	}
	t.Run("control: without the limit it waits", func(t *testing.T) {
		defer holdHeadWrite(t, ctx, pool, repo, number, commit)()
		waiting, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		err := execDiscoveryWriteAsOwner(waiting, pool, store.OwnerStoresPullRequestHeads, recordBranchCommit, repo, "other", commit, false, now)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("beside the open write of the head it answers %v, want the end of its context", err)
		}
	})
}

// holdHeadWrite leaves the first write of a head open. The function that it returns takes the write back.
func holdHeadWrite(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, commit string) func() {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := LockPullRequestHead(ctx, tx, repo, number); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) values ($1, $2, $3, 'work', 'main', 'open')`,
		repo, number, commit); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
