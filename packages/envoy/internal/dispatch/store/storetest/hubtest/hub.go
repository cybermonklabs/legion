// Package hubtest runs a listener hub of a test's own on a test store, as cmd/dispatch's
// configureWakes runs the process's one, for tests of loops that wake on its notifications. It is
// a package of its own, beside storetest, because internal/pglisten's tests import storetest.
package hubtest

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Application is how the connection of a test's listener hub (Hub) names itself in
// pg_stat_activity: a test that ends that connection, to see a loop catch up after the hub
// redials, finds its backend by it (Drop).
const Application = "hubtest listener hub"

// Hub is a listener hub of a test's own on a test store, as cmd/dispatch's configureWakes builds
// the process's one: the test registers each wake on it (Wake) before Start, as configureWakes
// registers every wake before the hub's Run, and hands the wakes to the loops it starts. Its one
// connection, named Application, comes from the store's pool, and a test can end it and hold its
// redial (Drop, HoldDial).
//
// A wake on events.EventsChannel or events.SearchQueueChannel is signalled as in a server: by an
// events.LogWaker that Start runs beside the hub, and by no notification. So its first signal comes
// with what the LogWaker finds, and one commit can signal it more than once. A hub of such wakes
// alone opens no connection; beside another channel, each connection of the hub signals them too.
type Hub struct {
	t   testing.TB
	hub *pglisten.Hub
	// reads is whether a wake of this hub is the LogWaker's to signal.
	reads bool
	// pool is the store's pool, which dials the hub's connection and ends it (Drop).
	pool *store.Pool

	mu sync.Mutex
	// held is closed by the release of a hold; nil while nothing holds the dial.
	held chan struct{}
	// waiting is signalled each time a dial waits on held.
	waiting chan struct{}
}

// New returns a listener hub on database that dials nothing until Start.
func New(t testing.TB, database *store.Store) *Hub {
	t.Helper()
	h := &Hub{t: t, pool: database.Pool}
	h.hub = &pglisten.Hub{Owner: "hubtest", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		if err := h.pass(ctx); err != nil {
			return nil, err
		}
		return h.pool.Dedicated(ctx, Application)
	}}
	return h
}

// Wakes registers a wake on each of channels on a new listener hub on database, starts it, and
// answers the wakes in the order of channels: the hub signals each after its LISTEN, after each
// notification on its channel, and after each later connection's LISTEN, but for the two channels of
// the LogWaker (Hub).
func Wakes(t testing.TB, database *store.Store, channels ...string) []<-chan struct{} {
	t.Helper()
	h := New(t, database)
	wakes := make([]<-chan struct{}, len(channels))
	for i, channel := range channels {
		wakes[i] = h.Wake(channel)
	}
	h.Start()
	return wakes
}

// Wake registers a wake on channel (pglisten.Hub.Wake). Like the hub's, it is called before Start.
func (h *Hub) Wake(channel string) <-chan struct{} {
	if channel == events.EventsChannel || channel == events.SearchQueueChannel {
		h.reads = true
		h.hub.SignalOnly(channel)
	}
	return h.hub.Wake(channel)
}

// Start runs the hub, and its LogWaker where a wake needs one, until the test ends. Its cleanup ends
// their context and waits for both to return (storetest.AwaitStopped). It is registered after the
// store's, so it runs first: their connections are closed before the pool and before the database is
// dropped.
func (h *Hub) Start() {
	h.t.Helper()
	if h.reads {
		pool, err := h.pool.EventWakes()
		if err != nil {
			h.t.Fatalf("hubtest: open the pool of the hub's log waker: %v", err)
		}
		waker := events.NewLogWaker(pool)
		waker.Readers = func() { h.hub.Signal(events.EventsChannel) }
		waker.QueueReaders = func() { h.hub.Signal(events.SearchQueueChannel) }
		h.run("the test's log waker to stop", waker.Run)
	}
	h.run("the test's listener hub to stop", h.hub.Run)
}

func (h *Hub) run(stopped string, loop func(context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		loop(ctx)
	}()
	testcleanup.Add(h.t, func() {
		cancel()
		storetest.AwaitStopped(h.t, stopped, ran)
	})
}

// Drop ends the hub's connection and holds the hub's next dial until the returned release is
// called, so a test can make a change whose notification reaches no listener and then see a loop
// catch up once the hub has listened again, with nothing but the reconnect to wake it. It returns
// once the hub is waiting to dial, which shows the connection gone. The hub must hold its
// connection when it is called: each of its wakes has been signalled once. The hold is released at
// the test's end at the latest.
func (h *Hub) Drop() (release func()) {
	t := h.t
	t.Helper()
	release, waiting := h.hold("Drop")
	var ended int
	if err := h.pool.QueryRow(testwait.Context(t), `
		select count(*) from (
			select pg_terminate_backend(pid) from pg_stat_activity
			where datname = current_database() and application_name = $1) ended`,
		Application).Scan(&ended); err != nil {
		t.Fatalf("hubtest: end the listener hub's connection: %v", err)
	}
	if ended != 1 {
		t.Fatalf("hubtest: Drop ended %d connections named %q, want the hub's one", ended, Application)
	}
	testwait.Receive(t, "the listener hub to wait on its held dial", waiting)
	return release
}

// HoldDial holds the hub's next dial until the returned release is called. Called before Start, it
// holds the hub's first dial, so a loop the test starts runs its boot pass before the hub has
// listened and signalled its wakes. On a hub already listening it holds only a later redial. The
// hold is released at the test's end at the latest.
func (h *Hub) HoldDial() (release func()) {
	h.t.Helper()
	release, _ = h.hold("HoldDial")
	return release
}

// hold holds the hub's next dial, and answers its release and the channel the hub signals once it
// waits on the hold. caller names the method in a refusal.
func (h *Hub) hold(caller string) (release func(), waiting <-chan struct{}) {
	t := h.t
	t.Helper()
	h.mu.Lock()
	if h.held != nil {
		h.mu.Unlock()
		t.Fatalf("hubtest: %s while the hub's dial is already held", caller)
	}
	held, signal := make(chan struct{}), make(chan struct{}, 1)
	h.held, h.waiting = held, signal
	h.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			h.mu.Lock()
			h.held, h.waiting = nil, nil
			h.mu.Unlock()
			close(held)
		})
	}
	testcleanup.Add(t, release)
	return release, signal
}

// pass returns at once while nothing holds the dial, and otherwise once the hold is released or
// ctx ends, having signalled waiting.
func (h *Hub) pass(ctx context.Context) error {
	h.mu.Lock()
	held, waiting := h.held, h.waiting
	h.mu.Unlock()
	if held == nil {
		return nil
	}
	select {
	case waiting <- struct{}{}:
	default:
	}
	select {
	case <-held:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
