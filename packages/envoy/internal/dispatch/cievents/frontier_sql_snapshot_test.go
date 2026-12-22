package cievents

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type frontierSQLExecutor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type frontierSQLQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func frontierSQLExec(t *testing.T, db frontierSQLExecutor, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("SQL fixture: %v\n%s", err, sql)
	}
}

func frontierSQLBegin(t *testing.T, w *world, iso pgx.TxIsoLevel) pgx.Tx {
	t.Helper()
	tx, err := w.pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: iso})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return tx
}

func frontierSQLCommit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func frontierSQLRows[T any](t *testing.T, db frontierSQLQuerier, sql string, args ...any) []T {
	t.Helper()
	rows, err := db.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[T])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestFrontierSQLMembershipCanExpireWithoutAWrite(t *testing.T) {
	w := newWorld(t)
	merged, push, open := headSHA(1), headSHA(2), headSHA(3)
	w.openHead(testRepo, 3, open)
	w.openRun(101, 201, merged, otherApp, mins(0))
	w.openRun(102, 202, push, otherApp, mins(0))
	w.openRun(103, 203, open, otherApp, mins(0))
	w.statusMarker(merged, "merged", mins(0))
	w.attempt(attemptSeed{run: 302, attempt: 1, suite: 302, sha: push,
		status: "completed", event: "push", onDefault: true, updatedAt: mins(0), firstStored: mins(0)})
	w.exec(`create schema frontier_sql_control`)

	// now() is the PostgreSQL transaction start. Set both membership timestamps one
	// microsecond inside the window in this transaction, materialize, and read again
	// after commit without touching either of the two membership facts.
	refresh := frontierSQLBegin(t, w, pgx.RepeatableRead)
	frontierSQLExec(t, refresh, `insert into pull_request_heads (repo, number, head_sha, state, merged_at)
		values ($1, 1, $2, 'merged', now() - interval '30 days' + interval '1 microsecond')`, testRepo, merged)
	frontierSQLExec(t, refresh, `update ci_workflow_runs set first_stored_at = now() - interval '30 days' + interval '1 microsecond'
		where run_id = 302`)
	frontierSQLExec(t, refresh, `create table frontier_sql_control.ci_repair_needs as table public.ci_repair_needs`)
	frontierSQLCommit(t, refresh)

	first := frontierSQLRows[string](t, w.pool, `select kind || ':' || object_id || ':' || need
		from frontier_sql_control.ci_repair_needs order by 1`)
	if want := []string{"check_run:101:9", "check_run:102:9", "check_run:103:9", "status:0:5"}; !slices.Equal(first, want) {
		t.Fatalf("membership at refresh: got %v, want %v", first, want)
	}
	if !frontierSQLRed("membership") {
		frontierSQLRefreshCache(w)
	}
	at := mins(40)
	ref := frontierSQLDue(t, w.step(), at, at)
	got := frontierSQLDue(t, frontierSQLCached(t, w), at, at)
	for _, step := range []struct {
		label string
		rows  []owed
	}{{"view literal", ref}, {"membership expires without a fact write", got}} {
		for _, name := range []string{"check_run 101 need 9", "check_run 102 need 9", "status 0 merged need 5"} {
			frontierSQLAssertReason(t, step.label, name, step.rows, nil)
		}
		want := frontierSQLAt("check_run 103 need 9", 0, 12, true)
		frontierSQLAssertReason(t, step.label, want.name, step.rows, &want)
	}
	frontierSQLCompare(t, "live membership", ref, got)
}

func TestFrontierSQLConsumesOnlySnapshotIDs(t *testing.T) {
	for _, mode := range []string{"split-snapshot", "watermark", "delete-head"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			sha := headSHA(1)
			w.openHead(testRepo, 1, sha)
			for _, name := range []string{"low", "high", "unselected"} {
				w.statusMarker(sha, name, mins(0))
			}
			// Test-only IDs model marks made inside the fact transaction. The product
			// adapter should use the real mark writers and real bounded refresh here.
			w.exec(`create table frontier_sql_marks (id bigint generated always as identity primary key, head_sha text not null)`)
			mark := func(name string, minute int) (pgx.Tx, int64) {
				t.Helper()
				tx := frontierSQLBegin(t, w, pgx.ReadCommitted)
				frontierSQLExec(t, tx, `update ci_commit_statuses set last_delivery_at = $2, last_message_at = $2
					where context = $1`, name, mins(minute))
				var id int64
				if err := tx.QueryRow(t.Context(), `insert into frontier_sql_marks (head_sha) values ($1) returning id`, sha).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return tx, id
			}
			lowTx, low := mark("low", 10)
			highTx, high := mark("high", 20)
			frontierSQLCommit(t, highTx)
			extraTx, extra := mark("unselected", 30)
			frontierSQLCommit(t, extraTx)
			if low >= high || high >= extra {
				t.Fatalf("fixture IDs did not allocate in order: %d, %d, %d", low, high, extra)
			}
			pass := frontierSQLBegin(t, w, pgx.RepeatableRead)
			ids := frontierSQLRows[int64](t, pass, `select id from frontier_sql_marks order by id limit 1`)
			if !slices.Equal(ids, []int64{high}) {
				t.Fatalf("exact ID visible at the bounded selection: got %v, want [%d]", ids, high)
			}
			frontierSQLCommit(t, lowTx)
			if visible := frontierSQLRows[int64](t, pass, `select id from frontier_sql_marks order by id`); !slices.Equal(visible, []int64{high, extra}) {
				t.Fatalf("late lower ID invisible to the pass: got %v, want [%d %d]", visible, high, extra)
			}
			const origins = `select object_name || ':' || extract(epoch from (origin - $1::timestamptz))::integer
				from public.ci_repair_needs where kind = 'status' order by object_name`
			want := []string{"high:1200", "low:0", "unselected:1800"}
			reference := frontierSQLRows[string](t, pass, origins, mins(0))
			if !slices.Equal(reference, want) {
				t.Fatalf("view literal for pass snapshot: got %v, want %v", reference, want)
			}
			var refresh frontierSQLQuerier = pass
			if mode == "split-snapshot" && frontierSQLRed(mode) {
				refresh = w.pool
			}
			if got := frontierSQLRows[string](t, refresh, origins, mins(0)); !slices.Equal(got, reference) {
				t.Errorf("refresh sees the selected-ID snapshot: got %v, want %v", got, reference)
			}

			switch {
			case mode == "watermark" && frontierSQLRed(mode):
				// A fresh snapshot can see the lower ID, so a watermark erases it.
				frontierSQLCommit(t, pass)
				w.exec(`delete from frontier_sql_marks where id <= $1`, high)
			case mode == "delete-head" && frontierSQLRed(mode):
				// Even the old snapshot has another visible mark of the same head.
				frontierSQLExec(t, pass, `delete from frontier_sql_marks where head_sha = $1`, sha)
				frontierSQLCommit(t, pass)
			default:
				frontierSQLExec(t, pass, `delete from frontier_sql_marks where id = any($1::bigint[])`, ids)
				frontierSQLCommit(t, pass)
			}
			if got := frontierSQLRows[int64](t, w.pool, `select id from frontier_sql_marks order by id`); !slices.Equal(got, []int64{low, extra}) {
				t.Errorf("only the selected ID is consumed: got %v, want late and unselected IDs [%d %d]", got, low, extra)
			}
			if got, want := frontierSQLRows[string](t, w.pool, origins, mins(0)), []string{"high:1200", "low:600", "unselected:1800"}; !slices.Equal(got, want) {
				t.Errorf("next snapshot sees the committed fact: got %v, want %v", got, want)
			}
		})
	}
}
