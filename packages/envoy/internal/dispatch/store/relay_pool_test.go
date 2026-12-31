package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openRelayTestStore(t *testing.T) *Store {
	t.Helper()
	config := openTestStore(t).Pool.Config().Copy()
	config.MaxConns = 4
	shared, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a four-connection shared pool: %v", err)
	}
	database := &Store{Pool: NewPool(shared)}
	t.Cleanup(database.Pool.Close)
	if err := database.Pool.OpenRelay(); err != nil {
		t.Fatalf("open the delivery relay's pool: %v", err)
	}
	return database
}

// backendOf is the application_name of the connection the pool ran one statement of ctx on: how a
// test says which pool served it, since the relay's connections name themselves
// relayApplicationName and no other pool's do.
func backendOf(t *testing.T, database *Store, ctx context.Context) string {
	t.Helper()
	var name string
	if err := database.Pool.QueryRow(ctx,
		"select current_setting('application_name')").Scan(&name); err != nil {
		t.Fatalf("read the connection a statement ran on: %v", err)
	}
	return name
}

// The relay mark (OnRelayPool) is what sends a statement to the relay's pool, and it sends
// nothing else there: a statement of a context without it runs on the shared pool, as every
// request's does. A transaction is marked the same way, because the relay's claim and its settle
// are transactions and every statement of them must run where the relay's reads run, and so is a
// one-trip batch, the form a batched read sends its statements in.
func TestAMarkedStatementRunsOnTheRelayPoolAndAnUnmarkedOneOnTheShared(t *testing.T) {
	t.Parallel()
	database := openRelayTestStore(t)
	ctx := context.Background()
	relay := database.Pool.relay.Load()
	if relay == nil {
		t.Fatal("OpenRelay opened no pool")
	}

	sharedBefore, relayBefore := database.Pool.Stat().AcquireCount(), relay.Stat().AcquireCount()
	markedName := backendOf(t, database, OnRelayPool(ctx))
	if markedName != relayApplicationName {
		t.Errorf("a marked statement ran on a connection named %q, want %q", markedName, relayApplicationName)
	}
	if took := database.Pool.Stat().AcquireCount() - sharedBefore; took != 0 {
		t.Errorf("a marked statement took %d connections of the shared pool, want none", took)
	}
	if took := relay.Stat().AcquireCount() - relayBefore; took != 1 {
		t.Errorf("a marked statement took %d connections of the relay's pool, want one", took)
	}

	sharedBefore, relayBefore = database.Pool.Stat().AcquireCount(), relay.Stat().AcquireCount()
	plainName := backendOf(t, database, ctx)
	if plainName == relayApplicationName {
		t.Errorf("an unmarked statement ran on a connection named %q, the relay pool's own name", plainName)
	}
	if took := database.Pool.Stat().AcquireCount() - sharedBefore; took != 1 {
		t.Errorf("an unmarked statement took %d connections of the shared pool, want one", took)
	}
	if took := relay.Stat().AcquireCount() - relayBefore; took != 0 {
		t.Errorf("an unmarked statement took %d connections of the relay's pool, want none", took)
	}

	var batch pgx.Batch
	var inBatch string
	batch.Queue("select current_setting('application_name')").QueryRow(func(row pgx.Row) error {
		return row.Scan(&inBatch)
	})
	if err := database.Pool.SendBatchInOneTrip(OnRelayPool(ctx), &batch).Close(); err != nil {
		t.Fatalf("send a marked one-trip batch: %v", err)
	}
	if inBatch != relayApplicationName {
		t.Errorf("a marked one-trip batch ran on a connection named %q, want %q", inBatch, relayApplicationName)
	}

	tx, err := database.Pool.Begin(OnRelayPool(ctx))
	if err != nil {
		t.Fatalf("open a marked transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var inTransaction string
	if err := tx.QueryRow(ctx, "select current_setting('application_name')").Scan(&inTransaction); err != nil {
		t.Fatalf("read inside a marked transaction: %v", err)
	}
	if inTransaction != relayApplicationName {
		t.Errorf("a marked transaction runs on a connection named %q, want %q", inTransaction, relayApplicationName)
	}
}

// The case the relay's own pool exists for. With every connection of the shared pool held, as
// under a burst of requests that is itself growing that pool, a statement of the relay still
// runs: it waits for a connection of its own pool, which the requests cannot take, where a
// request's statement waits for one of theirs. Queued behind the shared pool, the relay's reads,
// its claim transactions and its settle wait as long as the requests ahead of them do, and the
// create that waits a second for its delivery's outcome answers pending.
func TestTheRelayAnswersWhileRequestsHoldEverySharedConnection(t *testing.T) {
	t.Parallel()
	database := openRelayTestStore(t)
	ctx := context.Background()

	held := make([]*pgxpool.Conn, 0, database.Pool.Config().MaxConns)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range database.Pool.Config().MaxConns {
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a shared connection: %v", err)
		}
		held = append(held, conn)
	}
	if stat := database.Pool.Stat(); stat.AcquiredConns() != stat.MaxConns() {
		t.Fatalf("shared pool holds %d of %d connections, want all", stat.AcquiredConns(), stat.MaxConns())
	}

	relayCtx, cancelRelay := context.WithTimeout(OnRelayPool(ctx), 10*time.Second)
	defer cancelRelay()
	var one int
	if err := database.Pool.QueryRow(relayCtx, "select 1").Scan(&one); err != nil {
		t.Fatalf("a relay's statement with every shared connection held: %v, want an answer", err)
	}
	tx, err := database.Pool.Begin(relayCtx)
	if err != nil {
		t.Fatalf("a relay's transaction with every shared connection held: %v, want an answer", err)
	}
	if err := tx.Rollback(relayCtx); err != nil {
		t.Fatalf("end the relay's transaction: %v", err)
	}

	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	ids, answered := make(chan uint64, 1), make(chan error, 1)
	go func() {
		ids <- goroutinetest.ID()
		var one int
		answered <- database.Pool.QueryRow(requestCtx, "select 1").Scan(&one)
	}()
	request := testwait.Receive(t, "the unmarked statement to start", ids)
	testwait.UntilBeforeAnswer(t, "the same statement unmarked to wait for a shared connection, which the held ones never give back", "the statement", answered, func() (string, bool) {
		trace, _ := goroutinetest.Trace(request)
		header, frames, _ := strings.Cut(trace, "\n")
		return trace, strings.Contains(header, " [select") && strings.Contains(frames, "semaphore.(*Weighted).Acquire(")
	})
	cancelRequest()
	if err := testwait.Receive(t, "the unmarked statement to end with its context", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("an unmarked statement with every shared connection held: %v, want %v", err, context.Canceled)
	}
}
