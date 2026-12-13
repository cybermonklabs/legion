package store_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pmBatchAnswer struct {
	rows      int
	rewritten int64
	skipped   int
	err       error
}

type pmHeldBatch struct {
	pid     uint32
	done    <-chan pmBatchAnswer
	release func()
}

func pmHoldBatch(t *testing.T, db *store.Store, drain bool, stage string) pmHeldBatch {
	t.Helper()
	full := stage == "fill_write_commit"
	if full {
		stage = "write_commit"
	}
	gate := storetest.NewStatementGate()
	paused := make(chan uint32, 1)
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	commits := 0
	write := false
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		sql := strings.TrimSpace(data.SQL)
		if sql == "lock table public.priority_members in row exclusive mode nowait" {
			write = true
		}
		switch stage {
		case "read_commit":
			return sql == "commit"
		case "write_commit":
			if sql == "commit" {
				commits++
				return commits == 2
			}
		case "first_write_lock":
			return write && sql == "lock table public.priority_member_projects_owed in row exclusive mode nowait"
		case "read_query":
			return strings.HasPrefix(sql, "select m.priority_id, m.issue_key,") || strings.HasPrefix(sql, "with recursive subtree")
		}
		return false
	}, func(ctx context.Context, conn *pgx.Conn) {
		paused <- conn.PgConn().PID()
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	traced := storetest.TracedStore(t, db, gate)
	done := make(chan pmBatchAnswer, 1)
	go func() {
		if full {
			n, e := traced.FillPriorityMemberProjects(t.Context())
			done <- pmBatchAnswer{rewritten: n, err: e}
			return
		}
		r, n, s, e := store.PriorityMemberProjectsBatchForTest(t.Context(), traced, drain, &store.PriorityMemberProjectsAttemptForTest{})
		done <- pmBatchAnswer{r, n, s, e}
	}()
	pid := testwait.Receive(t, "the priority batch to reach "+stage, paused)
	return pmHeldBatch{pid, done, free}
}

func (h pmHeldBatch) finish(t *testing.T) pmBatchAnswer {
	t.Helper()
	h.release()
	got := testwait.Receive(t, "the held priority batch to finish", h.done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	return got
}

func pmWaitPID[T any](t *testing.T, db *store.Store, waiter, holder uint32, done <-chan T) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d to queue behind %d", waiter, holder), func() (bool, bool) {
		var waiting bool
		if err := db.Pool.QueryRow(t.Context(), `select $2::integer=any(pg_blocking_pids($1::integer))`, waiter, holder).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return true, true
		}
		select {
		case answer := <-done:
			t.Fatalf("writer answered before its observed wait: %v", answer)
		default:
		}
		return false, false
	})
}

func pmDue(t *testing.T, db *store.Store, key string) {
	t.Helper()
	pmCorrupt(t, db, key, nil)
	pmExec(t, db.Pool, `select priority_members_owe($1)`, key)
}

func pmConcurrencyTests(t *testing.T) {
	t.Run("the_start_pass_waits_for_no_hand_write", pmStartSkipsHolder)
	t.Run("a_skipped_row_deleted_by_its_holder", pmDeletedSkip)
	t.Run("a_mixed_page_is_retried", pmMixedPage)
	t.Run("the_steady_pass_locks_no_row", pmSteadyPass)
	t.Run("a_restart_walks_from_the_first_key", pmRestart)
	t.Run("a_large_subtree_is_drained_in_bounded_batches", pmBoundedSubtree)
	t.Run("a_direct_write_beside_the_drain", pmDirectBesideDrain)
	t.Run("an_owed_insert_behind_an_index_build", pmOwedIndexWait)
	t.Run("an_owed_insert_takes_only_the_owed_tables_lock", pmOwedLockSet)
	t.Run("a_hand_change_under_immediate_constraints", pmImmediateChange)
	t.Run("a_project_change_beside_a_reparent", pmChangeBesideReparent)
	for _, row := range []struct {
		name string
		test func(*testing.T, bool)
	}{
		{"a_hand_write_waits_for_a_batch", pmWriteBehindBatch},
		{"what_a_write_meets_behind_a_batch", pmReadAndIdleLocks},
		{"a_batch_beside_a_lock_upgrade", pmLockUpgrade},
		{"a_batch_beside_a_hand_truncate", pmHandTruncate},
		{"a_batch_behind_a_create_index", pmBatchBehindIndex},
		{"a_create_index_behind_a_batch", pmIndexBehindBatch},
		{"a_truncate_of_members_behind_a_batch", pmMemberTruncate},
		{"a_batch_behind_a_reindex", pmReindex},
		{"a_batch_behind_a_toast_index", pmToastIndex},
		{"a_batch_takes_no_table_lock", pmNoAdvisoryLock},
		{"a_wait_behind_a_recompute_behind_a_batch", pmTransitiveWait},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, drain := range []bool{false, true} {
				t.Run(fmt.Sprint("drain=", drain), func(t *testing.T) { row.test(t, drain) })
			}
		})
	}
	t.Run("a_batch_copy_undone_by_a_hand_change", pmUndoneCopy)
	t.Run("a_recompute_beside_a_project_change", pmRecomputeProject)
	t.Run("a_row_repaired_in_place_under_a_batch", pmRepairedSnapshot)
}

func pmStartSkipsHolder(t *testing.T) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	holder := pmBegin(t, db)
	pmExec(t, holder, `select from priority_members where issue_key='GAMMA-1' for update`)
	pmExec(t, holder, `insert into priority_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('issue','GAMMA-1','advances','priority','chain',now(),'{}',0)`)
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	h := pmHoldBatch(t, db, false, "fill_write_commit")
	h.release()
	pmAwaitFillRetry(t, recorder, h.done)
	pmReadFinished(t, db, false)
	pmExec(t, holder, `set local lock_timeout='100ms'; set constraints all immediate`)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.finish(t)
	pmReadFinished(t, db, true)
	pmWant(t, db, "GAMMA-1", "GAMMA")
}

func pmDeletedSkip(t *testing.T) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	holder := pmBegin(t, db)
	pmExec(t, holder, `select from priority_members where issue_key='GAMMA-1' for update`)
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	h := pmHoldBatch(t, db, false, "fill_write_commit")
	h.release()
	pmAwaitFillRetry(t, recorder, h.done)
	pmReadFinished(t, db, false)
	pmExec(t, holder, `delete from priority_members where issue_key='GAMMA-1'`)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.finish(t)
	pmReadFinished(t, db, true)
}

func pmMixedPage(t *testing.T) {
	db := pmOpen(t)
	pmDue(t, db, "BETA-1")
	pmDue(t, db, "GAMMA-1")
	holder := pmBegin(t, db)
	pmExec(t, holder, `select from priority_members where issue_key='GAMMA-1' for update`)
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	h := pmHoldBatch(t, db, false, "fill_write_commit")
	probe := pmBegin(t, db)
	pmExec(t, probe, `select from priority_members where issue_key='ACME-1' for update nowait`)
	if _, err := probe.Exec(t.Context(), `select from priority_members where issue_key='BETA-1' for update nowait`); !isPGCode(err, "55P03") {
		t.Fatalf("due row was not held: %v", err)
	}
	_ = probe.Rollback(t.Context())
	h.release()
	pmAwaitFillRetry(t, recorder, h.done)
	pmReadFinished(t, db, false)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := h.finish(t)
	if got.rewritten != 2 {
		t.Fatalf("full mixed pass=%+v, want one immediate and one retried rewrite", got)
	}
	pmEqual(t, db)
}

func pmSteadyPass(t *testing.T) {
	db := pmOpen(t)
	h := pmHoldBatch(t, db, false, "read_commit")
	probe := pmBegin(t, db)
	pmExec(t, probe, `select from priority_members for update nowait`)
	pmExec(t, probe, `set local lock_timeout='100ms'; select priority_members_lock()`)
	if err := probe.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := h.finish(t)
	if got.rewritten != 0 || got.skipped != 0 {
		t.Fatalf("steady page=%+v", got)
	}
}

func pmRestart(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `truncate priority_members,priority_member_projects_owed;
		insert into priority_members(priority_id,issue_key,own,inherited) select 'chain','a'||lpad(n::text,5,'0'),true,false from generate_series(1,1001)n;
		alter table priority_members disable trigger priority_members_copy; update priority_members set rule_projects=array['ACME']; alter table priority_members enable trigger priority_members_copy`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gate := storetest.NewStatementGate()
	commits := 0
	gate.Arm(func(d pgx.TraceQueryStartData) bool {
		if d.SQL == "commit" {
			commits++
		}
		return commits == 4 && strings.HasPrefix(d.SQL, "begin")
	}, func(context.Context, *pgx.Conn) { cancel() })
	traced := storetest.TracedStore(t, db, gate)
	if _, err := traced.FillPriorityMemberProjects(ctx); err == nil {
		t.Fatal("interrupted pass unexpectedly ended")
	}
	pmCorrupt(t, db, "a00001", []string{"ACME"})
	n, err := db.FillPriorityMemberProjects(t.Context())
	if err != nil || n != 2 {
		t.Fatalf("restart rewrote=%d err=%v, want first and last rows", n, err)
	}
	pmWant(t, db, "a00001")
}

func pmBoundedSubtree(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `insert into issues(key,project_key,number,title,parent_key,created_by,rank)
		select 'ACME-'||n,'ACME',n,'Wide subtree','ACME-1','{"kind":"user","id":"reader"}'::jsonb,'a0' from generate_series(2,1200)n`)
	pmExec(t, db.Pool, `alter table priority_members disable trigger priority_members_copy;update priority_members set rule_projects=null;alter table priority_members enable trigger priority_members_copy;
		truncate priority_member_projects_owed;select priority_members_owe('ACME-1')`)
	var original string
	if err := db.Pool.QueryRow(t.Context(), `select id::text from priority_member_projects_owed`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	for page := range 3 {
		h := pmHoldBatch(t, db, true, "write_commit")
		probe := pmBegin(t, db)
		rows, err := probe.Query(t.Context(), `select issue_key from priority_members for update skip locked`)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) < 702 {
			t.Fatalf("batch locked more than 500 rows; only %d of 1202 lockable", len(keys))
		}
		_ = probe.Rollback(t.Context())
		got := h.finish(t)
		want := int64(500)
		if page == 2 {
			want = 202
		}
		if got.rewritten != want {
			t.Fatalf("page %d rewrote=%d want=%d", page, got.rewritten, want)
		}
		var remains bool
		if err := db.Pool.QueryRow(t.Context(), `select exists(select from priority_member_projects_owed where id=$1::uuid)`, original).Scan(&remains); err != nil {
			t.Fatal(err)
		}
		if remains != (page < 2) {
			t.Fatalf("page %d original debt remains=%t", page, remains)
		}
	}
	pmDrain(t, db)
	pmEqual(t, db)
}

func pmWriteBehindBatch(t *testing.T, drain bool) {
	for _, keyChange := range []bool{false, true} {
		t.Run(fmt.Sprint("key_change=", keyChange), func(t *testing.T) {
			db := pmOpen(t)
			pmDue(t, db, "GAMMA-1")
			h := pmHoldBatch(t, db, drain, "write_commit")
			sql := `update priority_members set own=true where issue_key='GAMMA-1'`
			if keyChange {
				sql = `update priority_members set issue_key='GAMMA-2' where issue_key='GAMMA-1'`
			}
			timed := pmBegin(t, db)
			pmExec(t, timed, `set local lock_timeout='100ms'`)
			if _, err := timed.Exec(t.Context(), sql); !isPGCode(err, "55P03") {
				t.Fatalf("write behind batch=%v", err)
			}
			_ = timed.Rollback(t.Context())
			writer := pmBegin(t, db)
			pid := backendPID(t, t.Context(), writer)
			done := pmRun(t, func() error {
				_, err := writer.Exec(t.Context(), sql)
				if err != nil {
					return err
				}
				return writer.Commit(t.Context())
			})
			pmWaitPID(t, db, pid, h.pid, done)
			h.finish(t)
			pmReceive(t, done)
			if keyChange {
				pmWant(t, db, "GAMMA-2")
			} else {
				pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
			}
			if n := pmDrain(t, db); n != 0 {
				t.Fatalf("a later tick rewrote an already-right copy %d times", n)
			}
		})
	}
}

func pmReadAndIdleLocks(t *testing.T, drain bool) {
	t.Run("a_fixed_snapshot_fails_as_behind_the_bases_recompute", func(t *testing.T) { pmFixedSnapshotBehindBatch(t, drain) })
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	h := pmHoldBatch(t, db, drain, "read_commit")
	tx := pmBegin(t, db)
	pmExec(t, tx, `set local lock_timeout='100ms'`)
	if _, err := tx.Exec(t.Context(), `truncate priority_tuples`); !isPGCode(err, "55P03") {
		t.Fatalf("truncate behind chain read=%v", err)
	}
	_ = tx.Rollback(t.Context())
	h.finish(t)
	pmDrain(t, db)
	for _, table := range []string{"issues", "priority_tuples", "priority_members"} {
		holder := pmBegin(t, db)
		pmExec(t, holder, `lock table public.`+table+` in access exclusive mode`)
		if _, err := db.DrainPriorityMemberProjects(t.Context()); err != nil {
			t.Fatal("idle drain read " + table + ": " + err.Error())
		}
		_ = holder.Rollback(t.Context())
	}
}

func pmLockUpgrade(t *testing.T, drain bool) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	holder := pmBegin(t, db)
	pmExec(t, holder, `create index priority_member_upgrade_control on priority_members(own)`)
	_, _, _, err := pmBatch(t, db, drain)
	if !isPGCode(err, "55P03") {
		t.Fatalf("batch behind SHARE=%v", err)
	}
	pmExec(t, holder, `set local lock_timeout='100ms';lock table priority_members in access exclusive mode`)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := pmBatch(t, db, drain); err != nil {
		t.Fatal(err)
	}
	pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
}

func pmHandTruncate(t *testing.T, drain bool) {
	for _, truncate := range []bool{false, true} {
		t.Run(fmt.Sprint("truncate=", truncate), func(t *testing.T) {
			db := pmOpen(t)
			pmDue(t, db, "GAMMA-1")
			holder := pmBegin(t, db)
			first, second := `lock table priority_tuples in access exclusive mode`, `lock table priority_members in access exclusive mode`
			if truncate {
				first, second = `truncate priority_tuples`, `truncate priority_members`
			}
			pmExec(t, holder, first)
			for range 2 {
				_, _, _, err := pmBatch(t, db, drain)
				if !isPGCode(err, "55P03") {
					t.Fatalf("source lock refusal=%v", err)
				}
			}
			pmExec(t, holder, `set local lock_timeout='100ms'`)
			pmExec(t, holder, second)
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if truncate {
				pmDrain(t, db)
			} else {
				if _, _, _, err := pmBatch(t, db, drain); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	t.Run("writer_takes_sources_after_batch_begins", func(t *testing.T) {
		db := pmOpen(t)
		pmDue(t, db, "GAMMA-1")
		h := pmHoldBatch(t, db, drain, "first_write_lock")
		holder := pmBegin(t, db)
		pmExec(t, holder, `lock table priority_tuples in access exclusive mode`)
		pid := backendPID(t, t.Context(), holder)
		done := pmRun(t, func() error {
			_, err := holder.Exec(t.Context(), `lock table priority_members in access exclusive mode`)
			if err != nil {
				return err
			}
			return holder.Commit(t.Context())
		})
		pmWaitPID(t, db, pid, h.pid, done)
		h.release()
		got := testwait.Receive(t, "batch refused by the later source lock", h.done)
		if !isPGCode(got.err, "55P03") {
			t.Fatalf("batch=%+v", got)
		}
		pmReceive(t, done)
		pmDrain(t, db)
		if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func pmBatchBehindIndex(t *testing.T, drain bool) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	holder := pmBegin(t, db)
	pmExec(t, holder, `create index priority_members_builder_control on priority_members(inherited)`)
	_, _, _, err := pmBatch(t, db, drain)
	if !isPGCode(err, "55P03") {
		t.Fatal(err)
	}
	pmExec(t, holder, `set local lock_timeout='100ms';update priority_members set own=true where issue_key='GAMMA-1'`)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := pmBatch(t, db, drain); err != nil {
		t.Fatal(err)
	}
}

func pmIndexBehindBatch(t *testing.T, drain bool) {
	for _, steady := range []bool{false, true} {
		t.Run(fmt.Sprint("steady=", steady), func(t *testing.T) {
			db := pmOpen(t)
			stage := "read_commit"
			if !steady {
				pmDue(t, db, "GAMMA-1")
				stage = "write_commit"
			} else if drain {
				pmExec(t, db.Pool, `select priority_members_owe('GAMMA-1')`)
			}
			h := pmHoldBatch(t, db, drain, stage)
			builder := pmBegin(t, db)
			pmExec(t, builder, `set local lock_timeout='100ms'`)
			_, err := builder.Exec(t.Context(), `create index priority_members_behind_control on priority_members(own)`)
			if steady {
				if err != nil {
					t.Fatal(err)
				}
			} else if !isPGCode(err, "55P03") {
				t.Fatalf("builder behind write=%v", err)
			}
			_ = builder.Rollback(t.Context())
			h.finish(t)
		})
	}
}

func pmMemberTruncate(t *testing.T, drain bool) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	h := pmHoldBatch(t, db, drain, "read_commit")
	tx := pmBegin(t, db)
	pmExec(t, tx, `set local lock_timeout='100ms'`)
	if _, err := tx.Exec(t.Context(), `truncate priority_members`); !isPGCode(err, "55P03") {
		t.Fatalf("member truncate=%v", err)
	}
	_ = tx.Rollback(t.Context())
	h.finish(t)
}

func pmReindex(t *testing.T, drain bool) {
	for _, target := range []string{"index priority_members_pkey", "table priority_members"} {
		t.Run(target, func(t *testing.T) {
			db := pmOpen(t)
			pmDue(t, db, "GAMMA-1")
			holder := pmBegin(t, db)
			pmExec(t, holder, `reindex `+target)
			gate := storetest.NewStatementGate()
			pidReady := make(chan uint32, 1)
			gate.Arm(func(d pgx.TraceQueryStartData) bool {
				return strings.HasPrefix(strings.TrimSpace(d.SQL), "select m.priority_id") || strings.HasPrefix(strings.TrimSpace(d.SQL), "with recursive subtree")
			}, func(_ context.Context, c *pgx.Conn) { pidReady <- c.PgConn().PID() })
			traced := storetest.TracedStore(t, db, gate)
			done := pmRun(t, func() error { _, _, _, err := pmBatch(t, traced, drain); return err })
			pid := testwait.Receive(t, "the index-blocked batch backend", pidReady)
			if _, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
				t.Fatal("batch did not wait for the reindex")
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			pmReceive(t, done)
			pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
		})
	}
	for _, batchFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("deadlock_batch_first=", batchFirst), func(t *testing.T) { pmReindexDeadlock(t, drain, batchFirst) })
	}
}

func pmToastIndex(t *testing.T, drain bool) {
	db := pmOpen(t)
	var super bool
	if err := db.Pool.QueryRow(t.Context(), `select rolsuper from pg_roles where rolname=current_user`).Scan(&super); err != nil {
		t.Fatal(err)
	}
	if !super {
		t.Skip("only a superuser can name a pg_toast index; CI runs this case as postgres")
	}
	key := pmNoise(2600)
	pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ($1,'MISSING-1',true,false)`, key)
	var external bool
	if err := db.Pool.QueryRow(t.Context(), `select pg_column_toast_chunk_id(priority_id) is not null from priority_members where issue_key='MISSING-1'`).Scan(&external); err != nil {
		t.Fatal(err)
	}
	if !external {
		t.Fatal("TOAST-index fixture priority_id is not external")
	}
	pmCorrupt(t, db, "MISSING-1", []string{"ACME"})
	pmExec(t, db.Pool, `truncate priority_member_projects_owed;select priority_members_owe(null)`)
	var index string
	if err := db.Pool.QueryRow(t.Context(), `select indexrelid::regclass::text from pg_index where indrelid=(select reltoastrelid from pg_class where oid='priority_members'::regclass)`).Scan(&index); err != nil {
		t.Fatal(err)
	}
	holder := pmBegin(t, db)
	pmExec(t, holder, `reindex index `+index)
	gate := storetest.NewStatementGate()
	pidReady := make(chan uint32, 1)
	gate.Arm(func(d pgx.TraceQueryStartData) bool {
		return strings.HasPrefix(strings.TrimSpace(d.SQL), "select m.priority_id") || strings.HasPrefix(strings.TrimSpace(d.SQL), "with recursive subtree")
	}, func(_ context.Context, c *pgx.Conn) { pidReady <- c.PgConn().PID() })
	traced := storetest.TracedStore(t, db, gate)
	done := pmRun(t, func() error { _, _, _, err := pmBatch(t, traced, drain); return err })
	pid := testwait.Receive(t, "the TOAST-index-blocked backend", pidReady)
	if _, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatal("batch did not read the external priority key")
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmReceive(t, done)
	if got := pmCopyPair(t, db, key, "MISSING-1"); len(got) != 0 {
		t.Fatalf("TOAST-index repair left %v", got)
	}
	t.Run("a_toast_index_deadlock_is_retried", func(t *testing.T) { pmToastDeadlock(t, drain) })
}

func pmNoAdvisoryLock(t *testing.T, drain bool) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	h := pmHoldBatch(t, db, drain, "write_commit")
	tx := pmBegin(t, db)
	pmExec(t, tx, `set local lock_timeout='100ms';select priority_members_lock();select priority_members_recompute(array['GAMMA-2'])`)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.finish(t)
	t.Run("a_recompute_replaces_the_snapshot_row", func(t *testing.T) { pmSnapshotRace(t, true, drain) })
}

func pmTransitiveWait(t *testing.T, drain bool) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	h := pmHoldBatch(t, db, drain, "write_commit")
	recompute := pmBegin(t, db)
	pid := backendPID(t, t.Context(), recompute)
	done := pmRun(t, func() error {
		_, err := recompute.Exec(t.Context(), `select priority_members_recompute(array['GAMMA-1'])`)
		if err != nil {
			return err
		}
		return recompute.Commit(t.Context())
	})
	pmWaitPID(t, db, pid, h.pid, done)
	timed := pmBegin(t, db)
	pmExec(t, timed, `set local lock_timeout='100ms'`)
	if _, err := timed.Exec(t.Context(), `select priority_members_recompute(array['GAMMA-2'])`); !isPGCode(err, "55P03") {
		t.Fatalf("transitive advisory wait=%v", err)
	}
	_ = timed.Rollback(t.Context())
	h.finish(t)
	pmReceive(t, done)
}

func pmDirectBesideDrain(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `delete from priority_members where issue_key='GAMMA-1'`)
	writer := pmBegin(t, db)
	pmExec(t, writer, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-1',false,true)`)
	pmExec(t, db.Pool, `update issues set project_key='ACME',number=9 where key='BETA-1'`)
	pmDrain(t, db)
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmWant(t, db, "GAMMA-1")
	if n := pmDrain(t, db); n != 1 {
		t.Fatalf("late insert rewrote=%d", n)
	}
	pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
}

func pmImmediateChange(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `delete from priority_members where issue_key='BETA-1'`)
	holder := pmBegin(t, db)
	pmExec(t, holder, `select from priority_members where issue_key='GAMMA-1' for update`)
	change := pmBegin(t, db)
	pmExec(t, change, `set local lock_timeout='100ms';set constraints all immediate;update issues set project_key='ACME',number=9 where key='BETA-1'`)
	pmExec(t, holder, `set local lock_timeout='100ms';update priority_members set own=true where issue_key='ACME-1'`)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := change.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmDrain(t, db)
	pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
}

func pmChangeBesideReparent(t *testing.T) {
	t.Run("the_changed_issue_is_the_new_parent", func(t *testing.T) {
		db := pmOpen(t)
		change := pmBegin(t, db)
		pmExec(t, change, `update issues set project_key='ACME',number=9 where key='BETA-1'`)
		changePID := backendPID(t, t.Context(), change)
		move := pmBegin(t, db)
		movePID := backendPID(t, t.Context(), move)
		done := pmRun(t, func() error {
			if _, err := move.Exec(t.Context(), `update issues set parent_key='BETA-1' where key='GAMMA-2'`); err != nil {
				return err
			}
			return move.Commit(t.Context())
		})
		pmWaitPID(t, db, movePID, changePID, done)
		if err := change.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		pmReceive(t, done)
		pmWant(t, db, "GAMMA-2", "ACME", "GAMMA")
		pmDrain(t, db)
		pmEqual(t, db)
	})
	// A descendant parent keeps the changed ancestor in the chain without blocking the FK check.
	for _, moveFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("reparent_first=", moveFirst), func(t *testing.T) {
			db := pmOpen(t)
			change := pmBegin(t, db)
			move := pmBegin(t, db)
			pmExec(t, change, `update issues set project_key='ACME',number=9 where key='BETA-1'`)
			pmExec(t, move, `update issues set parent_key='GAMMA-1' where key='GAMMA-2'`)
			if moveFirst {
				if err := move.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := change.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := change.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := move.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if moveFirst {
				pmWant(t, db, "GAMMA-2", "ACME", "BETA", "GAMMA")
				if pmPending(t, db) == 0 {
					t.Fatal("the project change left a stale reparented copy without debt")
				}
			} else {
				pmWant(t, db, "GAMMA-2", "ACME", "GAMMA")
			}
			pmDrain(t, db)
			pmEqual(t, db)
			pmWant(t, db, "GAMMA-2", "ACME", "GAMMA")
		})
	}
}

func pmRecomputeProject(t *testing.T) {
	db := pmOpen(t)
	recompute := pmBegin(t, db)
	pmExec(t, recompute, `select priority_members_recompute(array['GAMMA-1'])`)
	change := pmBegin(t, db)
	pmExec(t, change, `update issues set project_key='ACME',number=9 where key='BETA-1'`)
	pid := backendPID(t, t.Context(), change)
	done := pmRun(t, func() error { return change.Commit(t.Context()) })
	if _, early := storetest.WaitForQueuedBehind(t, recompute, pid, done); early {
		t.Fatal("current-base issue_resolved did not serialize the project change")
	}
	if err := recompute.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmReceive(t, done)
	pmDrain(t, db)
	pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
}
