package store

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

type databaseGeneration struct {
	number   atomic.Uint64
	mu       sync.Mutex
	database string
}

type watchedWire struct {
	in         io.Reader
	out        io.Writer
	generation *databaseGeneration
	broken     atomic.Bool
}

type generationLookup struct {
	io.Reader
	found *databaseGeneration
}

var unwatchedGenerations atomic.Uint64

// SessionUseGeneration answers a number that changes each time a connection of p to its database
// breaks. It changes before the call that meets the break returns, so before that connection's
// replacement opens, and before a connection to another server or database joins a pool. p, its
// request pool, its separate pools, its relay pool and every pool opened from its Config answer one
// number. One break can change it more than once, so compare it for equality alone. A pool whose
// config PoolConfig did not make is not watched, and each call on it answers a new number.
//
// A caller that finds the database level with a number kept outside it reads this first, then that
// number, then the database, and keeps the finding only where this has not changed. It compares
// again after each later read that relies on the finding, and that read checks the outside number
// against its own snapshot: a connection opened before a restore can still serve beside one opened
// after it.
//
// A connection that this side closed, or whose call ran out of time or was cancelled, has not
// broken, and neither has a login that the server refused. A break that no call has met yet does
// not show here until one does, or until a connection opens on another server or database.
func (p *Pool) SessionUseGeneration() uint64 {
	if p.generation == nil {
		return unwatchedGenerations.Add(1)
	}
	return p.generation.number.Load()
}

func generationOf(config *pgx.ConnConfig) *databaseGeneration {
	if config.BuildFrontend == nil {
		return nil
	}
	lookup := &generationLookup{}
	config.BuildFrontend(lookup, io.Discard)
	return lookup.found
}

func (g *databaseGeneration) watch(config *pgx.ConnConfig) {
	buildFrontend, keepsOpen := config.BuildFrontend, config.OnPgError
	config.BuildFrontend = func(in io.Reader, out io.Writer) *pgproto3.Frontend {
		if lookup, ok := in.(*generationLookup); ok {
			lookup.found = g
			return nil
		}
		wire := &watchedWire{in: in, out: out, generation: g}
		return buildFrontend(wire, wire)
	}
	config.OnPgError = func(conn *pgconn.PgConn, refused *pgconn.PgError) bool {
		if keepsOpen == nil || keepsOpen(conn, refused) {
			return true
		}
		if admitted := conn.PID() != 0; admitted {
			g.number.Add(1)
		}
		return false
	}
}

func (g *databaseGeneration) opened(ctx context.Context, conn *pgconn.PgConn) error {
	database, err := recordSessionStart(ctx, conn)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.database != "" && g.database != database {
		g.number.Add(1)
	}
	g.database = database
	return nil
}

func (w *watchedWire) Read(p []byte) (int, error) {
	n, err := w.in.Read(p)
	if err != nil {
		w.failed(err)
	}
	return n, err
}

func (w *watchedWire) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	if err != nil {
		w.failed(err)
	}
	return n, err
}

func (w *watchedWire) failed(err error) {
	endedHere := errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, net.ErrClosed)
	if !endedHere && w.broken.CompareAndSwap(false, true) {
		w.generation.number.Add(1)
	}
}
