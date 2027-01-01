package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it replaces the process-wide logger to read the warning.
func TestAnUnfinishedRepairGoesToTheEndAndBlamesNoTransaction(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 8)
	seedOwnerToRepair(t, ctx, db, documentBehind, 1)
	execFixture(t, ctx, db, "age both entries", `update meaning_vectors_owner_repairs set queued_at = clock_timestamp() - interval '11 minutes'`)
	passClock := clocktest.New(time.Unix(0, 0))
	repairs := meaningVectorOwnerRepairs{pool: tracedPool(t, db, func(sql string) {
		if strings.Contains(sql, writeOfACopy) {
			passClock.Advance(25 * time.Minute)
		}
	}), clock: passClock, pass: time.Hour}
	if n, err := repairs.run(ctx, 1); err != nil || n != 0 || copiesOf(t, db, repairedDocument, "second") != 3 {
		t.Fatalf("a pass that ends in the third copy: repaired %d owners, %v, and %d copies of the long one; want none and 3", n, err, copiesOf(t, db, repairedDocument, "second"))
	}
	if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{documentBehind, repairedDocument}) {
		t.Errorf("after the pass the queue is %q, want the unfinished owner last", queued)
	}
	open, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, open, `select pg_current_xact_id()`)
	if _, err := repairs.run(ctx, 2); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	if _, err := repairs.run(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "meaning vector owner repair stalled") {
		t.Errorf("an owner whose repair goes on over several passes is reported as held up by a transaction: %s", logs.String())
	}
	if err := open.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	finishRepairs(t, ctx, db)
	if long, behind := copiesOf(t, db, repairedDocument, "second"), copiesOf(t, db, documentBehind, "second"); long != 8 || behind != 1 {
		t.Errorf("after several passes %d copies of the long owner and %d of the one behind are repaired, want 8 and 1", long, behind)
	}
}

func TestAPassLeavesAnOwnerThatAnotherServerFinished(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 20)
	slowCopies(t, ctx, db, "0.1", "")
	type result struct {
		repaired int
		err      error
	}
	ended := make(chan result, 1)
	go func() {
		repaired, err := meaningVectorOwnerRepairs{pool: db.Pool, clock: clock.Real(), hold: time.Millisecond, turn: 10 * time.Second, pass: 10 * time.Second}.run(ctx, 1)
		ended <- result{repaired, err}
	}()
	testwait.Until(t, "the pass to begin the owner", func() (int, bool) {
		copies := copiesOf(t, db, repairedDocument, "second")
		return copies, copies != 0
	})
	execFixture(t, ctx, db, "finish the owner on another server", `delete from meaning_vectors_owner_repairs`)
	written := copiesOf(t, db, repairedDocument, "second")
	if written >= 20 {
		t.Fatalf("control: the pass had written %d of 20 copies when another server finished the owner, want it in the middle", written)
	}
	if pass := testwait.Receive(t, "the pass whose owner is finished", ended); pass.err != nil || pass.repaired != 1 {
		t.Errorf("the pass whose owner another server finished ends with %d owners done, %v; want 1, not an owner that it waits for", pass.repaired, pass.err)
	}
	if copies := copiesOf(t, db, repairedDocument, "second"); copies != written {
		t.Errorf("the pass wrote %d copies after another server had finished the owner, want none", copies-written)
	}
}

func TestAnEntryGoesLastWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	const holdKey = "7815264099346"
	for _, cancels := range []bool{false, true} {
		t.Run(map[bool]string{false: "and the next claim fails", true: "with the pass"}[cancels], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 2)
			seedOwnerToRepair(t, ctx, db, documentBehind, 1)
			seedOwnerToRepair(t, ctx, db, documentLast, 1)
			entries := func() string {
				var entries string
				if err := db.Pool.QueryRow(ctx, `select string_agg(id || ' ' || owner_id, ', ' order by id) from meaning_vectors_owner_repairs`).Scan(&entries); err != nil {
					t.Fatal(err)
				}
				return entries
			}
			before := entries()
			execFixture(t, ctx, db, "hold the second owner and let it fail", `create function public.fail_when_let_go() returns trigger language plpgsql as $$ begin
					perform set_config('lock_timeout', '0', true);
					perform pg_advisory_xact_lock(`+holdKey+`);
					raise exception 'this vector cannot be copied';
				end $$;
				create trigger fail_when_let_go before insert on public.meaning_vectors for each row when (new.owner_id = '`+documentBehind+`') execute function public.fail_when_let_go()`)
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			readerSQL(t, holder, `select pg_advisory_xact_lock(`+holdKey+`)`)
			hidden, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hidden.Rollback(context.WithoutCancel(ctx)) }()
			pass, cancel := context.WithCancel(ctx)
			defer cancel()
			one, pid := unhurriedConnection(t, db)
			ended := make(chan error, 1)
			go func() {
				_, err := meaningVectorOwnerRepairs{pool: one, clock: clock.Real(), hold: time.Nanosecond, turn: time.Nanosecond, pass: time.Minute}.run(pass, 10)
				ended <- err
			}()
			if err, early := awaitBlockedBy(t, db, BackendPID(holder), pid, ended); early {
				t.Fatalf("the pass answers %v before it stands in the second owner's turn", err)
			}
			if cancels {
				cancel()
			} else {
				if _, err := hidden.Exec(ctx, `set local track_activities = off`); err != nil {
					t.Skipf("cannot disable tracking to make a claim fail: %v", err)
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := testwait.Receive(t, "the pass", ended); err == nil || errors.Is(err, ErrMeaningVectorOwnerRepairStatisticsUnavailable) == cancels {
				t.Errorf("the pass answers %v, want the error that ended it", err)
			}
			if queued, want := queuedOwners(t, ctx, db), []string{documentLast, repairedDocument, documentBehind}; !slices.Equal(queued, want) {
				t.Errorf("after the pass the queue is %q, want each owner that had a turn last: %q", queued, want)
			}
			if after := entries(); after != before {
				t.Errorf("after the pass the entries are %s, want them to keep their ids: %s", after, before)
			}
		})
	}
}

func TestARepairStartsNoStatementAfterItsCallersDeadline(t *testing.T) {
	t.Parallel()
	kept, unfinishedLast := []string{repairedDocument, documentBehind}, []string{documentBehind, repairedDocument}
	for _, test := range []struct {
		name           string
		deadline, copy time.Duration
		queue          []string
		cutOff         bool
	}{
		{name: "and puts an unfinished owner last before it", deadline: 6 * time.Second, copy: 2 * time.Second, queue: unfinishedLast},
		{name: "when one statement runs past it", deadline: 6 * time.Second, copy: 7 * time.Second, queue: kept, cutOff: true},
		{name: "and has its own end long before it", deadline: time.Hour, copy: 11 * time.Second, queue: unfinishedLast, cutOff: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 8)
			seedOwnerToRepair(t, ctx, db, documentBehind, 8)
			passClock := clocktest.New(time.Unix(0, 0))
			deadline := passClock.Now().Add(test.deadline)
			var copies int
			var late []string
			pool := tracedPool(t, db, func(sql string) {
				if !passClock.Now().Before(deadline) && sql != "rollback" {
					late = append(late, sql)
				}
				if strings.Contains(sql, writeOfACopy) {
					copies++
					passClock.Advance(test.copy)
				}
			})
			pass, stop := passClock.WithDeadline(ctx, deadline)
			defer stop()
			_, err := meaningVectorOwnerRepairs{pool: pool, clock: passClock, turn: time.Second, pass: 7500 * time.Millisecond}.runBefore(pass, deadline, 10)
			if passEnded := test.deadline < meaningVectorOwnerRepairTime; test.cutOff != errors.Is(err, context.DeadlineExceeded) || passEnded != errors.Is(err, ErrSweepCutoff) {
				t.Errorf("the pass answers %v; want context.DeadlineExceeded = %t and ErrSweepCutoff = %t", err, test.cutOff, passEnded)
			}
			if copies == 0 || len(late) != 0 {
				t.Errorf("the pass began %d copies, and after its caller's deadline it started %q; want some copies and no statement", copies, late)
			}
			if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, test.queue) {
				t.Errorf("after the pass the queue is %q, want %q", queued, test.queue)
			}
		})
	}
	t.Run("and none at all with too little time for a turn", func(t *testing.T) {
		t.Parallel()
		db := openLabelTestStore(t)
		ctx := testwait.Context(t)
		seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
		var started []string
		pool := tracedPool(t, db, func(sql string) { started = append(started, sql) })
		pass, stop := context.WithTimeout(ctx, 4*time.Second)
		defer stop()
		if n, err := RepairMeaningVectorOwners(pass, pool, 10); !errors.Is(err, ErrSweepCutoff) || n != 0 || len(started) != 0 {
			t.Errorf("a pass 4 s before its caller's deadline: %d owners, %v, and the statements %q; want ErrSweepCutoff alone", n, err, started)
		}
		if n, err := RepairMeaningVectorOwners(ctx, pool, 10); err != nil || n != 1 {
			t.Errorf("control: a pass with time enough: %d owners, %v; want 1", n, err)
		}
	})
}
