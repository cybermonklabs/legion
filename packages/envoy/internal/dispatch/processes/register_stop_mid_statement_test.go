package processes

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRegistersWaitEndsWithItsContextDuringAStatementsWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	config := database.Pool.Config()
	config.MinConns, config.MinIdleConns = 0, 0
	config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
	hold := &writeHold{marker: []byte("pg_advisory_xact_lock"), giveUp: testwait.Context(t), writing: make(chan struct{}), deadline: make(chan struct{})}
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &heldConn{Conn: conn, hold: hold}, nil
	}
	carrier, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the pool whose configuration Register copies: %v", err)
	}
	t.Cleanup(carrier.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-hold.writing:
			cancel()
		case <-ctx.Done():
		}
	}()
	_, err = Register(ctx, store.NewPool(carrier), Instance{Commit: "c2", SigningKeys: fingerprints(t, "K0")}, nil)
	if !hold.held.Load() {
		t.Fatalf("the registry lock statement's write was never held (Register returned %v): the row forced nothing", err)
	}
	if !hold.deadlineSet.Load() {
		t.Fatalf("the context ended during the held write but no deadline reached the socket before the test binary's give-up (testwait.Context), so the write was not failed by the context's end (Register returned %v)", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Register, its context ended during a statement's write, returned %v; want an error wrapping the context's error, which is how cmd/dispatch tells a stop from a failure", err)
	}
	if got := liveIDs(t, database); len(got) != 0 {
		t.Errorf("live = %v after a wait stopped mid-statement, want no process registered", got)
	}
}

type writeHold struct {
	marker      []byte
	giveUp      context.Context
	once        sync.Once
	held        atomic.Bool
	deadlineSet atomic.Bool
	writing     chan struct{}
	deadline    chan struct{}
	closeOnce   sync.Once
}

type heldConn struct {
	net.Conn
	hold *writeHold
}

func (c *heldConn) Write(b []byte) (int, error) {
	holding := false
	if bytes.Contains(b, c.hold.marker) {
		c.hold.once.Do(func() { holding = true })
	}
	if holding {
		c.hold.held.Store(true)
		close(c.hold.writing)
		select {
		case <-c.hold.deadline:
		case <-c.hold.giveUp.Done():
		}
	}
	return c.Conn.Write(b)
}

func (c *heldConn) SetDeadline(at time.Time) error {
	err := c.Conn.SetDeadline(at)
	if c.hold.held.Load() && !at.IsZero() {
		c.hold.closeOnce.Do(func() {
			c.hold.deadlineSet.Store(true)
			close(c.hold.deadline)
		})
	}
	return err
}
