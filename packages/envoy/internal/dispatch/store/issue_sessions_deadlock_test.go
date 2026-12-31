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

type issueSessionKey struct {
	issue   string
	session string
}

func readIssueSessions(t *testing.T, ctx context.Context, db *store.Store) map[issueSessionKey]time.Time {
	t.Helper()
	return readPairs(t, ctx, db, `select issue_key, session_id, first_at from issue_sessions`)
}

// readMainIssueSessions reads main's group-by answer directly from events under legion's
// `sessionWrote` predicate (legion.sessionWrote).
func readMainIssueSessions(t *testing.T, ctx context.Context, db *store.Store) map[issueSessionKey]time.Time {
	t.Helper()
	return readPairs(t, ctx, db, `
		select issue_key, actor->>'id', min(created_at)
		  from events
		 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
		 group by 1, 2
	`)
}

func readPairs(t *testing.T, ctx context.Context, db *store.Store, query string) map[issueSessionKey]time.Time {
	t.Helper()
	rows, err := db.Pool.Query(ctx, query)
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

func backendPID(t *testing.T, ctx context.Context, tx pgx.Tx) uint32 {
	t.Helper()
	var pid int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read pg_backend_pid: %v", err)
	}
	return uint32(pid)
}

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
		Payload:  model.CommentEventPayload{},
	})
}

var issueSessionsFirings = []struct {
	name string
	all  bool
}{{name: "named_triggers"}, {name: "in_commit_order", all: true}}

func issueSessionsConstraints(all bool, named string) string {
	if all {
		return `set constraints all immediate`
	}
	return `set constraints ` + named + ` immediate`
}

func TestAnEventUpdateAndAnAppendOfItsPairKeepMainsFirstTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	t0900 := base
	t1000 := base.Add(1 * time.Hour)
	t1100 := base.Add(2 * time.Hour)
	t1130 := base.Add(2*time.Hour + 30*time.Minute)
	t1200 := base.Add(3 * time.Hour)

	pair := issueSessionKey{issue: "CONC-1", session: "ses_1"}

	for _, firing := range issueSessionsFirings {
		for _, viaBroker := range []bool{false, true} {
			mode := "bare_insert"
			if viaBroker {
				mode = "broker_append"
			}
			t.Run("case_i_update_moves_later_while_insert_adds_middle/"+mode+"/"+firing.name, func(t *testing.T) {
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
				if _, err := tx1.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_updated")); err != nil {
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
				tx2PID := backendPID(t, ctx, tx2)
				if _, err := tx2.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_inserted")); err != nil {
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

				storetest.WaitForEachQueuedBehind(t, tx1, tx2PID)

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
	}

	for _, firing := range issueSessionsFirings {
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
			t.Run(tc.name+"/"+firing.name, func(t *testing.T) {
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
				tx2PID := backendPID(t, ctx, tx2)

				if _, err := tx1.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_inserted, events_issue_sessions_updated")); err != nil {
					t.Fatalf("tx1 set constraints immediate: %v", err)
				}
				if _, err := tx2.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_inserted, events_issue_sessions_updated")); err != nil {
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

				storetest.WaitForEachQueuedBehind(t, tx1, tx2PID)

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
	}

	for _, firing := range issueSessionsFirings {
		t.Run("case_iv_two_concurrent_deletes_of_pre_trigger_pair_leave_no_row/"+firing.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := store.OpenMigratedTestStoreForTest(t, store.MigrationBeforeIssueSessionsForTest(t))
			seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")
			insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t0900)
			insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 2, "ses_1", t1000)
			if err := db.Migrate(ctx); err != nil {
				t.Fatalf("migrate to head: %v", err)
			}

			if got := readIssueSessions(t, ctx, db); len(got) != 0 {
				t.Fatalf("issue_sessions before deletes = %v, want empty", got)
			}

			tx1, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx1: %v", err)
			}
			defer tx1.Rollback(context.Background())
			if _, err := tx1.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_deleted")); err != nil {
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
			tx2PID := backendPID(t, ctx, tx2)
			if _, err := tx2.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_deleted")); err != nil {
				t.Fatalf("tx2 set constraints immediate: %v", err)
			}

			tx2Done := make(chan error, 1)
			var wg sync.WaitGroup
			wg.Go(func() {
				_, err := tx2.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 2`)
				tx2Done <- err
			})
			defer wg.Wait()

			storetest.WaitForEachQueuedBehind(t, tx1, tx2PID)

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
	}

	for _, firing := range issueSessionsFirings {
		for _, updateFirst := range []bool{true, false} {
			order := "delete_first"
			if updateFirst {
				order = "update_first"
			}
			t.Run("case_v_update_into_pair_without_a_row_beside_delete/"+order+"/"+firing.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				db := store.OpenMigratedTestStoreForTest(t, store.MigrationBeforeIssueSessionsForTest(t))
				seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1")
				insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t0900)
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
				tx2PID := backendPID(t, ctx, tx2)

				if _, err := tx1.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_updated, events_issue_sessions_deleted")); err != nil {
					t.Fatalf("tx1 set constraints immediate: %v", err)
				}
				if _, err := tx2.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_updated, events_issue_sessions_deleted")); err != nil {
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

				storetest.WaitForEachQueuedBehind(t, tx1, tx2PID)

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
	}

	for _, firing := range issueSessionsFirings {
		for _, deleteFirst := range []bool{true, false} {
			order := "update_first"
			if deleteFirst {
				order = "delete_first"
			}
			t.Run("case_vi_update_into_committed_pair_beside_delete/"+order+"/"+firing.name, func(t *testing.T) {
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
				tx2PID := backendPID(t, ctx, tx2)

				if _, err := tx1.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_updated, events_issue_sessions_deleted")); err != nil {
					t.Fatalf("tx1 set constraints immediate: %v", err)
				}
				if _, err := tx2.Exec(ctx, issueSessionsConstraints(firing.all, "events_issue_sessions_updated, events_issue_sessions_deleted")); err != nil {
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

				storetest.WaitForEachQueuedBehind(t, tx1, tx2PID)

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
	}

	t.Run("case_vii_truncate_of_events_leaves_no_row", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
		seedProjectAndIssues(t, ctx, db, "CONC", "CONC-1", "CONC-2")
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 1, "ses_1", t0900)
		insertSessionEventRaw(t, ctx, db.Pool, "CONC-2", 1, "ses_1", t1000)
		if before := readIssueSessions(t, ctx, db); len(before) != 2 {
			t.Fatalf("issue_sessions before the truncate = %v, want the two pairs of the events", before)
		}
		if _, err := db.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
			t.Fatalf("truncate events: %v", err)
		}
		if got := readIssueSessions(t, ctx, db); len(got) != 0 {
			t.Fatalf("case (vii): got %v, want empty", got)
		}
	})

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
		tx1PID := backendPID(t, ctx, tx1)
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

		storetest.WaitForEachQueuedBehind(t, gate, tx1PID)

		insertSessionEventRaw(t, ctx, db.Pool, "CONC-1", 2, "ses_1", t1130)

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
		tx2PID := backendPID(t, ctx, tx2)
		if _, err := tx2.Exec(ctx, `set constraints events_issue_sessions_deleted immediate`); err != nil {
			t.Fatalf("tx2 set constraints immediate: %v", err)
		}

		tx2Done := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := tx2.Exec(ctx, `delete from events where issue_key = 'CONC-1' and seq = 1`)
			tx2Done <- err
		})
		defer wg.Wait()

		storetest.WaitForEachQueuedBehind(t, gate, tx2PID)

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
		tx2PID := backendPID(t, ctx, tx2)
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

		storetest.WaitForEachQueuedBehind(t, gate, tx2PID)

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
			t.Fatalf("control 3 unexpectedly matched main's group by (%v); expected a missing row", got)
		}
		if len(got) != 0 || !want[pair].Equal(t1100) {
			t.Fatalf("control 3 got %v want %v; expected empty issue_sessions against main's 11:00", got, want)
		}
		t.Logf("negative control 3 failed as required (two-statement recompute in case (vi)): %s", diff)
	})
}
