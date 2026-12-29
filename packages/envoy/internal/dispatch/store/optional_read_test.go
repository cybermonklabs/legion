package store

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

func TestOptionalReadConfigurationPreservesOrdinaryHooksAcrossCopies(t *testing.T) {
	t.Parallel()
	var pings, connects int
	config, err := pgxpool.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { pings++; return true }
	config.BeforeConnect = func(context.Context, *pgx.ConnConfig) error { connects++; return nil }
	ConfigureOptionalReadAdmission(config)
	config = config.Copy()
	ConfigureOptionalReadAdmission(config)
	ctx := context.Background()
	if !config.ShouldPing(ctx, pgxpool.ShouldPingParams{}) || config.BeforeConnect(ctx, config.ConnConfig) != nil || pings != 1 || connects != 1 {
		t.Fatalf("ordinary hooks changed: pings=%d connects=%d", pings, connects)
	}
	optional := context.WithValue(ctx, optionalReadAdmissionKey{}, true)
	if config.ShouldPing(optional, pgxpool.ShouldPingParams{IdleDuration: time.Hour}) || config.BeforeConnect(optional, config.ConnConfig) == nil || pings != 1 || connects != 1 {
		t.Fatalf("optional acquisition reached ordinary I/O hooks: pings=%d connects=%d", pings, connects)
	}
	plain, err := pgxpool.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	ConfigureOptionalReadAdmission(plain)
	if plain.ShouldPing(ctx, pgxpool.ShouldPingParams{IdleDuration: time.Second}) || !plain.ShouldPing(ctx, pgxpool.ShouldPingParams{IdleDuration: time.Second + time.Nanosecond}) {
		t.Fatal("ordinary default idle-ping policy changed")
	}
}

func TestOptionalReadRefusesUnconfiguredAndPreparationHooksWithoutAcquiring(t *testing.T) {
	t.Parallel()
	base := openTestStore(t)
	for _, hook := range []string{"unconfigured", "prepare", "before"} {
		t.Run(hook, func(t *testing.T) {
			t.Parallel()
			config := base.Pool.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 4, 0, 0
			var calls atomic.Int64
			if hook == "prepare" {
				config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) { calls.Add(1); return true, nil }
			}
			if hook == "before" {
				config.BeforeAcquire = func(context.Context, *pgx.Conn) bool { calls.Add(1); return true }
			}
			ConfigureOptionalReadAdmission(config)
			raw, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			pool := NewPoolWithConfiguredOptionalReads(raw)
			if hook == "unconfigured" {
				pool = NewPool(raw)
			}
			conn, err := raw.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			conn.Release()
			calls.Store(0)
			before := raw.Stat().AcquireCount()
			_, err = pool.BeginOptionalReadTx(t.Context(), t.Context())
			var refusal *OptionalReadAcquireError
			if !errors.As(err, &refusal) || calls.Load() != 0 || raw.Stat().AcquireCount() != before {
				t.Fatalf("optional refusal=%v calls=%d acquisitions=%d", err, calls.Load(), raw.Stat().AcquireCount()-before)
			}
			if _, err := pool.Exec(t.Context(), "select 1"); err != nil {
				t.Fatal(err)
			}
			if hook != "unconfigured" && calls.Load() != 1 {
				t.Fatalf("ordinary preparation hook calls=%d, want one", calls.Load())
			}
		})
	}
}

type optionalReadWire struct {
	net.Conn
	onWrite *atomic.Pointer[context.CancelFunc]
}

func (c optionalReadWire) Write(p []byte) (int, error) {
	if end := c.onWrite.Load(); end != nil {
		(*end)()
	}
	return c.Conn.Write(p)
}

// Each write to the server ends the admission window here, as I/O slower than the window would: an
// admission that pings is refused, and a BEGIN bound to the window fails.
func TestOptionalReadAdmissionDoesNoWireIO(t *testing.T) {
	t.Parallel()
	config := openTestStore(t).Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 51, 0, 0
	var endAdmission atomic.Pointer[context.CancelFunc]
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return optionalReadWire{Conn: conn, onWrite: &endAdmission}, nil
	}
	var ordinaryPings atomic.Int64
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { ordinaryPings.Add(1); return true }
	ConfigureOptionalReadAdmission(config)
	raw, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	pool := NewPoolWithConfiguredOptionalReads(raw)
	var refusal *OptionalReadAcquireError
	if _, err := pool.BeginOptionalReadTx(t.Context(), t.Context()); !errors.As(err, &refusal) || raw.Stat().TotalConns() != 0 {
		t.Fatalf("a cold pool answered %v and holds %d connections, want a refusal and none", err, raw.Stat().TotalConns())
	}

	backends := map[uint32]bool{}
	takeFour := func() {
		var held []*pgxpool.Conn
		defer func() {
			for _, conn := range held {
				conn.Release()
			}
		}()
		for range 4 {
			conn, err := raw.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, conn)
			backends[conn.Conn().PgConn().PID()] = true
		}
	}
	takeFour()
	pings, opened := ordinaryPings.Load(), raw.Stat().NewConnsCount()

	var transactions []pgx.Tx
	defer func() {
		for _, tx := range transactions {
			_ = tx.Rollback(context.Background())
		}
	}()
	for range 4 {
		admission, end := context.WithCancel(t.Context())
		endAdmission.Store(&end)
		tx, err := pool.BeginOptionalReadTx(t.Context(), admission)
		endAdmission.Store(nil)
		end()
		if err != nil {
			t.Fatalf("an admission with an idle connection: %v", err)
		}
		transactions = append(transactions, tx)
		var isolation, readOnly string
		if err := tx.QueryRow(t.Context(), "select current_setting('transaction_isolation'), current_setting('transaction_read_only')").Scan(&isolation, &readOnly); err != nil {
			t.Fatal(err)
		}
		if isolation != "repeatable read" || readOnly != "on" {
			t.Fatalf("the optional transaction is %s with read-only %s, want repeatable read and on", isolation, readOnly)
		}
	}
	if ordinaryPings.Load() != pings || raw.Stat().NewConnsCount() != opened || raw.Stat().AcquiredConns() != 4 {
		t.Fatalf("four admissions pinged %d times, opened %d connections and hold %d, want 0, 0 and 4",
			ordinaryPings.Load()-pings, raw.Stat().NewConnsCount()-opened, raw.Stat().AcquiredConns())
	}
	for _, tx := range transactions {
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	transactions = nil
	takeFour()
	if ordinaryPings.Load() != pings+4 || raw.Stat().NewConnsCount() != opened || len(backends) != 4 {
		t.Fatalf("four ordinary acquisitions pinged %d times, opened %d connections and saw %d backends, want 4, 0 and the same 4",
			ordinaryPings.Load()-pings, raw.Stat().NewConnsCount()-opened, len(backends))
	}
}

func TestOptionalReadKeepsABeginFailureRequired(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	ConfigureOptionalReadAdmission(config)
	raw, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	pool := NewPoolWithConfiguredOptionalReads(raw)
	var pid int32
	if err := pool.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var ended bool
	if err := database.Pool.QueryRow(t.Context(), "select pg_terminate_backend($1, 10000)", pid).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the idle connection's backend: %t, %v", ended, err)
	}
	var refusal *OptionalReadAcquireError
	if _, err := pool.BeginOptionalReadTx(t.Context(), t.Context()); err == nil || errors.As(err, &refusal) {
		t.Fatalf("BEGIN on an ended connection answered %v, want a failure that is no refused admission", err)
	}
}

func TestOptionalReadPreservesParentCancellationAndTransactionGuard(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := database.Pool.BeginOptionalReadTx(ctx, ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled optional read=%v", err)
	}
	ctx = poolguard.WithTransactionTracking(t.Context())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := database.Pool.BeginOptionalReadTx(ctx, ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("nested optional read=%v", err)
	}
}
