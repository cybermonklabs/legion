package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const gapCoverVersion = 20261228151437

// The CI intake's position watch locks its ci_event_positions row and then writes ci_event_gaps,
// and the receipt durable's watch locks its row and then deletes from ci_receipt_commits. The gap
// cover migration and its rollback take ci_event_positions before ci_event_gaps and
// ci_receipt_commits, so each waits for a watch that holds its position row, and the watch's write
// goes through and commits, upgrading and downgrading alike.
// The test lets the watch write only once PostgreSQL shows the step waiting for ci_event_positions
// behind the watch's own backend, so no other wait counts.
// Mutants: the gap table altered before the positions table in the up file (the watch's gap write
// and the migration deadlock; fails), dropped before it in the down file (the same), or the commit
// ledger dropped before the positions table in the down file (the receipt watch's delete and the
// rollback deadlock; fails).
func TestTheGapCoverMigrationWaitsForAPositionWatchWithoutDeadlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, gapCoverVersion-1)
	if _, err := store.Pool.Exec(ctx, `insert into ci_event_positions
			(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ('dispatch-ci-copies', 0, 1, 1, now(), now()), ('dispatch-ci-receipts', 0, 1, 1, now(), now())`); err != nil {
		t.Fatal(err)
	}
	const gapWrite = `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to) values (1, 2, 2, now(), now())`
	const ledgerDelete = `delete from ci_receipt_commits where stream_epoch <> 1 or seq <= 1`
	beside := func(step, durable, write string, run func() error) {
		t.Helper()
		watch, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = watch.Rollback(ctx) }()
		var pid int32
		if err := watch.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		if _, err := watch.Exec(ctx, `select 1 from ci_event_positions where durable = $1 and worker = 0 for update`, durable); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- run() }()
		testwait.UntilBeforeAnswer(t, "the "+step+" to wait for ci_event_positions behind the watch holding its row", "the "+step, done, func() (string, bool) {
			var waiting bool
			if err := store.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks w
				where w.locktype = 'relation' and not w.granted
					and w.database = (select oid from pg_database where datname = current_database())
					and w.relation = 'ci_event_positions'::regclass and $1 = any(pg_blocking_pids(w.pid)))`, pid).Scan(&waiting); err != nil {
				return "the lock read failed: " + err.Error(), false
			}
			return fmt.Sprintf("a wait for ci_event_positions behind the watch's backend %d: %t", pid, waiting), waiting
		})
		if _, err := watch.Exec(ctx, write); err != nil {
			t.Fatalf("the watch's write beside the %s: %v", step, err)
		}
		if err := watch.Commit(ctx); err != nil {
			t.Fatalf("commit the watch beside the %s: %v", step, err)
		}
		if err := testwait.Receive(t, "the "+step+" to end after the watch committed", done); err != nil {
			t.Fatalf("the %s beside the watch: %v", step, err)
		}
	}
	beside("upgrade", "dispatch-ci-copies", gapWrite, func() error { return store.MigrateThrough(ctx, gapCoverVersion) })
	down, err := migrationFiles.ReadFile("migrations/20261228151437_ci_lane_gap_cover.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, watch := range []struct{ name, durable, write string }{
		{"gap watch", "dispatch-ci-copies", gapWrite},
		{"receipt watch", "dispatch-ci-receipts", ledgerDelete},
	} {
		beside("downgrade beside the "+watch.name, watch.durable, watch.write, func() error {
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, string(down))
			return err
		})
	}
}

// O-3 (design §4.11, with the fixture of POLL ruling E): the evidence model's migration
// 20261230053321 alters ci_event_positions before ci_event_gaps, the order in which the CI intake's
// position watch takes them. (a) A watch that holds only its ci_event_positions row: the migration
// waits for ci_event_positions behind the watch's backend and holds no lock on ci_event_gaps that
// the watch's gap write would wait for; the watch then writes its first gap row and commits, and the
// migration completes. (b) A watch that has also written a gap row: the migration again waits for
// ci_event_positions, not for ci_event_gaps; the watch commits and the migration completes. Neither
// deadlocks. The test reads the waiting backend's own locks while it waits, so a reversed order fails
// here whichever way PostgreSQL then ends the cycle (40P01 in the watch or in the migration, or the
// migration's lock timeout).
// Red on the base: migrate through 20261230053321 fails at once (no such migration), before any wait.
// Mutant: the migration alters ci_event_gaps first. In (a) it holds AccessExclusiveLock on
// ci_event_gaps while it waits for ci_event_positions, and the watch's gap write deadlocks; in (b) it
// waits for ci_event_gaps.
func TestTheLaneEvidenceMigrationWaitsForAPositionWatchWithoutDeadlock(t *testing.T) {
	t.Parallel()
	const gapWrite = `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to) values (1, 2, 2, now(), now())`
	for _, tc := range []struct {
		name         string
		writtenFirst bool
	}{
		{"a watch holding only its position row", false},
		{"a watch that has written a gap row", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openMigratedTestStore(t, laneEvidencePredecessor)
			if _, err := database.Pool.Exec(ctx, `insert into ci_event_positions
					(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
				values ('dispatch-ci-copies', 0, 1, 1, now(), now())`); err != nil {
				t.Fatal(err)
			}
			watch, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = watch.Rollback(ctx) }()
			var pid int32
			if err := watch.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := watch.Exec(ctx, `select 1 from ci_event_positions where durable = 'dispatch-ci-copies' and worker = 0 for update`); err != nil {
				t.Fatal(err)
			}
			if tc.writtenFirst {
				if _, err := watch.Exec(ctx, gapWrite); err != nil {
					t.Fatalf("the watch's gap write before the migration: %v", err)
				}
			}
			done := make(chan error, 1)
			go func() { done <- database.MigrateThrough(ctx, laneEvidenceVersion) }()
			type migrationWait struct{ relation, gapLocks, readErr string }
			seen := testwait.UntilBeforeAnswer(t, "the migration to wait for a lock behind the watch's backend", "the migration", done, func() (migrationWait, bool) {
				var w migrationWait
				if err := database.Pool.QueryRow(ctx, `with waiter as (
						select l.pid, l.relation from pg_locks l
						where l.locktype = 'relation' and not l.granted
							and l.database = (select oid from pg_database where datname = current_database())
							and $1 = any(pg_blocking_pids(l.pid))
						limit 1)
					select coalesce((select relation::regclass::text from waiter), ''),
						coalesce((select string_agg(g.mode, ', ' order by g.mode) from pg_locks g join waiter on g.pid = waiter.pid
							where g.granted and g.locktype = 'relation'
								and g.database = (select oid from pg_database where datname = current_database())
								and g.relation = 'ci_event_gaps'::regclass
								and g.mode in ('ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock')), '')`,
					pid).Scan(&w.relation, &w.gapLocks); err != nil {
					w.readErr = "the lock read failed: " + err.Error()
					return w, false
				}
				return w, w.relation != ""
			})
			if seen.relation != "ci_event_positions" {
				t.Errorf("the migration waits behind the watch's backend %d for %s, want ci_event_positions, the table the watch took first", pid, seen.relation)
			}
			if seen.gapLocks != "" {
				t.Errorf("while it waits behind the watch the migration holds %s on ci_event_gaps, which the watch's gap write waits for", seen.gapLocks)
			}
			if !tc.writtenFirst {
				if _, err := watch.Exec(ctx, gapWrite); err != nil {
					t.Errorf("the watch's first gap write beside the waiting migration: %v", err)
				}
			}
			if err := watch.Commit(ctx); err != nil {
				t.Errorf("commit the watch beside the migration: %v", err)
			}
			if err := testwait.Receive(t, "the migration to end after the watch committed", done); err != nil {
				t.Fatalf("the migration beside the watch: %v", err)
			}
			var prior bool
			if err := database.Pool.QueryRow(ctx, `select reason is null and not durable_proved from ci_event_gaps where first_seq = 2`).Scan(&prior); err != nil {
				t.Fatalf("read the watch's gap row after the migration: %v", err)
			}
			if !prior {
				t.Error("the watch's gap row, written before the migration, reads a reason or a durable proof after it")
			}
		})
	}
}
