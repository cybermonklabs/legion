package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

type observedConn struct{ conn *pgx.Conn }

func (c observedConn) Conn() *pgx.Conn { return c.conn }

// Under census, each of a statement's two lock samples runs on the statement's connection without
// the statement's cancellation. A deadline or a cancel that ends inside a sample would otherwise make
// pgx close that connection, so the census would change the outcome of the statement it observes:
// the statement would fail `conn closed` before the sample, or the transaction's next statement
// after it. Here each sample outlasts the statement's context: the statement answers its own
// result (its own deadline, for the sample before it), the connection stays open, and the
// transaction goes on. A sample that fails is reported to the census naming its statement, and
// the statement is left unobserved.
func TestACensusSampleLeavesTheStatementItObservesItsOwnResult(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const statement = "select 1"
	const outlast = "select pg_sleep(0.5)"

	type run struct {
		statementErr error
		observed     []*txrecord.Observation
		failures     []error
		conn         *pgx.Conn
		tx           pgx.Tx
	}
	observe := func(t *testing.T, statementCtx context.Context, sample func(context.Context, *pgx.Conn, int) error) run {
		t.Helper()
		ctx := t.Context()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { tx.Rollback(context.Background()) })
		r := run{tx: tx, conn: InnerConnForTest(tx)}
		samples := 0
		census := &txrecord.Census{
			Record: func(_ txrecord.Statement, observation *txrecord.Observation) {
				r.observed = append(r.observed, observation)
			},
			Sample: func(sampleCtx context.Context, conn *pgx.Conn) (bool, []txrecord.Lock, error) {
				samples++
				return false, nil, sample(sampleCtx, conn, samples)
			},
			Failed: func(failed txrecord.Statement, err error) {
				if failed.SQL != statement {
					t.Errorf("a failed sample names %q, want the statement it observed, %q", failed.SQL, statement)
				}
				r.failures = append(r.failures, err)
			},
		}
		observation := observeStatement(census, statementCtx, observedConn{r.conn}, RanStatement{SQL: statement})
		tag, err := r.conn.Exec(statementCtx, statement)
		r.statementErr = observation.finish(tag, err)
		return r
	}
	goesOn := func(t *testing.T, r run) {
		t.Helper()
		if r.conn.IsClosed() {
			t.Fatalf("the observed statement's connection is closed")
		}
		var two int
		if err := r.tx.QueryRow(t.Context(), "select 2").Scan(&two); err != nil || two != 2 {
			t.Fatalf("the transaction's next statement = %d, %v; want 2 on the connection the sample left open", two, err)
		}
	}

	t.Run("a deadline inside the sample before the statement", func(t *testing.T) {
		t.Parallel()
		statementCtx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		r := observe(t, statementCtx, func(ctx context.Context, conn *pgx.Conn, sample int) error {
			if sample == 1 {
				_, err := conn.Exec(ctx, outlast)
				return err
			}
			return nil
		})
		if !errors.Is(r.statementErr, context.DeadlineExceeded) || strings.Contains(r.statementErr.Error(), "conn closed") {
			t.Fatalf("the statement answered %v, want its own deadline and not a closed connection", r.statementErr)
		}
		if len(r.failures) != 0 {
			t.Fatalf("the samples failed: %v", r.failures)
		}
		goesOn(t, r)
	})

	t.Run("a cancel inside the sample after the statement", func(t *testing.T) {
		t.Parallel()
		statementCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := observe(t, statementCtx, func(ctx context.Context, conn *pgx.Conn, sample int) error {
			if sample == 2 {
				stop := time.AfterFunc(20*time.Millisecond, cancel)
				defer stop.Stop()
				_, err := conn.Exec(ctx, outlast)
				return err
			}
			return nil
		})
		if r.statementErr != nil {
			t.Fatalf("the statement answered %v, want its own success", r.statementErr)
		}
		if len(r.failures) != 0 || len(r.observed) != 1 || r.observed[0] == nil || r.observed[0].Command != "SELECT 1" {
			t.Fatalf("the census recorded %v and failures %v, want the statement's one observation", r.observed, r.failures)
		}
		goesOn(t, r)
	})

	t.Run("a sample that fails", func(t *testing.T) {
		t.Parallel()
		refused := errors.New("the sample was refused")
		r := observe(t, t.Context(), func(context.Context, *pgx.Conn, int) error { return refused })
		if r.statementErr != nil {
			t.Fatalf("the statement answered %v, want its own success", r.statementErr)
		}
		if len(r.failures) != 1 || !errors.Is(r.failures[0], refused) || len(r.observed) != 0 {
			t.Fatalf("the census got failures %v and observations %v, want the one failure and no observation", r.failures, r.observed)
		}
	})
}
