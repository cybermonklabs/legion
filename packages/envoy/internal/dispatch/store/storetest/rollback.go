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

// LinkedStore is a store on database's own database whose statements tracer sees, and whose
// connections all cross link: those of its pool, and those of each pool opened from its
// configuration or a copy of it (store.Pool.Leases, store.Pool.Listener, the registry's pool
// processes.Register opens). Each connection is dialed by database's own dial function, with the
// context, network and address pgx hands it, so a database reached over TCP or over a unix socket
// is reached as it is for database. Its pools keep no idle connection of their own, so a pool's
// count is the connections its callers left there.
func LinkedStore(t testing.TB, database *store.Store, tracer pgx.QueryTracer) (*store.Store, *Link) {
	t.Helper()
	link := &Link{}
	return Reopened(t, database, func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		config.ConnConfig.Tracer = tracer
		dial := config.ConnConfig.DialFunc
		if dial == nil {
			dial = (&net.Dialer{}).DialContext
		}
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &linkedConn{Conn: conn, link: link, network: network, closed: make(chan struct{}), moved: make(chan struct{})}, nil
		}
	}), link
}

// Link is the network between a store LinkedStore opened and its database. Freeze silences it, as
// a network that stops carrying packets does, so the database receives nothing the store's
// connections send, and they receive nothing it sends: each read and each write a connection
// starts from then on waits until Restore, and ends as a read or write of a socket whose peer is
// silent ends, at the deadline set on the connection (net.Conn.SetDeadline, which pgx sets once a
// statement's context ends), with os.ErrDeadlineExceeded, or at the connection's Close, which
// closes its socket at once, with net.ErrClosed. A read or write already under way when the freeze
// comes is not held. Restore lets each waiting read and write go on, so a caller still waiting at a
// freeze returns once the database answers it.
type Link struct {
	mu sync.Mutex
	// frozen is nil while the link carries bytes, and open from Freeze until Restore closes it.
	frozen chan struct{}
}

// Freeze stops the link carrying bytes until Restore.
func (l *Link) Freeze() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.frozen == nil {
		l.frozen = make(chan struct{})
	}
}

// Restore ends a Freeze: the link carries bytes again, those of the reads and writes that waited.
func (l *Link) Restore() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.frozen != nil {
		close(l.frozen)
		l.frozen = nil
	}
}

// freeze is the Freeze in force, nil for none.
func (l *Link) freeze() chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.frozen
}

// linkedConn is one connection a Link carries.
type linkedConn struct {
	net.Conn
	link *Link
	// network is the network the connection was dialed on, which its errors name.
	network string
	// closed is closed by the connection's first Close.
	closed  chan struct{}
	closing sync.Once

	mu sync.Mutex
	// read and write are the connection's deadlines, the zero time for none.
	read, write time.Time
	// moved is closed, and replaced, each time a deadline is set, so a read or write waiting at a
	// freeze reads its deadline again.
	moved chan struct{}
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

// wait holds a read or a write, op, whose deadline is deadline, while the link is frozen: until
// Restore, which answers nil, or until the deadline passes or the connection closes, which answer
// the error a socket's op answers then.
func (c *linkedConn) wait(op string, deadline *time.Time) error {
	for {
		frozen := c.link.freeze()
		if frozen == nil {
			return nil
		}
		c.mu.Lock()
		at, moved := *deadline, c.moved
		c.mu.Unlock()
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

// setDeadline sets one of the connection's deadlines to at, and wakes each read and write waiting
// at a freeze to read its deadline again. The caller must hold c.mu.
func (c *linkedConn) setDeadline(deadline *time.Time, at time.Time) {
	*deadline = at
	close(c.moved)
	c.moved = make(chan struct{})
}

func (c *linkedConn) Close() error {
	c.closing.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// RollbackGate is a pgx tracer that stops at the first ROLLBACK (pgx.Tx.Rollback) pgx starts on the
// connections it traces once armed: it calls at there, once, with the connection, before pgx sends
// the rollback, and returns the rollback's context as it came, and RolledBack delivers how that
// rollback ended.
type RollbackGate struct {
	mu         sync.Mutex
	at         func(*pgx.Conn)
	held       *pgx.Conn
	rolledBack chan error
}

// NewRollbackGate is a RollbackGate that is not armed yet.
func NewRollbackGate() *RollbackGate {
	return &RollbackGate{rolledBack: make(chan error, 1)}
}

// Arm makes the gate stop at the next ROLLBACK.
func (g *RollbackGate) Arm(at func(*pgx.Conn)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.at = at
}

// RolledBack delivers, once, the error the ROLLBACK the gate stopped at ended with, nil where the
// database rolled it back.
func (g *RollbackGate) RolledBack() <-chan error { return g.rolledBack }

func (g *RollbackGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != "rollback" {
		return ctx
	}
	g.mu.Lock()
	at := g.at
	if at != nil {
		g.at, g.held = nil, conn
	}
	g.mu.Unlock()
	if at != nil {
		at(conn)
	}
	return ctx
}

func (g *RollbackGate) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	g.mu.Lock()
	ended := conn == g.held
	if ended {
		g.held = nil
	}
	g.mu.Unlock()
	if ended {
		g.rolledBack <- data.Err
	}
}
