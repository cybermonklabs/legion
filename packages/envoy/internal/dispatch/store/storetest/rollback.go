package storetest

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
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

// frozenUntil is the channel Restore closes to end the Freeze in force, nil for none.
func (l *Link) frozenUntil() chan struct{} {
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
		frozen := c.link.frozenUntil()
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

// StatementGate is a pgx tracer that stops at one statement of the connections it traces. Once
// armed, it calls at, once, at the start of the first statement match accepts, with that
// statement's context and connection, before pgx sends the statement, and then returns the context
// as it came: at ends the caller's context there, or waits for the caller to end it. RolledBack
// then delivers how the first ROLLBACK pgx starts on that connection from that statement on ended:
// the statement itself, or the rollback of the transaction it failed.
type StatementGate struct {
	mu          sync.Mutex
	match       func(pgx.TraceQueryStartData) bool
	at          func(context.Context, *pgx.Conn)
	held        *pgx.Conn
	rollingBack bool
	rolledBack  chan error
}

// NewStatementGate is a StatementGate that is not armed yet.
func NewStatementGate() *StatementGate {
	return &StatementGate{rolledBack: make(chan error, 1)}
}

// IsRollback matches the ROLLBACK pgx sends to end a transaction (pgx.Tx.Rollback).
func IsRollback(data pgx.TraceQueryStartData) bool { return data.SQL == "rollback" }

// Arm makes the gate stop at the first statement match accepts from now on.
func (g *StatementGate) Arm(match func(pgx.TraceQueryStartData) bool, at func(context.Context, *pgx.Conn)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.match, g.at = match, at
}

// RolledBack delivers, once, the error the first ROLLBACK pgx starts on the connection the gate
// stopped at, from the statement it stopped at on, ended with: nil where the database rolled it back.
func (g *StatementGate) RolledBack() <-chan error { return g.rolledBack }

func (g *StatementGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.mu.Lock()
	var at func(context.Context, *pgx.Conn)
	if g.at != nil && g.match(data) {
		at, g.at, g.held = g.at, nil, conn
	}
	if conn == g.held && IsRollback(data) {
		g.rollingBack = true
	}
	g.mu.Unlock()
	if at != nil {
		at(ctx, conn)
	}
	return ctx
}

func (g *StatementGate) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	g.mu.Lock()
	ended := conn == g.held && g.rollingBack
	if ended {
		g.held, g.rollingBack = nil, false
	}
	g.mu.Unlock()
	if ended {
		g.rolledBack <- data.Err
	}
}

// Backend is what pg_stat_activity shows of one backend of a test's own database: whether it is
// there, its state, and whether it holds a transaction id; Err is a read that failed.
type Backend struct {
	There bool
	State string
	Xid   bool
	Err   error
}

// ReadBackend reads backend pid's state on database's own connection, which no link carries. It
// takes no *testing.T, since it also runs on the goroutine of a statement a StatementGate holds.
func ReadBackend(database *store.Store, pid uint32) Backend {
	var backend Backend
	err := database.Pool.QueryRow(context.Background(), `
		select coalesce(state, ''), backend_xid is not null
		  from pg_stat_activity
		 where pid = $1 and datname = current_database()`, int64(pid)).Scan(&backend.State, &backend.Xid)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		backend.Err = err
	default:
		backend.There = true
	}
	return backend
}

// AwaitBackendGone waits until backend pid, which held a transaction, has ended: a read of it on
// database's own connection (ReadBackend) succeeds and finds it no longer there.
func AwaitBackendGone(t testing.TB, database *store.Store, pid uint32) {
	t.Helper()
	testwait.Until(t, "the backend that held the transaction to end", func() (Backend, bool) {
		backend := ReadBackend(database, pid)
		return backend, backend.Err == nil && !backend.There
	})
}
