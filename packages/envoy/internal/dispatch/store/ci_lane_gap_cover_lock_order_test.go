package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const gapCoverVersion = 20261225054513

// The CI intake's position watch locks its ci_event_positions row and then writes ci_event_gaps.
// The gap cover migration and its rollback take ci_event_positions before ci_event_gaps, so each
// waits for a watch that holds the position row, and the watch's write of a gap row goes through
// and commits, upgrading and downgrading alike.
// Mutants: the gap table altered before the positions table in the up file (the watch's gap write
// and the migration deadlock; fails), or dropped before it in the down file (the same).
func TestTheGapCoverMigrationWaitsForAPositionWatchWithoutDeadlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, gapCoverVersion-1)
	if _, err := store.Pool.Exec(ctx, `insert into ci_event_positions
			(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ('dispatch-ci-copies', 0, 1, 1, now(), now())`); err != nil {
		t.Fatal(err)
	}
	beside := func(step string, run func() error) {
		t.Helper()
		watch, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = watch.Rollback(ctx) }()
		var pid int
		if err := watch.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		if _, err := watch.Exec(ctx, `select 1 from ci_event_positions where durable = 'dispatch-ci-copies' and worker = 0 for update`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- run() }()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var waiting bool
			if err := store.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks w join pg_locks h
				on h.locktype = w.locktype and h.relation is not distinct from w.relation and h.granted
				where not w.granted and w.pid <> $1 and h.pid = $1)`, pid).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("%s finished (%v) before it waited for the watch holding the position row", step, err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s did not wait for the watch holding the position row within 30s", step)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := watch.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
			values (1, 2, 2, now(), now())`); err != nil {
			t.Fatalf("the watch's gap write beside the %s: %v", step, err)
		}
		if err := watch.Commit(ctx); err != nil {
			t.Fatalf("commit the watch beside the %s: %v", step, err)
		}
		if err := <-done; err != nil {
			t.Fatalf("the %s beside the watch: %v", step, err)
		}
	}
	beside("upgrade", func() error { return store.MigrateThrough(ctx, gapCoverVersion) })
	down, err := migrationFiles.ReadFile("migrations/20261225054513_ci_lane_gap_cover.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	beside("downgrade", func() error {
		return pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, string(down))
			return err
		})
	})
}
