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
	var control *RepairStep
	if frontierSQLRed("membership") {
		w.exec(`create schema frontier_sql_control`)
		control = frontierSQLCached(t, w)
	}

	// now() is the PostgreSQL transaction start. Set both membership timestamps one
	// microsecond inside the window in this transaction, materialize, and read again
	// after commit without touching either of the two membership facts.
	refresh := frontierSQLBegin(t, w, pgx.RepeatableRead)
	frontierSQLExec(t, refresh, `insert into pull_request_heads (repo, number, head_sha, state, merged_at)
		values ($1, 1, $2, 'merged', now() - interval '30 days' + interval '1 microsecond')`, testRepo, merged)
	frontierSQLExec(t, refresh, `update ci_workflow_runs set first_stored_at = now() - interval '30 days' + interval '1 microsecond'
		where run_id = 302`)
	relation := "ci_repair_frontier"
	if control != nil {
		relation = "frontier_sql_control.ci_repair_needs"
		frontierSQLExec(t, refresh, `create table frontier_sql_control.ci_repair_needs as table public.ci_repair_needs`)
	} else {
		frontierSQLRefresh(t, refresh, DefaultWaits, mins(40))
	}
	frontierSQLCommit(t, refresh)

	first := frontierSQLRows[string](t, w.pool, `select kind || ':' || object_id || ':' || need
		from `+relation+` order by 1`)
	if want := []string{"check_run:101:9", "check_run:102:9", "check_run:103:9", "status:0:5"}; !slices.Equal(first, want) {
		t.Fatalf("membership at refresh: got %v, want %v", first, want)
	}
	at := mins(40)
	ref := frontierSQLDue(t, w.step(), at, at)
	got := frontierSQLCandidateDue(t, w, control, DefaultWaits, at, at)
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
	for _, mode := range []string{"split-snapshot", "watermark", "delete-head", "same-snapshot"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			sha := headSHA(1)
			w.openHead(testRepo, 1, sha)
			for _, name := range []string{"low", "high", "unselected"} {
				w.statusMarker(sha, name, mins(0))
			}
			frontierSQLPrepare(t, w, DefaultWaits, mins(40))
			mark := func(name string, minute int) (pgx.Tx, int64) {
				t.Helper()
				tx := frontierSQLBegin(t, w, pgx.ReadCommitted)
				frontierSQLExec(t, tx, `update ci_commit_statuses set last_delivery_at = $2, last_message_at = $2
					where context = $1`, name, mins(minute))
				var id int64
				if err := tx.QueryRow(t.Context(), `select id from ci_repair_dirty where xact = pg_current_xact_id() and head_sha = $1`, sha).Scan(&id); err != nil {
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
			ids := frontierSQLRows[int64](t, pass, `select id from ci_repair_dirty order by id limit 1`)
			if !slices.Equal(ids, []int64{high}) {
				t.Fatalf("exact ID visible at the bounded selection: got %v, want [%d]", ids, high)
			}
			frontierSQLCommit(t, lowTx)
			if visible := frontierSQLRows[int64](t, pass, `select id from ci_repair_dirty order by id`); !slices.Equal(visible, []int64{high, extra}) {
				t.Fatalf("late lower ID invisible to the pass: got %v, want [%d %d]", visible, high, extra)
			}
			const origins = `select object_name || ':' || extract(epoch from (origin - $1::timestamptz))::integer
				from public.ci_repair_needs where kind = 'status' order by object_name`
			want := []string{"high:1200", "low:0", "unselected:1800"}
			reference := frontierSQLRows[string](t, pass, origins, mins(0))
			if !slices.Equal(reference, want) {
				t.Fatalf("view literal for pass snapshot: got %v, want %v", reference, want)
			}
			const cachedOrigins = `select object_name || ':' || extract(epoch from (origin - $1::timestamptz))::integer
				from ci_repair_frontier where kind = 'status' order by object_name`
			if mode == "split-snapshot" && frontierSQLRed(mode) {
				if got := frontierSQLRows[string](t, w.pool, origins, mins(0)); !slices.Equal(got, reference) {
					t.Errorf("refresh sees the selected-ID snapshot: got %v, want %v", got, reference)
				}
			}

			switch {
			case mode == "watermark" && frontierSQLRed(mode):
				// A fresh snapshot can see the lower ID, so a watermark erases it.
				frontierSQLCommit(t, pass)
				w.exec(`delete from ci_repair_dirty where id <= $1`, high)
			case mode == "delete-head" && frontierSQLRed(mode):
				// Even the old snapshot has another visible mark of the same head.
				frontierSQLExec(t, pass, `delete from ci_repair_dirty where head_sha = $1`, sha)
				frontierSQLCommit(t, pass)
			default:
				n, err := refreshFrontier(t.Context(), pass, 1, mins(40))
				if err != nil || n != 1 {
					t.Fatalf("bounded refresh consumed %d marks, want 1 (error %v)", n, err)
				}
				if mode == "same-snapshot" && frontierSQLRed(mode) {
					frontierSQLExec(t, pass, `delete from ci_repair_frontier_refreshed where head_sha = $1`, sha)
				}
				if got := frontierSQLRows[string](t, pass, cachedOrigins, mins(0)); !slices.Equal(got, reference) {
					t.Errorf("refresh sees the selected-ID snapshot: got %v, want %v", got, reference)
				}
				f := frontierSnapshot{pass, mins(40), mins(40)}
				page, err := f.page(t.Context(), nil, 10, false)
				if err != nil {
					t.Fatal(err)
				}
				if len(page) != 3 || page[0].object.Name != "low" || !page[0].origin.Equal(mins(0)) {
					t.Errorf("partial prefix admits the head refreshed in this snapshot: got %v; want all three reasons with low at minute zero", page)
				}
				frontierSQLCommit(t, pass)
			}
			if got := frontierSQLRows[int64](t, w.pool, `select id from ci_repair_dirty order by id`); !slices.Equal(got, []int64{low, extra}) {
				t.Errorf("only the selected ID is consumed: got %v, want late and unselected IDs [%d %d]", got, low, extra)
			}
			if got, want := frontierSQLRows[string](t, w.pool, origins, mins(0)), []string{"high:1200", "low:600", "unselected:1800"}; !slices.Equal(got, want) {
				t.Errorf("next snapshot sees the committed fact: got %v, want %v", got, want)
			}
			later := frontierSQLBegin(t, w, pgx.RepeatableRead)
			f := frontierSnapshot{later, mins(40), mins(40)}
			if page, err := f.page(t.Context(), nil, 10, false); err != nil || len(page) != 0 {
				t.Errorf("the refresh exemption does not cross snapshots: got %v (error %v)", page, err)
			}
			frontierSQLRefresh(t, later, DefaultWaits, mins(40))
			page, err := f.page(t.Context(), nil, 10, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) != 3 || page[0].object.Name != "low" || !page[0].origin.Equal(mins(10)) {
				t.Errorf("next refresh admits the late committed fact: got %v; want all three reasons with low at minute ten", page)
			}
			frontierSQLCommit(t, later)
		})
	}
}

func TestFrontierSQLMarksOldNewAndFormerHeadsInWriter(t *testing.T) {
	w := newWorld(t)
	old, next, former := headSHA(1), headSHA(2), headSHA(3)
	w.openHead(testRepo, 1, old)
	w.formerHead(testRepo, 1, former)
	w.openRun(101, 201, old, otherApp, mins(0))
	frontierSQLPrepare(t, w, DefaultWaits, mins(40))
	tx := frontierSQLBegin(t, w, pgx.ReadCommitted)
	frontierSQLExec(t, tx, `update pull_request_heads set head_sha = $1, state = 'closed' where number = 1`, next)
	frontierSQLExec(t, tx, `update ci_check_runs set head_sha = $1 where check_run_id = 101`, next)
	const heads = `select head_sha from ci_repair_dirty order by head_sha`
	if got, want := frontierSQLRows[string](t, tx, heads), []string{old, next, former}; !slices.Equal(got, want) {
		t.Errorf("writer marks old, new and former heads once: got %v, want %v", got, want)
	}
	if got := frontierSQLRows[string](t, w.pool, heads); len(got) != 0 {
		t.Errorf("uncommitted marks visible outside writer: %v", got)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := frontierSQLRows[string](t, w.pool, heads); len(got) != 0 {
		t.Errorf("rolled-back writer left marks: %v", got)
	}
}

func TestFrontierSQLPartialGiveUpsKeepSeenAndWithholdGauge(t *testing.T) {
	w := newWorld(t)
	first, second := headSHA(1), headSHA(2)
	w.openHead(testRepo, 1, first)
	w.openHead(testRepo, 2, second)
	for _, head := range []string{first, second} {
		w.statusMarker(head, "expired", mins(0))
		w.readStatus(head, "expired", mins(1), 502)
	}
	s := w.step()
	now := mins(1440)
	pass := func(limit int, complete bool) giveUpReport {
		t.Helper()
		tx := frontierSQLBegin(t, w, pgx.RepeatableRead)
		if err := configureFrontier(t.Context(), tx, DefaultWaits, now); err != nil {
			t.Fatal(err)
		}
		if _, err := refreshFrontier(t.Context(), tx, limit, now); err != nil {
			t.Fatal(err)
		}
		report, err := s.frontierGiveUpReport(t.Context(), tx, now, complete)
		if err != nil {
			t.Fatal(err)
		}
		frontierSQLCommit(t, tx)
		if err := s.applyGiveUps(t.Context(), report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	before := pass(1, false)
	if len(before.fresh) != 1 || before.fresh[0].key.sha != first || len(s.gaveUp) != 0 {
		t.Fatalf("first partial snapshot owes only the refreshed head with no gauge: new=%v gauge=%v", before.fresh, s.gaveUp)
	}
	partial := pass(1, false)
	if len(partial.fresh) != 1 || partial.fresh[0].key.sha != second || len(s.seen) != 2 || len(s.gaveUp) != 0 {
		t.Fatalf("partial snapshot keeps the stale seen head and adds only the second: new=%v seen=%v gauge=%v", partial.fresh, s.seen, s.gaveUp)
	}
	full := pass(frontierMarkLimit, true)
	if len(full.fresh) != 0 || len(s.seen) != 2 || len(s.gaveUp) != 4 || s.gaveUp[1].Value != 2 {
		t.Errorf("complete snapshot publishes both give-ups without re-owing: new=%v seen=%v gauge=%v", full.fresh, s.seen, s.gaveUp)
	}
}

func TestFrontierSQLDistinctHeadCapKeepsAnExactPrefix(t *testing.T) {
	w := newWorld(t)
	w.exec(`insert into ci_repair_dirty (repo_lower, head_sha)
		select $1, g::text from generate_series(1, 8192) g order by g`, testRepo)
	w.exec(`insert into ci_repair_dirty (repo_lower, head_sha) values ($1, '1')`, testRepo)
	w.exec(`insert into ci_repair_dirty (repo_lower, head_sha) values ($1, '8193'), ($1, '1')`, testRepo)

	tx := frontierSQLBegin(t, w, pgx.RepeatableRead)
	at := mins(40)
	if err := configureFrontier(t.Context(), tx, DefaultWaits, at); err != nil {
		t.Fatal(err)
	}
	if n, err := refreshFrontier(t.Context(), tx, frontierMarkLimit, at); err != nil || n != 8193 {
		t.Fatalf("consume 8,192 heads and their earlier duplicate: marks=%d, error=%v", n, err)
	}
	frontierSQLCommit(t, tx)
	if got := frontierSQLRows[string](t, w.pool, `select head_sha from ci_repair_dirty order by id`); !slices.Equal(got, []string{"8193", "1"}) {
		t.Errorf("the new head and the duplicate after the fence both remain: got %v", got)
	}
	if got := frontierSQLRows[int64](t, w.pool, `select count(*) from ci_repair_frontier_refreshed`); !slices.Equal(got, []int64{8192}) {
		t.Errorf("refreshed head count: got %v, want 8192", got)
	}
}
