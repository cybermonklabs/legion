package advisorystore_test

import (
	"context"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testpool"
)

// A store sender arms a timed part's write clock after pgx has deallocated the statements its
// connection invalidated. In exec mode a part's S is its first transport write after the clock is
// armed, so an earlier arming would start the part at the deallocation.
func TestAStorePoolArmsAPartsClockAfterTheInvalidatedStatementsAreDeallocated(t *testing.T) {
	t.Parallel()
	base := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if base == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL is not set")
	}
	config, err := testpool.ParseConfig(testdb.DatabaseOn(t, base, "", "dispatch_advisory"))
	if err != nil {
		t.Fatal("invalid advisory test database configuration")
	}
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	config.ConnConfig.StatementCacheCapacity = 16
	config.ConnConfig.TLSConfig = nil
	for _, fallback := range config.ConnConfig.Fallbacks {
		fallback.TLSConfig = nil
	}
	wire := new(sendExchange)
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return exchangeConn{Conn: conn, exchange: wire}, nil
	}
	advisorystore.TracePool(config)
	ctx := t.Context()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.QueryRow(ctx, "select 7304", pgx.QueryExecModeCacheStatement).Scan(new(int)); err != nil {
		t.Fatalf("cache the statement to invalidate: %v", err)
	}
	var failing pgx.Batch
	failing.Queue("select 7304")
	failing.Queue("select 1/0")
	if err := pool.SendBatch(ctx, &failing).Close(); err == nil {
		t.Fatal("the failing batch succeeded, so it invalidated no statement")
	}

	var batch pgx.Batch
	var locks advisorystore.Batch
	locks.Queue(&batch, advisorystore.TryBuildAnnounce())
	wire.watch(true)
	results := locks.Send(ctx, store.NewPool(pool), &batch)
	err = results.Close()
	wire.watch(false)
	if err != nil {
		t.Fatal(err)
	}
	first, answered := wire.first()
	if first != 'C' {
		t.Fatalf("the send's first write began with %q, want the Close of the invalidated statement", first)
	}
	if answered.IsZero() {
		t.Fatal("the deallocation read no server answer")
	}
	if start := advisorystore.PartStartForTest(results); start.IsZero() || start.Before(answered) {
		t.Errorf("S is %v, deallocation answered at %v; want a clock reading at the execution write after it", start, answered)
	}
}

type sendExchange struct {
	mu       sync.Mutex
	watching bool
	wrote    byte
	answered time.Time
}

func (e *sendExchange) watch(on bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.watching = on
}

func (e *sendExchange) first() (byte, time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.wrote, e.answered
}

type exchangeConn struct {
	net.Conn
	exchange *sendExchange
}

func (c exchangeConn) Write(b []byte) (int, error) {
	c.exchange.mu.Lock()
	if c.exchange.watching && c.exchange.wrote == 0 && len(b) > 0 {
		c.exchange.wrote = b[0]
	}
	c.exchange.mu.Unlock()
	return c.Conn.Write(b)
}

func (c exchangeConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.exchange.mu.Lock()
	if c.exchange.watching && n > 0 && c.exchange.answered.IsZero() {
		c.exchange.answered = time.Now()
	}
	c.exchange.mu.Unlock()
	return n, err
}
