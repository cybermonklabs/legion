//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestAPassStoppedAtItsCutoffStillAnswersARunsStatementFailure(t *testing.T) {
	t.Parallel()
	t.Run("the going sweep", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ctx := t.Context()
		var failing, next string
		for _, run := range []struct {
			id      *string
			overdue float64
		}{{&failing, 2}, {&next, 1}} {
			facts.Row(t, database.Pool, run.id, `
				insert into going_requests (author, project, words, ends_at)
				values ('{"kind":"user","id":"alice"}', 'OPEN', 'answer this', now() - make_interval(secs => $1))
				returning id::text`, run.overdue)
		}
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
		pass, stop := core.WithSweepCutoffForTest(ctx, ticks, usecases.MaintenanceSweepInterval)
		defer stop()
		swept := going.SweepGoingRequestsForTest(pass, storetest.Traced(t, database.Pool, cutoff, nil), nil)
		if !cutoff.crossed.Load() || !errors.Is(swept, context.DeadlineExceeded) {
			t.Fatalf("the sweep answered %v, and a timed-out statement moved the pass to its cutoff: %t; "+
				"want the run's failure joined with the pass's stop", swept, cutoff.crossed.Load())
		}
		if err := core.SweepPassErrorForTest(pass, swept); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the pass answered %v of the sweep's %q; want the run's statement failure (%s) without the pass's stop", err, swept, pgerrcode.QueryCanceled)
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
		pass, stop := core.WithSweepCutoffForTest(t.Context(), ticks, usecases.MaintenanceSweepInterval)
		defer stop()
		ticks.Advance(usecases.MaintenanceSweepInterval)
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
			{"the cutoff's error", core.ErrSweepCutoffForTest},
			{"the context's error", ended},
			{"a read the ended pass refused", refused("read the overdue runs")},
			{"a join of stops alone", errors.Join(core.ErrSweepCutoffForTest, ended)},
			{"the going sweep's stops alone", errors.Join(errors.Join(ended), pastTheHour)},
			{"a wrap of a join of stops alone", fmt.Errorf("end the overdue runs: %w", errors.Join(core.ErrSweepCutoffForTest, ended))},
		} {
			if err := core.SweepPassErrorForTest(pass, shape.err); err != nil {
				t.Errorf("%s answered %v; want nil, the pass's stop alone", shape.name, err)
			}
		}
		failure := &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}
		if err := core.SweepPassErrorForTest(pass, failure); err != failure {
			t.Errorf("a failure with no stop answered %v; want it as it is", err)
		}
		if err := core.SweepPassErrorForTest(pass, errors.Join(errors.Join(failure, ended), pastTheHour)); !errors.Is(err, failure) || errors.Is(err, ended) {
			t.Errorf("the going sweep's failure beside its stops answered %v; want the failure without the stop", err)
		}
		wrapped := fmt.Errorf("end the overdue runs: %w", errors.Join(failure, ended))
		if err := core.SweepPassErrorForTest(pass, wrapped); err != wrapped {
			t.Errorf("a wrap of a join of a failure and the stop answered %v; want it whole", err)
		}
	})
}

//nolint:paralleltest // it swaps the default logger (apitest.CaptureLog, logtest.SetDefault).
func TestASweepIsNamedOnlyWhereTheEndOfItsPassStoppedIt(t *testing.T) {
	failure := errors.New("the statement failed")
	own := core.OwnTimeErrorForTest(fmt.Errorf("claim: %w", context.DeadlineExceeded))
	for _, test := range []struct {
		name     string
		shutdown bool
		err      error
		named    bool
		left     error
	}{
		{name: "the cutoff", err: core.ErrSweepCutoffForTest, named: true},
		{name: "a read that a shutdown stopped", shutdown: true, err: fmt.Errorf("read: %w", context.Canceled)},
		{name: "a step that ran out of its own time", err: own, left: own},
		{name: "a wrap of such a step", err: fmt.Errorf("sweep: %w", own), left: own},
		{name: "such a step beside another failure", err: errors.Join(own, failure), left: failure},
		{name: "such a step beside the pass's stop", err: errors.Join(own, context.DeadlineExceeded), named: true, left: own},
		{name: "a wrap of such a step beside the pass's stop", err: fmt.Errorf("sweep: %w", errors.Join(own, core.ErrSweepCutoffForTest)), named: true, left: own},
	} {
		t.Run(test.name, func(t *testing.T) {
			ticks := clocktest.New(time.Now())
			process, shutDown := context.WithCancel(t.Context())
			defer shutDown()
			pass, stop := core.WithSweepCutoffForTest(process, ticks, usecases.MaintenanceSweepInterval)
			defer stop()
			if test.shutdown {
				shutDown()
			} else {
				ticks.Advance(usecases.MaintenanceSweepInterval)
			}
			logged := apitest.CaptureLog(t)
			if err := core.SweepFailure(pass, "claims", test.err); !errors.Is(err, test.left) {
				t.Errorf("the sweep's %q leaves the failure %v, want %v", test.err, err, test.left)
			}
			var want []string
			if test.named {
				want = []string{"claims"}
			}
			if named := apitest.SweepsCutOff(t, logged); !slices.Equal(named, want) {
				t.Errorf("the log names the cut-off sweeps %q, want %q", named, want)
			}
		})
	}
}

func TestAGoingSweepAtItsCutoffSaysSoWhileItsContextLives(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	failure := errors.New("the run failed")
	for _, test := range []struct {
		name  string
		taken int
	}{
		{"before the read of its runs", 0},
		{"between two runs", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ticks := clocktest.New(time.Now())
			pass := context.WithValue(t.Context(), core.SweepCutoffKey{},
				core.SweepCutoff{Clock: ticks, At: ticks.Now().Add(usecases.MaintenanceSweepInterval)})
			if test.taken == 0 {
				ticks.Advance(usecases.MaintenanceSweepInterval)
			}
			taken := 0
			err := going.EachGoingRunForTest(pass, database.Pool, "read two runs", `select id::text from generate_series(1, 2) id`, nil, func(string) error {
				taken++
				ticks.Advance(usecases.MaintenanceSweepInterval)
				return failure
			})
			if taken != test.taken || !errors.Is(err, core.ErrSweepCutoffForTest) || errors.Is(err, failure) != (taken != 0) {
				t.Errorf("the sweep took %d runs and answered %v; want %d, its cutoff, and the failure of each run it took", taken, err, test.taken)
			}
		})
	}
}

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
	if store.ReadSQLState(data.Err).Is(pgerrcode.QueryCanceled) && c.crossed.CompareAndSwap(false, true) {
		c.ticks.Advance(usecases.MaintenanceSweepInterval)
	}
}

func (c *cutoffAtStatementTimeout) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestASettlementTimeoutIsTheCutoffOnlyOnceTheCutoffIsReached(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		elapsed time.Duration
		err     error
		cutoff  bool
		left    bool
	}{
		{"a statement timeout with time left", time.Second, &pgconn.PgError{Code: pgerrcode.QueryCanceled}, false, false},
		{"a cancelled statement with time left once the pass's caller left", time.Second, &pgconn.PgError{Code: pgerrcode.QueryCanceled}, true, true},
		{"a lock timeout with time left", time.Second, &pgconn.PgError{Code: pgerrcode.LockNotAvailable}, false, false},
		{"a statement timeout at the cutoff", usecases.MaintenanceSweepInterval, &pgconn.PgError{Code: pgerrcode.QueryCanceled}, true, false},
		{"a lock timeout at the cutoff", usecases.MaintenanceSweepInterval, &pgconn.PgError{Code: pgerrcode.LockNotAvailable}, true, false},
		{"the cutoff's own stop", time.Second, core.ErrSweepCutoffForTest, true, false},
		{"another failure at the cutoff", usecases.MaintenanceSweepInterval, &pgconn.PgError{Code: pgerrcode.UniqueViolation}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ticks := clocktest.New(time.Now())
			pass, stop := core.WithSweepCutoffForTest(t.Context(), ticks, usecases.MaintenanceSweepInterval)
			defer stop()
			ticks.Advance(row.elapsed)
			if row.left {
				stop()
			}
			if got := conversations.SettlementBoundHitForTest(pass, fmt.Errorf("load the comment: %w", row.err)); got != row.cutoff {
				t.Errorf("settlementBoundHit after %s of %s = %v, want %v", row.elapsed, usecases.MaintenanceSweepInterval, got, row.cutoff)
			}
		})
	}
}

type boundRecordingTx struct {
	pgx.Tx
	args [][]any
}

func (r *boundRecordingTx) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	r.args = append(r.args, args)
	return pgconn.CommandTag{}, nil
}

func TestASettlementThatItsOwnLimitStopsIsNotTheEndOfThePass(t *testing.T) {
	t.Parallel()
	ticks := clocktest.New(time.Now())
	pass, stop := core.WithSweepCutoffForTest(t.Context(), ticks, usecases.MaintenanceSweepInterval)
	defer stop()
	settlement := conversations.NewSettlementTxForTest(core.SettlementTxFieldsForTest{Tx: &boundRecordingTx{}, Cutoff: *core.NewSweepCutoffForTest(core.SweepCutoffFieldsForTest{Clock: ticks, At: ticks.Now().Add(usecases.MaintenanceSweepInterval)})})
	work, end := context.WithCancel(pass)
	end()
	err := conversations.SettlementTxBeforeForTest(settlement, work)
	if !errors.Is(err, context.Canceled) || conversations.SettlementBoundHitForTest(pass, err) {
		t.Errorf("before in a settlement that its limit stopped = %v, taken for the end of the pass: %t; want context.Canceled, and a pass that goes on", err, conversations.SettlementBoundHitForTest(pass, err))
	}
}

// A settlement's statement_timeout is the time left in its pass, rounded up to a whole
// millisecond, and so is its lock_timeout unless the settlement's lock bound is shorter.
func TestASettlementBoundIsTheTimeLeftRoundedUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		left, lockBound time.Duration
		lock, statement string
	}{
		{1500 * time.Microsecond, 0, "2", "2"},
		{time.Millisecond, 0, "1", "1"},
		{time.Nanosecond, 0, "1", "1"},
		{1999 * time.Millisecond, 0, "1999", "1999"},
		{usecases.MaintenanceSweepInterval, conversations.WriteReceiptSettleLockWait, "500", "60000"},
		{1999 * time.Millisecond, 1500 * time.Microsecond, "2", "1999"},
		{300 * time.Millisecond, conversations.WriteReceiptSettleLockWait, "300", "300"},
	} {
		ticks := clocktest.New(time.Now())
		recorded := &boundRecordingTx{}
		settlement := conversations.NewSettlementTxForTest(core.SettlementTxFieldsForTest{Tx: recorded, Cutoff: *core.NewSweepCutoffForTest(core.SweepCutoffFieldsForTest{Clock: ticks, At: ticks.Now().Add(row.left)})})
		if row.lockBound > 0 {
			if err := conversations.BoundSettlementLocksForTest(t.Context(), settlement, row.lockBound); err != nil {
				t.Fatalf("bound the locks at %s: %v", row.lockBound, err)
			}
		}
		if err := conversations.SettlementTxBeforeForTest(settlement, t.Context()); err != nil {
			t.Fatalf("before with %s left: %v", row.left, err)
		}
		if want := []any{row.lock, row.statement}; len(recorded.args) != 1 || !slices.Equal(recorded.args[0], want) {
			t.Errorf("before with %s left and locks bound at %s set the bounds %v, want [%v]", row.left, row.lockBound, recorded.args, want)
		}
	}
}
