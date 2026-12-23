package api

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A pass that reaches its cutoff still answers the statement failure a run met before it
// (sweepPassError). Once the pass's deadline ends its context, the going sweep joins its runs'
// failures with the context's error (eachGoingRun) and then joins its two steps' errors
// (sweepGoingRequests), and the pass drops only the stop from that join. A stop with no failure
// beside it still answers nil, and a wrap of one error around a join of a failure and the stop is
// answered whole.
func TestAPassStoppedAtItsCutoffStillAnswersARunsStatementFailure(t *testing.T) {
	t.Parallel()
	t.Run("the going sweep", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ctx := t.Context()
		// Two overdue runs, which the sweep reads oldest first (goingOverdueRuns): the first one's
		// frame write fails, and the pass reaches its cutoff before the second.
		var failing, next string
		for _, run := range []struct {
			id      *string
			overdue float64
		}{{&failing, 2}, {&next, 1}} {
			if err := database.Pool.QueryRow(ctx, `
				insert into going_requests (author, project, words, ends_at)
				values ('{"kind":"user","id":"alice"}', 'OPEN', 'answer this', now() - make_interval(secs => $1))
				returning id::text`, run.overdue).Scan(run.id); err != nil {
				t.Fatalf("record an overdue run: %v", err)
			}
		}
		// The first run's frame row fails as the role's statement_timeout fails a statement.
		if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
			create function going_sweep_test_time_out() returns trigger language plpgsql as $$
			begin
				raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
			end $$;
			create trigger going_sweep_test_time_out before insert on going_events for each row
				when (new.request_id = '%s') execute function going_sweep_test_time_out()`, failing)); err != nil {
			t.Fatalf("make the first run's frame write time out: %v", err)
		}
		ticks := clocktest.New(time.Now())
		cutoff := &cutoffAtStatementTimeout{ticks: ticks}
		pass, stop := withSweepCutoff(ctx, ticks, MaintenanceSweepInterval)
		defer stop()
		swept := sweepGoingRequests(pass, storetest.Traced(t, database.Pool, cutoff, nil), nil)
		if !cutoff.crossed.Load() || !errors.Is(swept, context.DeadlineExceeded) {
			t.Fatalf("the sweep answered %v, and a timed-out statement moved the pass to its cutoff: %t; "+
				"want the run's failure joined with the pass's stop", swept, cutoff.crossed.Load())
		}
		var timedOut *pgconn.PgError
		if err := sweepPassError(pass, swept); !errors.As(err, &timedOut) || timedOut.Code != "57014" || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the pass answered %v of the sweep's %q; want the run's statement failure (57014) without the pass's stop", err, swept)
		}
		var frames int
		if err := database.Pool.QueryRow(ctx, `select count(*) from going_events where request_id = $1::uuid`, next).Scan(&frames); err != nil {
			t.Fatalf("read the frames of the run after the failed one: %v", err)
		}
		if frames != 0 {
			t.Errorf("the run after the failed one holds %d frames; want none, since the pass stopped at its cutoff before it", frames)
		}
	})
	t.Run("each shape of a stop", func(t *testing.T) {
		t.Parallel()
		ticks := clocktest.New(time.Now())
		pass, stop := withSweepCutoff(t.Context(), ticks, MaintenanceSweepInterval)
		defer stop()
		ticks.Advance(MaintenanceSweepInterval)
		ended := pass.Err()
		if ended == nil {
			t.Fatal("the pass's context has not ended at its cutoff")
		}
		refused := func(read string) error { return fmt.Errorf("%s: %w", read, ended) }
		pastTheHour := errors.Join(refused("read the runs past the hour"), refused("read the runs past the hour whose rows are gone"))
		for _, shape := range []struct {
			name string
			err  error
		}{
			{"the cutoff's error", errSweepCutoff},
			{"the context's error", ended},
			{"a read the ended pass refused", refused("read the overdue runs")},
			{"a join of stops alone", errors.Join(errSweepCutoff, ended)},
			{"the going sweep's stops alone", errors.Join(errors.Join(ended), pastTheHour)},
			{"a wrap of a join of stops alone", fmt.Errorf("end the overdue runs: %w", errors.Join(errSweepCutoff, ended))},
		} {
			if err := sweepPassError(pass, shape.err); err != nil {
				t.Errorf("%s answered %v; want nil, the pass's stop alone", shape.name, err)
			}
		}
		failure := &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}
		if err := sweepPassError(pass, failure); err != failure {
			t.Errorf("a failure with no stop answered %v; want it as it is", err)
		}
		if err := sweepPassError(pass, errors.Join(errors.Join(failure, ended), pastTheHour)); !errors.Is(err, failure) || errors.Is(err, ended) {
			t.Errorf("the going sweep's failure beside its stops answered %v; want the failure without the stop", err)
		}
		wrapped := fmt.Errorf("end the overdue runs: %w", errors.Join(failure, ended))
		if err := sweepPassError(pass, wrapped); err != wrapped {
			t.Errorf("a wrap of a join of a failure and the stop answered %v; want it whole", err)
		}
	})
}

// cutoffAtStatementTimeout moves the pass's clock to its cutoff the moment a statement of a batch
// fails with SQLSTATE 57014, as the role's statement_timeout fails one, so the pass's deadline ends
// its context after that run and before the next. It reads batches alone (pgx.BatchTracer): a
// frame's value tuple and its row are written in one (appendGoingEvent).
type cutoffAtStatementTimeout struct {
	ticks   *clocktest.Fake
	crossed atomic.Bool
}

func (c *cutoffAtStatementTimeout) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (c *cutoffAtStatementTimeout) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *cutoffAtStatementTimeout) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c *cutoffAtStatementTimeout) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	var timedOut *pgconn.PgError
	if errors.As(data.Err, &timedOut) && timedOut.Code == "57014" && c.crossed.CompareAndSwap(false, true) {
		c.ticks.Advance(MaintenanceSweepInterval)
	}
}

func (c *cutoffAtStatementTimeout) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A settlement statement's 55P03 or 57014 is the pass's cutoff only once the cutoff is reached,
// since settlementTx bounds each statement by the time left (settlementBoundHit). The same codes
// while time is left come from another bound, such as the role's default statement_timeout on the
// comment read before the settlement, and stay failures the pass logs and goes past.
func TestASettlementTimeoutIsTheCutoffOnlyOnceTheCutoffIsReached(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		elapsed time.Duration
		err     error
		cutoff  bool
	}{
		{"a statement timeout with time left", time.Second, &pgconn.PgError{Code: "57014"}, false},
		{"a lock timeout with time left", time.Second, &pgconn.PgError{Code: "55P03"}, false},
		{"a statement timeout at the cutoff", MaintenanceSweepInterval, &pgconn.PgError{Code: "57014"}, true},
		{"a lock timeout at the cutoff", MaintenanceSweepInterval, &pgconn.PgError{Code: "55P03"}, true},
		{"the cutoff's own stop", time.Second, errSweepCutoff, true},
		{"another failure at the cutoff", MaintenanceSweepInterval, &pgconn.PgError{Code: "23505"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ticks := clocktest.New(time.Now())
			pass, stop := withSweepCutoff(t.Context(), ticks, MaintenanceSweepInterval)
			defer stop()
			ticks.Advance(row.elapsed)
			if got := settlementBoundHit(pass, fmt.Errorf("load the comment: %w", row.err)); got != row.cutoff {
				t.Errorf("settlementBoundHit after %s of %s = %v, want %v", row.elapsed, MaintenanceSweepInterval, got, row.cutoff)
			}
		})
	}
}

// boundRecordingTx answers each Exec of a settlement and keeps its arguments; a settlement's
// before calls nothing else of pgx.Tx.
type boundRecordingTx struct {
	pgx.Tx
	args [][]any
}

func (r *boundRecordingTx) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	r.args = append(r.args, args)
	return pgconn.CommandTag{}, nil
}

// Each settlement statement's lock and statement bounds are the time left before the cutoff, in
// whole milliseconds rounded up, so a bound fires at or after the cutoff, where settlementBoundHit
// reads it as the cutoff. Rounded down, the 1.5 ms row would set 1 and fire before it.
func TestASettlementBoundIsTheTimeLeftRoundedUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		left time.Duration
		ms   string
	}{
		{1500 * time.Microsecond, "2"},
		{time.Millisecond, "1"},
		{time.Nanosecond, "1"},
		{1999 * time.Millisecond, "1999"},
	} {
		ticks := clocktest.New(time.Now())
		recorded := &boundRecordingTx{}
		settlement := &settlementTx{Tx: recorded, cutoff: sweepCutoff{clock: ticks, at: ticks.Now().Add(row.left)}}
		if err := settlement.before(t.Context()); err != nil {
			t.Fatalf("before with %s left: %v", row.left, err)
		}
		if len(recorded.args) != 1 || len(recorded.args[0]) != 1 || recorded.args[0][0] != row.ms {
			t.Errorf("before with %s left set the bounds %v, want [[%s]]", row.left, recorded.args, row.ms)
		}
	}
}
