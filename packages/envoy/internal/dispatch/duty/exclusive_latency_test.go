package duty_test

import (
	"bytes"
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type slowWrites struct {
	net.Conn
	slow    *atomic.Bool
	stalled *atomic.Int32
	release <-chan struct{}
}

func (c slowWrites) Write(b []byte) (int, error) {
	if c.slow.Load() && bytes.Contains(b, []byte(duty.ReadPeriod)) {
		c.stalled.Add(1)
		<-c.release
	}
	return c.Conn.Write(b)
}

// Two ticks due one period apart must both run even if the first period read stalls. The first
// tick is due 50 ms before the current database hour. Only the write carrying the period read
// stalls, after the gate would measure the time since due and before PostgreSQL reads its clock,
// and it stays stalled until the database's clock has run those 50 ms past where it stood once the
// write stalled. Using now() less that elapsed time would count the first tick in the second
// tick's period, causing the gate to refuse the second tick.
func TestExclusiveCountsATickStalledAfterItsMeasureInThePeriodItWasDueIn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const name = "suggestion-outcomes"
	const period = time.Hour
	const early = 50 * time.Millisecond

	var slow atomic.Bool
	var stalled atomic.Int32
	release := make(chan struct{})
	letReadGo := sync.OnceFunc(func() { close(release) })
	config := database.Pool.Config()
	config.MaxConns = 1
	config.ConnConfig.TLSConfig = nil
	config.ConnConfig.Fallbacks = nil
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return slowWrites{Conn: conn, slow: &slow, stalled: &stalled, release: release}, nil
	}
	leases, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the stalling leases pool: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the stalling leases pool to come back, so the pool closes", leases.Close)
	})
	t.Cleanup(letReadGo)

	if !duty.Exclusive(ctx, nil, leases, name+"-warmup", tickDue, period, func(context.Context) {}) {
		t.Fatal("the unstalled warmup tick did not run")
	}

	due := databasePeriodBoundary(t, database, period).Add(-early)
	slow.Store(true)
	ranFirst := make(chan bool, 1)
	go func() { ranFirst <- duty.Exclusive(ctx, nil, leases, name, due, period, func(context.Context) {}) }()
	testwait.Until(t, "the first tick's period read to stall", func() (int32, bool) {
		if n := stalled.Load(); n > 0 {
			return n, true
		}
		select {
		case ran := <-ranFirst:
			t.Fatalf("the first tick returned (ran %v) with no write stalled, want exactly one (the period read)", ran)
		default:
		}
		return 0, false
	})
	stalledAt := databaseNow(t, database)
	testwait.Until(t, "the database's clock to run as far past the stall as the first tick was due before its period's boundary", func() (time.Duration, bool) {
		ran := databaseNow(t, database).Sub(stalledAt)
		return ran, ran >= early
	})
	letReadGo()
	ran := testwait.Receive(t, "the stalled first tick to return", ranFirst)
	slow.Store(false)
	if !ran {
		t.Fatal("the first tick did not run, so this row measures nothing")
	}
	if got := stalled.Load(); got != 1 {
		t.Fatalf("the first tick stalled %d writes, want exactly one (the period read)", got)
	}
	next := due.Add(period)
	ran = false
	if !duty.Exclusive(ctx, nil, leases, name, next, period, func(context.Context) { ran = true }) || !ran {
		t.Errorf("the tick due one period after a stalled one was refused (first due %v before a boundary, its period read stalled until the database's clock had moved that far past the stall); a lone loop lost that period",
			early)
	}
}
