package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it replaces the process-wide logger to read the warning.
func TestAnUnfinishedRepairGoesToTheEndAndBlamesNoTransaction(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 8)
	seedOwnerToRepair(t, ctx, db, documentBehind, 1)
	execFixture(t, ctx, db, "age both entries", `update meaning_vectors_owner_repairs set queued_at = clock_timestamp() - interval '11 minutes'`)
	slowCopies(t, ctx, db, "0.3", "")
	repairs := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Millisecond, turn: time.Millisecond, pass: 700 * time.Millisecond}
	if n, err := repairs.run(ctx, 1); err != nil || n != 0 {
		t.Fatalf("a short pass: repaired %d, %v; want the long owner begun and not done", n, err)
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
		repaired, err := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Millisecond, turn: 10 * time.Second, pass: 10 * time.Second}.run(ctx, 1)
		ended <- result{repaired, err}
	}()
	testwait.Until(t, "the pass to begin the owner", func() (int, bool) {
		copies := copiesOf(t, db, repairedDocument, "second")
		return copies, copies != 0
	})
	execFixture(t, ctx, db, "finish the owner on another server", `delete from meaning_vectors_owner_repairs`)
	if pass := testwait.Receive(t, "the pass whose owner is finished", ended); pass.err != nil || pass.repaired != 1 {
		t.Errorf("the pass whose owner another server finished ends with %d owners done, %v; want 1, not an owner that it waits for", pass.repaired, pass.err)
	}
}

func TestAnEntryGoesLastWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	const holdKey, documentLast = "7815264099346", "33333333-3333-4333-8333-333333333333"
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
			ended := make(chan error, 1)
			go func() {
				_, err := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Nanosecond, turn: time.Nanosecond, pass: time.Minute}.run(pass, 10)
				ended <- err
			}()
			testwait.Until(t, "the pass to stand in the second owner's turn", func() (int, bool) {
				waiting := repairCount(t, db, `select count(*) from pg_stat_activity where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, int(holder.Conn().PgConn().PID()))
				return waiting, waiting != 0
			})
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
