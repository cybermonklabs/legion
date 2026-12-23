package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// relayApplicationName is how a connection of the relay's pool in these tests (testRelayPurpose)
// names itself in pg_stat_activity, and no other pool's connections do.
const relayApplicationName = "dispatch-relay-test"

// testRelayPurpose is a relay's pool as outbox declares the delivery relay's (outbox.RelayPurpose):
// four connections, kept open.
var testRelayPurpose = Purpose{Name: "test relay", Size: 4, MinSize: 1, ApplicationName: relayApplicationName, KeepOpen: true}

type relayTestMark struct{}

// OnRelayPool marks ctx for the route of openRelayTestStore, as outbox's OnRelayPool marks a
// relay's context for the delivery relay's route.
func OnRelayPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, relayTestMark{}, true)
}

func onRelayPool(ctx context.Context) bool {
	marked, _ := ctx.Value(relayTestMark{}).(bool)
	return marked
}

// openRelayTestStore is a store opened as cmd/dispatch opens it - a shared pool under a route
// (Route) to a relay's pool, which it serves as the boot serves the delivery relay's before it
// builds the outbox - and that relay's pool. The shared pool here holds four connections rather
// than SharedPoolSize's, as TestListenerIsServedWhileTheSharedPoolIsFullyAcquired opens its store:
// what these tests read is the relay's own pool, which is the same at any shared size. Holding
// every shared connection per test while other packages share the server would exceed its test
// budget (testlimits.SuiteHeadroom).
func openRelayTestStore(t *testing.T) (*Store, *PurposePool) {
	t.Helper()
	config := openTestStore(t).Pool.Config().Copy()
	config.MaxConns = 4
	shared, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a four-connection shared pool: %v", err)
	}
	route := NewRoute(onRelayPool)
	database := &Store{Pool: NewPool(shared, WithDecorator(route.Decorate))}
	t.Cleanup(database.Pool.Close)
	relay := NewPurposePool(database.Pool, testRelayPurpose)
	t.Cleanup(relay.Close)
	if err := route.Serve(relay); err != nil {
		t.Fatalf("open the delivery relay's pool: %v", err)
	}
	return database, relay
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
// are transactions and every statement of them must run where the relay's reads run.
func TestAMarkedStatementRunsOnTheRelayPoolAndAnUnmarkedOneOnTheShared(t *testing.T) {
	t.Parallel()
	database, relay := openRelayTestStore(t)
	ctx := context.Background()
	if relay.Stat() == nil {
		t.Fatal("Serve opened no pool")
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
	database, _ := openRelayTestStore(t)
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

	// The same statement unmarked waits for a connection the held ones never give back, so its
	// own deadline is what ends it: this is what the relay was doing before it had a pool.
	requestCtx, cancelRequest := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancelRequest()
	if err := database.Pool.QueryRow(requestCtx, "select 1").Scan(&one); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an unmarked statement with every shared connection held: %v, want context.DeadlineExceeded", err)
	}
}
