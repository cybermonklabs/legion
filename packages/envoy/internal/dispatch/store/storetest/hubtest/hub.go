package hubtest

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const Application = "hubtest listener hub"

type Hub struct {
	t    testing.TB
	hub  *pglisten.Hub
	pool *store.Pool

	mu      sync.Mutex
	held    chan struct{}
	waiting chan struct{}
}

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

func (h *Hub) Wake(channel string) <-chan struct{} {
	return h.hub.Wake(channel)
}

func (h *Hub) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		h.hub.Run(ctx)
	}()
	testcleanup.Add(h.t, func() {
		cancel()
		storetest.AwaitStopped(h.t, "the test's listener hub to stop", ran)
	})
}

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

func (h *Hub) HoldDial() (release func()) {
	h.t.Helper()
	release, _ = h.hold("HoldDial")
	return release
}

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
