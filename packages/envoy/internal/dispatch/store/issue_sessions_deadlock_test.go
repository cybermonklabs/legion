package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedProjectAndIssues(t *testing.T, ctx context.Context, db *store.Store, project string, issues ...string) {
	t.Helper()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	for i, key := range issues {
		if _, err := db.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, $3, $1, '{"kind":"user","id":"alice"}', $4)
		`, key, project, i+1, fmt.Sprintf("r%04d", i+1)); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
	}
}

func insertSessionEventRaw(t *testing.T, ctx context.Context, exec interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, issueKey string, seq int, sessionID string, at time.Time) {
	t.Helper()
	actor := fmt.Sprintf(`{"kind":"session","id":%q}`, sessionID)
	if _, err := exec.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)
	`, issueKey, seq, actor, at); err != nil {
		t.Fatalf("insert raw event (%s, %d, %s): %v", issueKey, seq, sessionID, err)
	}
}

func syncIssueLastSeq(t *testing.T, ctx context.Context, db *store.Store, issueKey string) {
	t.Helper()
	if _, err := db.Pool.Exec(ctx, `
		update issues
		   set last_seq = coalesce((select max(seq) from events where issue_key = $1), 0)
		 where key = $1
	`, issueKey); err != nil {
		t.Fatalf("sync last_seq for %s: %v", issueKey, err)
	}
}

func appendSessionEvent(ctx context.Context, broker *events.Broker, tx pgx.Tx, issueKey, sessionID string) (model.Event, error) {
	ik := issueKey
	return broker.Append(ctx, tx, model.Event{
		IssueKey: &ik,
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "session", ID: sessionID},
		Payload:  map[string]any{},
	})
}

type issueSessionKey struct {
	issue   string
	session string
}

// readIssueSessions reads every row of issue_sessions into a map keyed by (issue_key, session_id).
func readIssueSessions(t *testing.T, ctx context.Context, s *store.Store) map[issueSessionKey]time.Time {
	t.Helper()
	return readPairs(t, ctx, s, `select issue_key, session_id, first_at from issue_sessions`)
}

// readMainIssueSessions reads main's group-by answer directly from events under legion's
// `sessionWrote` predicate (legion.sessionWrote).
func readMainIssueSessions(t *testing.T, ctx context.Context, s *store.Store) map[issueSessionKey]time.Time {
	t.Helper()
	return readPairs(t, ctx, s, `
		select issue_key, actor->>'id', min(created_at)
		  from events
		 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
		 group by 1, 2
	`)
}

// readPairs reads the (issue_key, session_id, first_at) rows query answers into a map keyed by
// (issue_key, session_id).
func readPairs(t *testing.T, ctx context.Context, s *store.Store, query string) map[issueSessionKey]time.Time {
	t.Helper()
	rows, err := s.Pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("read (issue_key, session_id, first_at) pairs: %v\n%s", err, query)
	}
	defer rows.Close()
	pairs := map[issueSessionKey]time.Time{}
	for rows.Next() {
		var key issueSessionKey
		var firstAt time.Time
		if err := rows.Scan(&key.issue, &key.session, &firstAt); err != nil {
			t.Fatalf("scan a (issue_key, session_id, first_at) pair: %v\n%s", err, query)
		}
		pairs[key] = firstAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate (issue_key, session_id, first_at) pairs: %v\n%s", err, query)
	}
	return pairs
}

func requireSameIssueSessions(t *testing.T, what string, got, want map[issueSessionKey]time.Time) {
	t.Helper()
	if ok, diff := sameIssueSessions(got, want); !ok {
		t.Fatalf("%s: %s", what, diff)
	}
}

// sameIssueSessions reports whether got and want hold the exact same (issue_key, session_id)
// pairs and first_at instants, and describes the first difference when they do not.
func sameIssueSessions(got, want map[issueSessionKey]time.Time) (bool, string) {
	if len(got) != len(want) {
		return false, fmt.Sprintf("got %d pairs %v, want %d pairs %v", len(got), got, len(want), want)
	}
	for k, wantAt := range want {
		gotAt, ok := got[k]
		if !ok {
			return false, fmt.Sprintf("missing pair %+v (want %s)", k, wantAt)
		}
		if !gotAt.Equal(wantAt) {
			return false, fmt.Sprintf("pair %+v first_at = %s, want %s", k, gotAt, wantAt)
		}
	}
	return true, ""
}

// TestAnEventUpdateAndAnAppendOfItsPairKeepMainsFirstTime verifies the six concurrent pair-write
// cases against recompute_issue_session and events_issue_sessions_inserted/updated/deleted,
// checking issue_sessions against main's group by once both writes have committed. Cases with an
// insert run both through events.Broker.Append and as a bare INSERT INTO events. Cases (iv) and
// (v) write their events before the trigger migration, so the pair they write has no row in
// issue_sessions when the concurrent writes start.
//
// Negative controls (each in its own database, paused deterministically with an advisory lock):
//   - an update function with no row lock pausing between read and write leaves 12:00 in (i);
//   - a recompute that locks only an existing row (guard where none) leaves 09:00 in (iv);
//   - a two-statement recompute (`on conflict do nothing`, pause on target pair, then
//     `select ... for update`) leaves no row in (vi) where main gives 11:00.
func TestAnEventUpdateAndAnAppendOfItsPairKeepMainsFirstTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	t0900 := base
	t1000 := base.Add(1 * time.Hour)
	t1100 := base.Add(2 * time.Hour)
	t1130 := base.Add(2*time.Hour + 30*time.Minute)
	t1200 := base.Add(3 * time.Hour)

	pair := issueSessionKey{issue: "CONC-1", session: "ses_1"}

	// Case (i): an existing pair's only event moves from 11:00 to 12:00 while an 11:30 event of
	// the pair is inserted -> 11:30.
	for _, viaBroker := range []bool{false, true} {
		mode := "bare_insert"
		if viaBroker {
			mode = "broker_append"
		}
		t.Run("case_i_update_moves_later_while_insert_adds_middle/"+mode, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
			seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")

			var oldAt, newAt, wantInsertAt time.Time
			if viaBroker {
				var dbNow time.Time
				if err := db.Pool.QueryRow(ctx, `select now()`).Scan(&dbNow); err != nil {
					t.Fatalf("read db now: %v", err)
				}
				// Anchor around DB now() so Broker.Append's default now() lands strictly between
				// oldAt (like 11:00) and newAt (like 12:00).
				oldAt = dbNow.Add(-30 * time.Minute).UTC().Truncate(time.Microsecond)
				newAt = dbNow.Add(30 * time.Minute).UTC().Truncate(time.Microsecond)
			} else {
				oldAt = t1100
				newAt = t1200
				wantInsertAt = t1130
			}
			insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", oldAt)
			syncIssueLastSeq(t, ctx, db, "CONC-1")

			tx1, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx1: %v", err)
			}
			defer tx1.Rollback(context.Background())
			if _, err := tx1.Exec(ctx, `set constraints events_issue_sessions_updated immediate`); err != nil {
				t.Fatalf("tx1 set constraints immediate: %v", err)
			}
			if _, err := tx1.Exec(ctx, `update events set created_at = $1 where issue_key = 'CONC-1' and seq = 1`, newAt); err != nil {
				t.Fatalf("tx1 update: %v", err)
			}

			tx2, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx2: %v", err)
			}
			defer tx2.Rollback(context.Background())
			if _, err := tx2.Exec(ctx, `set constraints events_issue_sessions_inserted immediate`); err != nil {
				t.Fatalf("tx2 set constraints immediate: %v", err)
			}

			broker := events.NewBroker()
			tx2Done := make(chan error, 1)
			var wg sync.WaitGroup
			wg.Go(func() {
				if viaBroker {
					ev, err := appendSessionEvent(ctx, broker, tx2, "CONC-1", "ses_1")
					if err == nil {
						wantInsertAt = ev.CreatedAt
					}
					tx2Done <- err
					return
				}
				_, err := tx2.Exec(ctx, `
					insert into events (issue_key, seq, type, actor, payload, notify, created_at)
					values ('CONC-1', 2, 'comment.created', '{"kind":"session","id":"ses_1"}'::jsonb, '{}', false, $1)
				`, t1130)
				tx2Done <- err
			})
			defer wg.Wait()

			storetest.WaitForLockWaiters(t, tx1, 1)

			if err := tx1.Commit(ctx); err != nil {
				t.Fatalf("commit tx1: %v", err)
			}
			if err := testwait.Receive(t, "tx2 insert after tx1 commit", tx2Done); err != nil {
				t.Fatalf("tx2 insert: %v", err)
			}
			if err := tx2.Commit(ctx); err != nil {
				t.Fatalf("commit tx2: %v", err)
			}

			got := readIssueSessions(t, ctx, db)
			want := readMainIssueSessions(t, ctx, db)
			requireSameIssueSessions(t, "case (i)", got, want)
			if !got[pair].Equal(wantInsertAt) {
				t.Fatalf("case (i) (%s): first_at = %s, want %s", mode, got[pair], wantInsertAt)
			}
		})
	}

	// Case (ii): insert of a 10:00 event of a new pair holds open while an update moves an 11:00
	// event into that pair -> 10:00.
	// Case (iii): the same two writes in the other order -> 10:00.
	for _, tc := range []struct {
		name        string
		insertFirst bool
		viaBroker   bool
	}{
		{name: "case_ii_insert_holds_while_update_waits/bare_insert", insertFirst: true, viaBroker: false},
		{name: "case_ii_insert_holds_while_update_waits/broker_append", insertFirst: true, viaBroker: true},
		{name: "case_iii_update_holds_while_insert_waits/bare_insert", insertFirst: false, viaBroker: false},
		{name: "case_iii_update_holds_while_insert_waits/broker_append", insertFirst: false, viaBroker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
			seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")

			var insertAt, movedAt time.Time
			if tc.viaBroker {
				var dbNow time.Time
				if err := db.Pool.QueryRow(ctx, `select now()`).Scan(&dbNow); err != nil {
					t.Fatalf("read db now: %v", err)
				}
				movedAt = dbNow.Add(1 * time.Hour).UTC().Truncate(time.Microsecond)
			} else {
				insertAt = t1000
				movedAt = t1100
			}
			// Existing non-target event (seq 1) to be updated into (CONC-1, ses_1).
			insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_other", movedAt)
			syncIssueLastSeq(t, ctx, db, "CONC-1")

			broker := events.NewBroker()
			runInsert := func(tx pgx.Tx) error {
				if tc.viaBroker {
					ev, err := appendSessionEvent(ctx, broker, tx, "CONC-1", "ses_1")
					if err == nil {
						insertAt = ev.CreatedAt
					}
					return err
				}
				_, err := tx.Exec(ctx, `
					insert into events (issue_key, seq, type, actor, payload, notify, created_at)
					values ('CONC-1', 2, 'comment.created', '{"kind":"session","id":"ses_1"}'::jsonb, '{}', false, $1)
				`, t1000)
				return err
			}
			runUpdate := func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `
					update events
					   set actor = '{"kind":"session","id":"ses_1"}'::jsonb
					 where issue_key = 'CONC-1' and seq = 1
				`)
				return err
			}

			tx1, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx1: %v", err)
			}
			defer tx1.Rollback(context.Background())
			tx2, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx2: %v", err)
			}
			defer tx2.Rollback(context.Background())

			if _, err := tx1.Exec(ctx, `set constraints events_issue_sessions_inserted, events_issue_sessions_updated immediate`); err != nil {
				t.Fatalf("tx1 set constraints immediate: %v", err)
			}
			if _, err := tx2.Exec(ctx, `set constraints events_issue_sessions_inserted, events_issue_sessions_updated immediate`); err != nil {
				t.Fatalf("tx2 set constraints immediate: %v", err)
			}

			var wg sync.WaitGroup
			tx2Done := make(chan error, 1)
			if tc.insertFirst {
				if err := runInsert(tx1); err != nil {
					t.Fatalf("tx1 insert: %v", err)
				}
				wg.Go(func() { tx2Done <- runUpdate(tx2) })
			} else {
				if err := runUpdate(tx1); err != nil {
					t.Fatalf("tx1 update: %v", err)
				}
				wg.Go(func() { tx2Done <- runInsert(tx2) })
			}
			defer wg.Wait()

			storetest.WaitForLockWaiters(t, tx1, 1)

			if err := tx1.Commit(ctx); err != nil {
				t.Fatalf("commit tx1: %v", err)
			}
			if err := testwait.Receive(t, "tx2 after tx1 commit", tx2Done); err != nil {
				t.Fatalf("tx2 write: %v", err)
			}
			if err := tx2.Commit(ctx); err != nil {
				t.Fatalf("commit tx2: %v", err)
			}

			got := readIssueSessions(t, ctx, db)
			want := readMainIssueSessions(t, ctx, db)
			requireSameIssueSessions(t, tc.name, got, want)
			if !got[pair].Equal(insertAt) {
				t.Fatalf("%s: first_at = %s, want %s", tc.name, got[pair], insertAt)
			}
		})
	}

	// Case (iv): two deletes, each of one of a pair's two events written before the trigger
	// migration (so the pair has no row in issue_sessions) -> no row.
	t.Run("case_iv_two_concurrent_deletes_of_pre_trigger_pair_leave_no_row", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		db := store.OpenMigratedTestStoreForTest(t, store.MigrationBeforeIssueSessionsForTest(t))
		seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t0900)
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 2, "ses_1", t1000)
		if err := db.Migrate(ctx); err != nil {
			t.Fatalf("migrate to head: %v", err)
		}

		// Pair has no row before the concurrent deletes.
		if got := readIssueSessions(t, ctx, db); len(got) != 0 {
			t.Fatalf("issue_sessions before deletes = %v, want empty", got)
		}

		tx1, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer tx1.Rollback(context.Background())
		if _, err := tx1.Exec(ctx, `set constraints events_issue_sessions_deleted immediate`); err != nil {
			t.Fatalf("tx1 set constraints immediate: %v", err)
		}
		if _, err := tx1.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 1`); err != nil {
			t.Fatalf("tx1 delete seq 1: %v", err)
		}

		tx2, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx2: %v", err)
		}
		defer tx2.Rollback(context.Background())
		if _, err := tx2.Exec(ctx, `set constraints events_issue_sessions_deleted immediate`); err != nil {
			t.Fatalf("tx2 set constraints immediate: %v", err)
		}

		tx2Done := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := tx2.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 2`)
			tx2Done <- err
		})
		defer wg.Wait()

		storetest.WaitForLockWaiters(t, tx1, 1)

		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}
		if err := testwait.Receive(t, "tx2 delete after tx1 commit", tx2Done); err != nil {
			t.Fatalf("tx2 delete: %v", err)
		}
		if err := tx2.Commit(ctx); err != nil {
			t.Fatalf("commit tx2: %v", err)
		}

		got := readIssueSessions(t, ctx, db)
		want := readMainIssueSessions(t, ctx, db)
		requireSameIssueSessions(t, "case (iv)", got, want)
		if len(got) != 0 {
			t.Fatalf("case (iv): got %v, want empty", got)
		}
	})

	// Case (v): an update that moves an 11:00 event into a pair with no row, beside a delete of
	// that pair's only other event at 09:00 -> 11:00 (both orders).
	for _, updateFirst := range []bool{true, false} {
		order := "delete_first"
		if updateFirst {
			order = "update_first"
		}
		t.Run("case_v_update_into_unfilled_pair_beside_delete/"+order, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := store.OpenMigratedTestStoreForTest(t, store.MigrationBeforeIssueSessionsForTest(t))
			seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")
			insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t0900)
			// Second event is a person event so only the moved target pair matters.
			if _, err := db.Pool.Exec(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				values ('CONC-1', 2, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb, '{}', false, $1)
			`, t1100); err != nil {
				t.Fatalf("seed non-session event: %v", err)
			}
			if err := db.Migrate(ctx); err != nil {
				t.Fatalf("migrate to head: %v", err)
			}

			tx1, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx1: %v", err)
			}
			defer tx1.Rollback(context.Background())
			tx2, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx2: %v", err)
			}
			defer tx2.Rollback(context.Background())

			if _, err := tx1.Exec(ctx, `set constraints events_issue_sessions_updated, events_issue_sessions_deleted immediate`); err != nil {
				t.Fatalf("tx1 set constraints immediate: %v", err)
			}
			if _, err := tx2.Exec(ctx, `set constraints events_issue_sessions_updated, events_issue_sessions_deleted immediate`); err != nil {
				t.Fatalf("tx2 set constraints immediate: %v", err)
			}

			doUpdate := func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update events set actor = '{"kind":"session","id":"ses_1"}'::jsonb where issue_key = 'CONC-1' and seq = 2`)
				return err
			}
			doDelete := func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 1`)
				return err
			}

			tx2Done := make(chan error, 1)
			var wg sync.WaitGroup
			if updateFirst {
				if err := doUpdate(tx1); err != nil {
					t.Fatalf("tx1 update: %v", err)
				}
				wg.Go(func() { tx2Done <- doDelete(tx2) })
			} else {
				if err := doDelete(tx1); err != nil {
					t.Fatalf("tx1 delete: %v", err)
				}
				wg.Go(func() { tx2Done <- doUpdate(tx2) })
			}
			defer wg.Wait()

			storetest.WaitForLockWaiters(t, tx1, 1)

			if err := tx1.Commit(ctx); err != nil {
				t.Fatalf("commit tx1: %v", err)
			}
			if err := testwait.Receive(t, "tx2 after tx1 commit", tx2Done); err != nil {
				t.Fatalf("tx2 write: %v", err)
			}
			if err := tx2.Commit(ctx); err != nil {
				t.Fatalf("commit tx2: %v", err)
			}

			got := readIssueSessions(t, ctx, db)
			want := readMainIssueSessions(t, ctx, db)
			requireSameIssueSessions(t, "case (v) "+order, got, want)
			if !got[pair].Equal(t1100) {
				t.Fatalf("case (v) (%s): first_at = %s, want %s", order, got[pair], t1100)
			}
		})
	}

	// Case (vi): an update moving an 11:00 event into a pair whose only committed event and
	// derived row are at 09:00, beside a concurrent delete of that 09:00 event and its derived
	// row, in both orders -> 11:00.
	for _, deleteFirst := range []bool{true, false} {
		order := "update_first"
		if deleteFirst {
			order = "delete_first"
		}
		t.Run("case_vi_update_into_committed_pair_beside_delete/"+order, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
			seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")
			insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t0900)
			if _, err := db.Pool.Exec(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				values ('CONC-1', 2, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb, '{}', false, $1)
			`, t1100); err != nil {
				t.Fatalf("seed non-session event: %v", err)
			}

			// Confirm the 09:00 derived row is committed in issue_sessions.
			if before := readIssueSessions(t, ctx, db); !before[pair].Equal(t0900) {
				t.Fatalf("initial derived row = %v, want 09:00", before)
			}

			tx1, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx1: %v", err)
			}
			defer tx1.Rollback(context.Background())
			tx2, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx2: %v", err)
			}
			defer tx2.Rollback(context.Background())

			if _, err := tx1.Exec(ctx, `set constraints events_issue_sessions_updated, events_issue_sessions_deleted immediate`); err != nil {
				t.Fatalf("tx1 set constraints immediate: %v", err)
			}
			if _, err := tx2.Exec(ctx, `set constraints events_issue_sessions_updated, events_issue_sessions_deleted immediate`); err != nil {
				t.Fatalf("tx2 set constraints immediate: %v", err)
			}

			doDelete := func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 1`)
				return err
			}
			doUpdate := func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update events set actor = '{"kind":"session","id":"ses_1"}'::jsonb where issue_key = 'CONC-1' and seq = 2`)
				return err
			}

			tx2Done := make(chan error, 1)
			var wg sync.WaitGroup
			if deleteFirst {
				if err := doDelete(tx1); err != nil {
					t.Fatalf("tx1 delete: %v", err)
				}
				wg.Go(func() { tx2Done <- doUpdate(tx2) })
			} else {
				if err := doUpdate(tx1); err != nil {
					t.Fatalf("tx1 update: %v", err)
				}
				wg.Go(func() { tx2Done <- doDelete(tx2) })
			}
			defer wg.Wait()

			storetest.WaitForLockWaiters(t, tx1, 1)

			if err := tx1.Commit(ctx); err != nil {
				t.Fatalf("commit tx1: %v", err)
			}
			if err := testwait.Receive(t, "tx2 after tx1 commit", tx2Done); err != nil {
				t.Fatalf("tx2 write: %v", err)
			}
			if err := tx2.Commit(ctx); err != nil {
				t.Fatalf("commit tx2: %v", err)
			}

			got := readIssueSessions(t, ctx, db)
			want := readMainIssueSessions(t, ctx, db)
			requireSameIssueSessions(t, "case (vi) "+order, got, want)
			if !got[pair].Equal(t1100) {
				t.Fatalf("case (vi) (%s): first_at = %s, want %s", order, got[pair], t1100)
			}
		})
	}

	// Negative control 1 (case (i)): an update function with no row lock that pauses between its
	// read and its write leaves 12:00 in case (i), failing against main's 11:30.
	t.Run("control_1_no_row_lock_leaves_1200_in_case_i", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
		seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t1100)

		const pauseKey = 776601
		if _, err := db.Pool.Exec(ctx, fmt.Sprintf(`
			create or replace function recompute_issue_session(p_issue_key text, p_session_id text) returns void language plpgsql as $$
			declare
				earliest timestamptz;
			begin
				-- Control: NO row lock before reading events.
				select min(e.created_at) into earliest
				  from public.events e
				 where e.issue_key = p_issue_key
				   and e.actor->>'kind' = 'session'
				   and e.actor->>'id' = p_session_id;
				-- Deterministic pause between read and write.
				perform pg_advisory_xact_lock(%d);
				if earliest is null then
					delete from public.issue_sessions s where s.issue_key = p_issue_key and s.session_id = p_session_id;
				else
					update public.issue_sessions s set first_at = earliest where s.issue_key = p_issue_key and s.session_id = p_session_id;
				end if;
			end;
			$$;
		`, pauseKey)); err != nil {
			t.Fatalf("install control 1 function: %v", err)
		}

		gate, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin gate: %v", err)
		}
		defer gate.Rollback(context.Background())
		if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1)`, pauseKey); err != nil {
			t.Fatalf("gate lock: %v", err)
		}

		tx1, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer tx1.Rollback(context.Background())
		if _, err := tx1.Exec(ctx, `set constraints events_issue_sessions_updated immediate`); err != nil {
			t.Fatalf("tx1 set constraints immediate: %v", err)
		}

		tx1Done := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := tx1.Exec(ctx, `update events set created_at = $1 where issue_key = 'CONC-1' and seq = 1`, t1200)
			tx1Done <- err
		})
		defer wg.Wait()

		// Wait until tx1 has read 12:00 and paused at the advisory lock before writing.
		storetest.WaitForLockWaiters(t, gate, 1)

		// Concurrent insert of 11:30 runs and commits while tx1 is paused.
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 2, "ses_1", t1130)

		// Release tx1 to finish its stale write of 12:00 and commit.
		if err := gate.Rollback(ctx); err != nil {
			t.Fatalf("release gate: %v", err)
		}
		if err := testwait.Receive(t, "tx1 control 1 update", tx1Done); err != nil {
			t.Fatalf("tx1 update: %v", err)
		}
		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		got := readIssueSessions(t, ctx, db)
		want := readMainIssueSessions(t, ctx, db)
		ok, diff := sameIssueSessions(got, want)
		if ok {
			t.Fatalf("control 1 unexpectedly matched main's group by (%v); want 12:00 against main's 11:30", got)
		}
		if !got[pair].Equal(t1200) || !want[pair].Equal(t1130) {
			t.Fatalf("control 1 got %s want %s; expected 12:00 vs 11:30", got[pair], want[pair])
		}
		t.Logf("negative control 1 failed as required (no row lock in case (i)): %s", diff)
	})

	// Negative control 2 (case (iv)): a recompute that locks only an existing row (guard where
	// none) leaves 09:00 in case (iv) when both pre-trigger events are deleted concurrently.
	t.Run("control_existing_row_only_lock_leaves_0900_in_case_iv", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		db := store.OpenMigratedTestStoreForTest(t, store.MigrationBeforeIssueSessionsForTest(t))
		seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t0900)
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 2, "ses_1", t1000)
		if err := db.Migrate(ctx); err != nil {
			t.Fatalf("migrate to head: %v", err)
		}

		const pauseKey = 776602
		if _, err := db.Pool.Exec(ctx, fmt.Sprintf(`
			create or replace function recompute_issue_session(p_issue_key text, p_session_id text) returns void language plpgsql as $$
			declare
				earliest timestamptz;
			begin
				-- Existing-row-only lock control: lock only an existing row (locks 0 rows when no row exists).
				perform 1 from public.issue_sessions s
				 where s.issue_key = p_issue_key and s.session_id = p_session_id
				   for update;

				select min(e.created_at) into earliest
				  from public.events e
				 where e.issue_key = p_issue_key
				   and e.actor->>'kind' = 'session'
				   and e.actor->>'id' = p_session_id;

				-- Pause the deleter that read 10:00 so the sibling deleter runs before it writes.
				if earliest = '%s'::timestamptz then
					perform pg_advisory_xact_lock(%d);
				end if;

				if earliest is null then
					delete from public.issue_sessions s where s.issue_key = p_issue_key and s.session_id = p_session_id;
				else
					insert into public.issue_sessions (issue_key, session_id, first_at)
					values (p_issue_key, p_session_id, earliest)
					on conflict (issue_key, session_id) do update
					   set first_at = excluded.first_at
					 where excluded.first_at < public.issue_sessions.first_at;
				end if;
			end;
			$$;
		`, t1000.Format(time.RFC3339Nano), pauseKey)); err != nil {
			t.Fatalf("install control 2 function: %v", err)
		}

		gate, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin gate: %v", err)
		}
		defer gate.Rollback(context.Background())
		if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1)`, pauseKey); err != nil {
			t.Fatalf("gate lock: %v", err)
		}

		tx2, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx2: %v", err)
		}
		defer tx2.Rollback(context.Background())
		if _, err := tx2.Exec(ctx, `set constraints events_issue_sessions_deleted immediate`); err != nil {
			t.Fatalf("tx2 set constraints immediate: %v", err)
		}

		tx2Done := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Go(func() {
			// Deletes 09:00, sees no existing issue_sessions row, reads 10:00, pauses on gate.
			_, err := tx2.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 1`)
			tx2Done <- err
		})
		defer wg.Wait()

		storetest.WaitForLockWaiters(t, gate, 1)

		// Sibling deleter deletes 10:00, sees no existing issue_sessions row, reads uncommitted 09:00,
		// inserts 09:00 into issue_sessions and commits.
		tx1, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer tx1.Rollback(context.Background())
		if _, err := tx1.Exec(ctx, `set constraints events_issue_sessions_deleted immediate`); err != nil {
			t.Fatalf("tx1 set constraints immediate: %v", err)
		}
		if _, err := tx1.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 2`); err != nil {
			t.Fatalf("tx1 delete seq 2: %v", err)
		}
		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		// Release tx2: its guarded upsert (where 10:00 < 09:00) keeps 09:00 and commits.
		if err := gate.Rollback(ctx); err != nil {
			t.Fatalf("release gate: %v", err)
		}
		if err := testwait.Receive(t, "tx2 control 2 delete", tx2Done); err != nil {
			t.Fatalf("tx2 delete: %v", err)
		}
		if err := tx2.Commit(ctx); err != nil {
			t.Fatalf("commit tx2: %v", err)
		}

		got := readIssueSessions(t, ctx, db)
		want := readMainIssueSessions(t, ctx, db)
		ok, diff := sameIssueSessions(got, want)
		if ok {
			t.Fatalf("control 2 unexpectedly matched main's group by (%v); expected stale 09:00 row", got)
		}
		if !got[pair].Equal(t0900) || len(want) != 0 {
			t.Fatalf("control 2 got %v want empty; expected control to leave 09:00", got)
		}
		t.Logf("negative control 2 failed as required (existing-row-only lock in case (iv)): %s", diff)
	})

	// Negative control 3 (case (vi)): a two-statement recompute (`on conflict do nothing`, pause
	// on the target pair, then `select ... for update`) leaves no row in case (vi) where main
	// gives 11:00.
	t.Run("control_two_statement_recompute_leaves_no_row_in_case_vi", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
		seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t0900)
		if _, err := db.Pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('CONC-1', 2, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb, '{}', false, $1)
		`, t1100); err != nil {
			t.Fatalf("seed non-session event: %v", err)
		}

		const pauseKey = 776603
		if _, err := db.Pool.Exec(ctx, fmt.Sprintf(`
			create or replace function recompute_issue_session(p_issue_key text, p_session_id text) returns void language plpgsql as $$
			declare
				earliest timestamptz;
			begin
				-- Two-statement recompute control: on conflict do nothing, then select ... for update.
				insert into public.issue_sessions (issue_key, session_id, first_at)
				values (p_issue_key, p_session_id, 'infinity')
				on conflict (issue_key, session_id) do nothing;

				-- Pause the updater between statement 1 and statement 2 on the target pair.
				if exists (
					select 1 from public.events e
					 where e.issue_key = p_issue_key
					   and e.actor->>'kind' = 'session'
					   and e.actor->>'id' = p_session_id
					   and e.created_at = '%s'::timestamptz
				) then
					perform pg_advisory_xact_lock(%d);
				end if;

				perform 1 from public.issue_sessions s
				 where s.issue_key = p_issue_key and s.session_id = p_session_id
				   for update;

				select min(e.created_at) into earliest
				  from public.events e
				 where e.issue_key = p_issue_key
				   and e.actor->>'kind' = 'session'
				   and e.actor->>'id' = p_session_id;

				if earliest is null then
					delete from public.issue_sessions s where s.issue_key = p_issue_key and s.session_id = p_session_id;
				else
					update public.issue_sessions s set first_at = earliest where s.issue_key = p_issue_key and s.session_id = p_session_id;
				end if;
			end;
			$$;
		`, t1100.Format(time.RFC3339Nano), pauseKey)); err != nil {
			t.Fatalf("install control 3 function: %v", err)
		}

		gate, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin gate: %v", err)
		}
		defer gate.Rollback(context.Background())
		if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1)`, pauseKey); err != nil {
			t.Fatalf("gate lock: %v", err)
		}

		tx2, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx2: %v", err)
		}
		defer tx2.Rollback(context.Background())
		if _, err := tx2.Exec(ctx, `set constraints events_issue_sessions_updated immediate`); err != nil {
			t.Fatalf("tx2 set constraints immediate: %v", err)
		}

		tx2Done := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := tx2.Exec(ctx, `update events set actor = '{"kind":"session","id":"ses_1"}'::jsonb where issue_key = 'CONC-1' and seq = 2`)
			tx2Done <- err
		})
		defer wg.Wait()

		// Updater finished `on conflict do nothing` (took no lock) and paused before `for update`.
		storetest.WaitForLockWaiters(t, gate, 1)

		// Concurrent delete of 09:00 removes the derived row and commits while updater is paused.
		tx1, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer tx1.Rollback(context.Background())
		if _, err := tx1.Exec(ctx, `set constraints events_issue_sessions_deleted immediate`); err != nil {
			t.Fatalf("tx1 set constraints immediate: %v", err)
		}
		if _, err := tx1.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 1`); err != nil {
			t.Fatalf("tx1 delete seq 1: %v", err)
		}
		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		// Release updater: `select ... for update` finds 0 rows and `update` writes 0 rows.
		if err := gate.Rollback(ctx); err != nil {
			t.Fatalf("release gate: %v", err)
		}
		if err := testwait.Receive(t, "tx2 control 3 update", tx2Done); err != nil {
			t.Fatalf("tx2 update: %v", err)
		}
		if err := tx2.Commit(ctx); err != nil {
			t.Fatalf("commit tx2: %v", err)
		}

		got := readIssueSessions(t, ctx, db)
		want := readMainIssueSessions(t, ctx, db)
		ok, diff := sameIssueSessions(got, want)
		if ok {
			t.Fatalf("control 3 unexpectedly matched main's group by (%v); expected missing row", got)
		}
		if len(got) != 0 || !want[pair].Equal(t1100) {
			t.Fatalf("control 3 got %v want %v; expected empty issue_sessions against main's 11:00", got, want)
		}
		t.Logf("negative control 3 failed as required (two-statement recompute in case (vi)): %s", diff)
	})
}
