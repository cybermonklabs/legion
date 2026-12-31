//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
			if err := database.Pool.QueryRow(ctx, `
				insert into going_requests (author, project, words, ends_at)
				values ('{"kind":"user","id":"alice"}', 'OPEN', 'answer this', now() - make_interval(secs => $1))
				returning id::text`, run.overdue).Scan(run.id); err != nil {
				t.Fatalf("record an overdue run: %v", err)
			}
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
		pass, stop := core.WithSweepCutoffForTest(ctx, ticks, api.MaintenanceSweepInterval)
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
		pass, stop := core.WithSweepCutoffForTest(t.Context(), ticks, api.MaintenanceSweepInterval)
		defer stop()
		ticks.Advance(api.MaintenanceSweepInterval)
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
		c.ticks.Advance(api.MaintenanceSweepInterval)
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
		{"a statement timeout at the cutoff", api.MaintenanceSweepInterval, &pgconn.PgError{Code: pgerrcode.QueryCanceled}, true, false},
		{"a lock timeout at the cutoff", api.MaintenanceSweepInterval, &pgconn.PgError{Code: pgerrcode.LockNotAvailable}, true, false},
		{"the cutoff's own stop", time.Second, core.ErrSweepCutoffForTest, true, false},
		{"another failure at the cutoff", api.MaintenanceSweepInterval, &pgconn.PgError{Code: pgerrcode.UniqueViolation}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ticks := clocktest.New(time.Now())
			pass, stop := core.WithSweepCutoffForTest(t.Context(), ticks, api.MaintenanceSweepInterval)
			defer stop()
			ticks.Advance(row.elapsed)
			if row.left {
				stop()
			}
			if got := conversations.SettlementBoundHitForTest(pass, fmt.Errorf("load the comment: %w", row.err)); got != row.cutoff {
				t.Errorf("settlementBoundHit after %s of %s = %v, want %v", row.elapsed, api.MaintenanceSweepInterval, got, row.cutoff)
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
		settlement := conversations.NewSettlementTxForTest(core.SettlementTxFieldsForTest{Tx: recorded, Cutoff: *core.NewSweepCutoffForTest(core.SweepCutoffFieldsForTest{Clock: ticks, At: ticks.Now().Add(row.left)})})
		if err := conversations.SettlementTxBeforeForTest(settlement, t.Context()); err != nil {
			t.Fatalf("before with %s left: %v", row.left, err)
		}
		if len(recorded.args) != 1 || len(recorded.args[0]) != 1 || recorded.args[0][0] != row.ms {
			t.Errorf("before with %s left set the bounds %v, want [[%s]]", row.left, recorded.args, row.ms)
		}
	}
}
