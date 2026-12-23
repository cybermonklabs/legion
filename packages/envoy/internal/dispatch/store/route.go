package store

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Route is a decorator (Decorate) that sends each call a Pool makes under a context its marked
// reports true for to a purpose pool, once one is served (Serve), and every other call on to the
// Conn it wraps: the user of a purpose pool that a part of its work must run on, wherever that work
// is written, declares the pool and owns the mark, and gives its route to the shared pool. Given before any
// other decorator, a route is the layer next to the pgx pool: each layer above it sees a routed
// call as it sees any other, and a call it sends on to the served pool is tracked there as the
// Pool's own are (baseConn). A Pool opened beside the shared pool under its decorators
// (WithSameDecorators) takes the route with them. A route that serves no pool yet, and a Pool under
// no route, run every call on their own pool.
//
// The route changes which pool a call takes its connection from and nothing else: the
// nested-acquire guard and the hold marks are the same under it. AcquireAllIdle, Config, Stat and
// Close are the wrapped Conn's alone: they are calls on the pool, not on its work.
type Route struct {
	marked func(context.Context) bool
	to     atomic.Pointer[baseConn]
}

// NewRoute is a route for the calls made under a context marked reports true for, serving no pool
// yet.
func NewRoute(marked func(context.Context) bool) *Route {
	return &Route{marked: marked}
}

// Serve opens pool and sends the marked calls of every Pool under the route to it from now on: the
// route reads the opened pool without a lock, where an Open per call would queue every caller of the
// Pool behind every other. Once pool's close begins, a marked call is refused as pgxpool refuses a
// call on a closed pool.
func (r *Route) Serve(pool *PurposePool) error {
	opened, err := pool.Open()
	if err != nil {
		return err
	}
	r.to.Store(&baseConn{Pool: opened})
	return nil
}

// Decorate is inner under the route.
func (r *Route) Decorate(inner Conn) Conn {
	return routed{Conn: inner, route: r}
}

type routed struct {
	Conn
	route *Route
}

func (c routed) target(ctx context.Context) Conn {
	if c.route.marked(ctx) {
		if to := c.route.to.Load(); to != nil {
			return *to
		}
	}
	return c.Conn
}

func (c routed) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return c.target(ctx).Query(ctx, sql, args...)
}

func (c routed) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return c.target(ctx).QueryRow(ctx, sql, args...)
}

func (c routed) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.target(ctx).Exec(ctx, sql, args...)
}

func (c routed) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return c.target(ctx).SendBatch(ctx, batch)
}

func (c routed) Begin(ctx context.Context) (pgx.Tx, error) {
	return c.target(ctx).Begin(ctx)
}

func (c routed) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return c.target(ctx).BeginTx(ctx, options)
}

func (c routed) BeginRead(ctx context.Context) (pgx.Tx, error) {
	return c.target(ctx).BeginRead(ctx)
}

func (c routed) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	return c.target(ctx).Acquire(ctx)
}

func (c routed) AcquireFunc(ctx context.Context, fn func(*pgxpool.Conn) error) error {
	return c.target(ctx).AcquireFunc(ctx, fn)
}

func (c routed) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	return c.target(ctx).CopyFrom(ctx, table, columns, source)
}
