package store

import (
	"context"
	"testing"
	"time"
)

// TestTwoWritersAdvanceAProjectRevisionTwice races two transactions through
// delivery_rank_advance_project on one project, the second sent while the first holds its write
// open, from no row and from a row at revision 1. The second must wait for the first and then
// advance what the first committed, so the revision ends 2 above where it started: a decision
// read between the two writes is stale after the second. A helper that read the revision and
// wrote it back plus one would leave it 1 above.
func TestTwoWritersAdvanceAProjectRevisionTwice(t *testing.T) {
	t.Parallel()
	for _, start := range []int64{0, 1} {
		db := openTestStore(t)
		ctx := context.Background()
		if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('RACE', 'Race', 'alice')`); err != nil {
			t.Fatal(err)
		}
		if start > 0 {
			if _, err := db.Pool.Exec(ctx, `select delivery_rank_advance_project('RACE')`); err != nil {
				t.Fatal(err)
			}
		}
		first, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer first.Rollback(context.WithoutCancel(ctx))
		if _, err := first.Exec(ctx, `select delivery_rank_advance_project('RACE')`); err != nil {
			t.Fatal(err)
		}
		second, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer second.Rollback(context.WithoutCancel(ctx))
		var pid int32
		if err := second.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := second.Exec(ctx, `select delivery_rank_advance_project('RACE')`)
			done <- err
		}()
		// The second writer must be waiting on the first before the first commits, else the two
		// ran one after the other and the test proves nothing.
		for deadline := time.Now().Add(30 * time.Second); ; {
			var waits bool
			if err := db.Pool.QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waits); err != nil {
				t.Fatal(err)
			}
			if waits {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("from revision %d the second writer never waited on the first", start)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := first.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("the second writer: %v", err)
		}
		if err := second.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var revision int64
		if err := db.Pool.QueryRow(ctx, `select `+ProjectRankRevisionOf("'RACE'")).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		if revision != start+2 {
			t.Errorf("two racing writers from revision %d left %d, want %d", start, revision, start+2)
		}
	}
}
