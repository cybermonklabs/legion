package storetest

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
)

func LinkedStore(t testing.TB, database *store.Store, tracer pgx.QueryTracer) (*store.Store, *Link) {
	t.Helper()
	link := &Link{}
	return Reopened(t, database, func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		config.ConnConfig.Tracer = tracer
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &linkedConn{Conn: conn, link: link, network: network, closed: make(chan struct{}), moved: make(chan struct{})}, nil
		}
	}), link
}

type Link struct {
	mu     sync.Mutex
	frozen chan struct{}
}

func (l *Link) Freeze() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.frozen == nil {
		l.frozen = make(chan struct{})
	}
}

func (l *Link) Restore() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.frozen != nil {
		close(l.frozen)
		l.frozen = nil
	}
}

func (l *Link) Hold(t testing.TB, conn *pgx.Conn) func() {
	t.Helper()
	raw := conn.PgConn().Conn()
	var c *linkedConn
	for {
		if linked, ok := raw.(*linkedConn); ok && linked.link == l {
			c = linked
			break
		}
		wrapped, ok := raw.(interface{ NetConn() net.Conn })
		if !ok {
			t.Fatal("hold a connection not carried by this link")
		}
		inner := wrapped.NetConn()
		if inner == nil || inner == raw {
			t.Fatal("hold a connection not carried by this link")
		}
		raw = inner
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held != nil {
		t.Fatal("hold a connection that is already held")
	}
	held := make(chan struct{})
	c.held = held
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.held == held {
			close(held)
			c.held = nil
		}
	}
}

func (l *Link) frozenUntil() chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.frozen
}

type linkedConn struct {
	net.Conn
	link    *Link
	network string
	closed  chan struct{}
	closing sync.Once

	mu          sync.Mutex
	read, write time.Time
	moved       chan struct{}
	held        chan struct{}
}

func (c *linkedConn) Read(p []byte) (int, error) {
	if err := c.wait("read", &c.read); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func (c *linkedConn) Write(p []byte) (int, error) {
	if err := c.wait("write", &c.write); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

func (c *linkedConn) wait(op string, deadline *time.Time) error {
	for {
		frozen := c.link.frozenUntil()
		c.mu.Lock()
		if frozen == nil {
			frozen = c.held
		}
		at, moved := *deadline, c.moved
		c.mu.Unlock()
		if frozen == nil {
			return nil
		}
		var timer *time.Timer
		var passed <-chan time.Time
		if !at.IsZero() {
			timer = time.NewTimer(time.Until(at))
			passed = timer.C
		}
		var err error
		select {
		case <-frozen:
		case <-moved:
		case <-passed:
			c.mu.Lock()
			if moved == c.moved {
				err = os.ErrDeadlineExceeded
			}
			c.mu.Unlock()
		case <-c.closed:
			err = net.ErrClosed
		}
		if timer != nil {
			timer.Stop()
		}
		if err != nil {
			return &net.OpError{Op: op, Net: c.network, Source: c.LocalAddr(), Addr: c.RemoteAddr(), Err: err}
		}
	}
}

func (c *linkedConn) SetDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.Conn.SetDeadline(at)
	c.read = at
	c.setDeadline(&c.write, at)
	return err
}

func (c *linkedConn) SetReadDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.Conn.SetReadDeadline(at)
	c.setDeadline(&c.read, at)
	return err
}

func (c *linkedConn) SetWriteDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.Conn.SetWriteDeadline(at)
	c.setDeadline(&c.write, at)
	return err
}

func (c *linkedConn) setDeadline(deadline *time.Time, at time.Time) {
	*deadline = at
	close(c.moved)
	c.moved = make(chan struct{})
}

func (c *linkedConn) Close() error {
	c.closing.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
