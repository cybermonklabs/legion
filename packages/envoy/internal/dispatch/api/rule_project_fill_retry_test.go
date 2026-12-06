package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fillProgressValues = `select jsonb_build_array(cursor, examined, written, filling_xact::text)::text
	from rule_project_fill where table_name = $1`

// testRuleProjectBatchBookkeeping holds each kind of lock before the batch's first statement.
// A refusal must roll back before even filling_xact changes, name the lock's table without
// parsing PostgreSQL's error text, and retry successfully once the hand transaction ends.
func testRuleProjectBatchBookkeeping(t *testing.T) {
	for _, row := range []struct{ name, table, refused, sql string }{
		{"mark table", "issue_links", "rule_project_earlier_mark", `lock table rule_project_earlier_mark in access exclusive mode`},
		{"mark row", "issue_links", "rule_project_earlier_mark", `select from rule_project_earlier_mark for update`},
		{"reading table", "document_blocks", "rule_project_reading", `lock table rule_project_reading in access exclusive mode`},
		{"source table", "issue_links", "issues", `lock table issues in exclusive mode`},
		{"source row", "issue_links", "issues", `select from issues where key = 'PX-1' for update`},
		{"own row", "issue_links", "issue_links", `select from issue_links for update`},
		{"cursor row", "issue_links", "rule_project_fill", `select from rule_project_fill where table_name = 'issue_links' for update`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
			w.project("PX")
			w.issue("PX-1", "PX", 1)
			w.issue("PX-2", "PX", 2)
			w.exec(`insert into issue_links (issue_key, kind, target_key) values ('PX-1', 'blocked_by', 'PX-2')`)
			w.age()
			ctx := t.Context()
			var holder pgx.Tx
			var before string
			fill := w.fill(7)
			fill.Step = func(_ context.Context, step store.RuleProjectFillStep, table string) error {
				if step != store.RuleProjectFillBatchStarting || table != row.table || holder != nil {
					return nil
				}
				if err := w.database.Pool.QueryRow(ctx, fillProgressValues, row.table).Scan(&before); err != nil {
					return err
				}
				var err error
				holder, err = w.database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				_, err = holder.Exec(ctx, row.sql)
				return err
			}
			passed := make(chan error, 1)
			go func() { _, err := fill.Run(ctx, w.database); passed <- err }()
			// The refusal line is emitted only after tryBatch's deferred rollback has run.
			logtest.AwaitLogged(t, w.logs, "the batch's named refusal", `msg="dispatch: a rule project fill batch was refused a lock"`,
				"table="+row.table, "refused="+row.refused, "sqlstate=55P03", "tries=1")
			defer holder.Rollback(context.Background())
			if after := w.text(fillProgressValues, row.table); after != before {
				t.Errorf("the refused batch changed its cursor, examined, written or filling_xact: %s -> %s", before, after)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the batch's successful retry", passed); err != nil {
				t.Fatalf("%v\n%s", err, w.logs.String())
			}
			w.requireActing("after the hand lock ended and the batch retried")
			if copied := w.text(`select rule_project || '|' || target_rule_project from issue_links`); copied != "PX|PX" {
				t.Fatalf("the link holds %q after the retry, want PX|PX", copied)
			}
		})
	}

	t.Run("without_nowait_the_cursor_row_waits", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
		w.age()
		ctx := t.Context()
		var holder pgx.Tx
		locked := make(chan struct{})
		fill := w.fill(7)
		fill.Controls.WaitForCursorRow = true
		fill.Step = func(_ context.Context, step store.RuleProjectFillStep, table string) error {
			if step != store.RuleProjectFillBatchStarting || table != "issue_links" || holder != nil {
				return nil
			}
			var err error
			holder, err = w.database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			_, err = holder.Exec(ctx, `select from rule_project_fill where table_name = 'issue_links' for update`)
			close(locked)
			return err
		}
		passed := make(chan error, 1)
		go func() { _, err := fill.Run(ctx, w.database); passed <- err }()
		testwait.Receive(t, "the control's cursor-row holder", locked)
		testwait.Until(t, "the control batch waiting for the cursor row", func() (bool, bool) {
			waiting := w.number(`select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
				where a.datname = current_database() and l.locktype = 'transactionid' and not l.granted`) > 0
			return waiting, waiting
		})
		defer holder.Rollback(context.Background())
		if w.lines("dispatch: a rule project fill batch was refused a lock") != 0 {
			t.Fatal("the control with nowait removed was refused instead of waiting")
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the control after releasing the cursor row", passed); err != nil {
			t.Fatal(err)
		}
	})
}

// testRuleProjectBatchDeadlockRetry injects a real SQLSTATE 40P01 in the content UPDATE. Sequence
// advancement survives the failed transaction, so exactly the first attempt fails. The next
// attempt sees the old cursor and no copy written by the rolled-back attempt.
func testRuleProjectBatchDeadlockRetry(t *testing.T) {
	t.Parallel()
	w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
	w.project("PX")
	w.issue("PX-1", "PX", 1)
	w.issue("PX-2", "PX", 2)
	w.exec(`insert into issue_links (issue_key, kind, target_key) values ('PX-1', 'blocked_by', 'PX-2');
		create sequence fill_deadlock_attempt;
		create function fill_deadlock_once() returns trigger language plpgsql as $$ begin
			if nextval('fill_deadlock_attempt') = 1 then raise exception 'injected batch deadlock' using errcode = '40P01'; end if;
			return new;
		end $$;
		create trigger fill_deadlock_once before update on issue_links for each row execute function fill_deadlock_once()`)
	w.age()
	var before string
	tries := 0
	fill := w.fill(7)
	fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
		if step != store.RuleProjectFillBatchStarting || table != "issue_links" {
			return nil
		}
		tries++
		switch tries {
		case 1:
			before = w.text(fillProgressValues, table)
		case 2:
			if after := w.text(fillProgressValues, table); after != before {
				return fmt.Errorf("the aborted batch moved its progress: %s -> %s", before, after)
			}
			if copy := w.text(`select rule_project from issue_links`); copy != "" {
				return fmt.Errorf("the aborted batch left its copy %q", copy)
			}
		}
		return nil
	}
	w.run(fill)
	if got := w.number(`select written from rule_project_fill where table_name = 'issue_links'`); got != 1 {
		t.Fatalf("the batch counted %d writes, want only the successful one", got)
	}
	if copied := w.text(`select rule_project || '|' || target_rule_project from issue_links`); copied != "PX|PX" {
		t.Fatalf("the link holds %q after the retry", copied)
	}
	logtest.AwaitLogged(t, w.logs, "the deadlocked batch's retry", `msg="dispatch: a rule project fill batch was refused a lock"`,
		"table=issue_links", "refused=issue_links", "sqlstate=40P01", "tries=1")
	if retries := strings.Count(w.logs.String(), "sqlstate=40P01"); retries != 1 {
		t.Fatalf("the injected statement caused %d retries, want one", retries)
	}
}

func TestRuleProjectFleetWaitReleasesTheLease(t *testing.T) {
	t.Parallel()
	w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
	w.register("00000000-0000-4000-8000-0000000000e1", 0, 0)
	fake := clocktest.New(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	ctx, stop := context.WithCancel(t.Context())
	returned := make(chan struct{})
	leases := sweepLeases(t, w.database)
	go func() {
		defer close(returned)
		runRuleProjectFillOn(ctx, fake, w.database, leases, w.fill(7), w.database.RuleProjectFillState)
	}()
	defer func() { stop(); <-returned }()
	next := fake.AwaitArmed(t, "the fleet retry, after giving the lease back", 1)
	called := false
	if !duty.Exclusive(ctx, nil, sweepLeases(t, w.database), ruleProjectFillLease, time.Time{}, 0,
		func(context.Context) { called = true }) || !called {
		t.Fatal("a fleet wait retained the lease between retries")
	}
	w.exec(`delete from server_processes where instance = '00000000-0000-4000-8000-0000000000e1'`)
	w.age()
	fake.Set(next[0])
	logtest.AwaitLogged(t, w.logs, "the successful pass after the fleet wait", `msg="dispatch: the rule project fill finished"`)
	w.requireActing("after the earlier writer ended")
}

// testLastPopulatedRuleProjectBatchRewrite covers the boundary before the walk's empty final
// batch: a rewrite queued behind the last populated batch must be seen before reading turns on.
// The separate empty-final-batch case checks that even that batch holds its table lock.
func testLastPopulatedRuleProjectBatchRewrite(t *testing.T) {
	t.Parallel()
	w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
	w.project("PX")
	request := "00000000-0000-4000-8000-0000000000f1"
	w.exec(`insert into going_requests (id, author, project, words, ends_at)
		values ($1::uuid, '{}', 'PX', 'going', now() + interval '1 day')`, request)
	for index := 1; index <= 3; index++ {
		w.exec(`insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`,
			request, fmt.Sprintf("00000000-0000-4000-8000-%012d", index))
	}
	w.age()
	var vacuumed chan error
	fill := w.fill(7)
	fill.Step = func(_ context.Context, step store.RuleProjectFillStep, table string) error {
		if table != "going_request_posts" || step != store.RuleProjectFillBatchLocked || vacuumed != nil {
			return nil
		}
		vacuumed = make(chan error, 1)
		go func() {
			_, err := w.database.Pool.Exec(context.Background(), `vacuum full going_request_posts`)
			vacuumed <- err
		}()
		testwait.Until(t, "the rewrite queued behind the last populated batch", func() (bool, bool) {
			waiting := w.number(`select count(*) from pg_locks
				where relation = 'going_request_posts'::regclass
					and database = (select oid from pg_database where datname = current_database())
					and mode = 'AccessExclusiveLock' and not granted`) > 0
			return waiting, waiting
		})
		return nil
	}
	w.run(fill)
	if err := testwait.Receive(t, "the rewrite behind the last populated batch", vacuumed); err != nil {
		t.Fatal(err)
	}
	log := w.logs.String()
	restart := strings.Index(log, `msg="dispatch: the rule project fill restarted a table's walk after a rewrite of its heap"`)
	reading := strings.Index(log, `msg="dispatch: the rule project fill turned reading on"`)
	if restart < 0 || reading < restart {
		t.Fatalf("the pass did not restart the rewritten walk before turning reading on:\n%s", log)
	}
	if written := w.number(`select written from rule_project_fill where table_name = 'going_request_posts'`); written != 3 {
		t.Fatalf("the pass counted %d post writes across the rewrite, want 3", written)
	}
}
