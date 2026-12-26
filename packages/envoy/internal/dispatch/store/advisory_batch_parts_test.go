package store

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func TestARegistryLiftSpansWriteBatchPartsWithoutBuildingLaterArgumentsEarly(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var batch WriteBatch
	queue := func(sql string) { batch.Queue("lift a multi-part wait", sql) }
	restore := advisorystore.QueueLift(&batch.batch, queue)
	const items = 3
	payload := strings.Repeat("x", sendBound+1)
	built, called := 0, 0
	for i := range items {
		batch.QueueBuilt("read one part", "select length($1::text), $2::int", func() ([]any, error) {
			if i == 2 && called == 0 {
				return nil, errors.New("the third arguments were built before the first part answered")
			}
			built++
			return []any{payload, i}, nil
		}).QueryRow(func(row pgx.Row) error {
			var length, ordinal int
			if err := row.Scan(&length, &ordinal); err != nil {
				return err
			}
			if length != len(payload) || ordinal != called {
				t.Fatalf("part result %d, %d, want %d, %d", length, ordinal, len(payload), called)
			}
			called++
			return nil
		})
	}
	restore()
	if err := batch.Send(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if built != items || called != items {
		t.Fatalf("built %d and answered %d items, want %d", built, called, items)
	}
	var restored, original string
	if err := tx.QueryRow(ctx, "show statement_timeout").Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "select current_setting('dispatch.default_statement_timeout')").Scan(&original); err != nil {
		t.Fatal(err)
	}
	if restored != original {
		t.Fatalf("statement_timeout %q, want original %q after the final part", restored, original)
	}
}

func TestAWriteBatchQueueLockWaitStillChecksEveryInteriorArgument(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var observed []RanStatement
	tx.(*classedTx).state.observer = func(statement RanStatement) { observed = append(observed, statement) }
	var batch WriteBatch
	batch.QueueLockWait("refuse an arbitrary rewriter", "select 1", pgx.NamedArgs{"unused": 1})
	var refused *RefusedMethodError
	if err := batch.Send(ctx, tx); !errors.As(err, &refused) {
		t.Fatalf("send returned %v, want rewriter refusal", err)
	}
	if len(observed) != 0 {
		t.Fatalf("refused arguments recorded physical work: %+v", observed)
	}
	if status := TxStatus(tx); status != 'T' {
		t.Fatalf("refused arguments changed transaction status to %q", status)
	}
}

func TestRegistryFaultReplacementKeepsItsPhysicalOrdinalAndLaterCallbackRules(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx, attempt := WithAttempt(t.Context())
	if err := attempt.SetConflictFault(ConflictFault{Place: BeforeStatement, SQLState: "40001", Statement: "pg_try_advisory_xact_lock"}); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var calls []int
	var batch pgx.Batch
	batch.Queue("select 1").Exec(func(pgconn.CommandTag) error { calls = append(calls, 1); return nil })
	var locks advisorystore.Batch
	locks.Queue(&batch, advisorystore.TryBuildAnnounce())
	batch.Queue("select 2").Exec(func(pgconn.CommandTag) error { calls = append(calls, 2); return nil })
	if err := locks.Send(ctx, tx, &batch).Close(); !ReadSQLState(err).Is("40001") {
		t.Fatalf("faulted batch returned %v, want 40001", err)
	}
	if !attempt.ConflictFaultFired() || !slices.Equal(calls, []int{1}) {
		t.Fatalf("fault fired %t, callbacks %v, want only the callback before the replaced take", attempt.ConflictFaultFired(), calls)
	}
}

func TestWriteBatchRefusesNestedRegistrySpansBeforePartitioning(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	var writes atomic.Int64
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	config.ConnConfig.TLSConfig = nil
	for _, fallback := range config.ConnConfig.Fallbacks {
		fallback.TLSConfig = nil
	}
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &registryRefusalWire{Conn: conn, writes: &writes}, nil
	}
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := NewPool(opened)
	defer pool.Close()
	for _, shape := range []string{"waiting take", "tried take", "lift"} {
		for _, parted := range []bool{false, true} {
			name := shape + "/same part"
			size := 1
			if parted {
				name = shape + "/past sendBound"
				size = sendBound + 1
			}
			t.Run(name, func(t *testing.T) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if _, err := tx.Exec(ctx, StatementTimeoutSetting(2*RoleStatementTimeout)); err != nil {
					t.Fatal(err)
				}
				var before string
				if err := tx.QueryRow(ctx, "show statement_timeout").Scan(&before); err != nil {
					t.Fatal(err)
				}
				var batch WriteBatch
				queue := func(sql string) { batch.Queue("lift the outer wait", sql) }
				restore := advisorystore.QueueLift(&batch.batch, queue)
				built := false
				payload := strings.Repeat("x", size)
				batch.QueueBuilt("read a part's payload", "select length($1::text)", func() ([]any, error) {
					built = true
					return []any{payload}, nil
				})
				switch shape {
				case "waiting take":
					batch.queueAdvisory("nested waiting take", advisorystore.LockIssueRank("NESTED-LIFT"))
				case "tried take":
					batch.queueAdvisory("nested tried take", advisorystore.TryBuildAnnounce())
				case "lift":
					end := advisorystore.QueueLift(&batch.batch, queue)
					batch.Queue("nested row wait", "select 1")
					end()
				}
				restore()
				sent := writes.Load()
				if err := batch.Send(ctx, tx); err == nil || !strings.Contains(err.Error(), "malformed timeout-lift span") {
					t.Fatalf("nested %s returned %v, want a malformed span refusal", shape, err)
				}
				if got := writes.Load() - sent; got != 0 {
					t.Fatalf("malformed span made %d wire writes before refusal, want none", got)
				}
				if built {
					t.Fatal("malformed span built lazy arguments before refusal")
				}
				var after string
				if err := tx.QueryRow(ctx, "show statement_timeout").Scan(&after); err != nil {
					t.Fatal(err)
				}
				if after != before {
					t.Fatalf("refusal left statement_timeout %q, want unchanged %q", after, before)
				}
			})
		}
	}
}

type registryRefusalWire struct {
	net.Conn
	writes *atomic.Int64
}

func (c *registryRefusalWire) Write(p []byte) (int, error) {
	c.writes.Add(1)
	return c.Conn.Write(p)
}
