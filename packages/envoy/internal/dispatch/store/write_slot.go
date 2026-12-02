package store

import (
	"context"
	"errors"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
)

// WriteLimiter bounds how many of a server's callers may hold a connection of this pool for their
// writes at once: the API's write limit, 48 slots of the pool's sharedPoolSize (api's
// writeLimiter). Take holds one slot for ctx's caller, waiting for one within whatever bound the
// limiter puts on ctx, and answers what gives it back, which the pool runs once. Its refusal is the
// limiter's own error, and the begin or the acquire that asked for the slot answers it as it is,
// so a caller answers it as it answers the limiter (api's 503 SERVICE_BUSY).
type WriteLimiter interface {
	Take(ctx context.Context) (release func(), err error)
}

type writeLimiterKey struct{}

// WithWriteLimiter puts l on ctx. api's routeContext puts the serving server's limiter on a write's
// request context beside the caller's mark (WithCallerWriteDeadline), trackTransactions on a
// socket's, and server.begin its own server's on the context of every transaction it opens. From
// then on this pool is the limit's one door. Each transaction it opens under ctx, or a context made
// from it, holds a slot of l from before it takes a connection until it commits or rolls back:
// Begin and BeginTx, and so pgx.BeginFunc and pgx.BeginTxFunc, which call them. So does each
// connection Acquire and AcquireFunc hand out under it, until the connection is released, or until
// its slot is given back ahead of a hijack (ReleaseWriteSlot), so a transaction a caller begins on
// that connection (conn.Begin) counts once. The code that opens the transaction does not matter:
// an API handler's, a close's document settlement in docs (settleRoomWithin), and the durable
// writers under a room's lock, which take their connection with Acquire (docs' withRoomLock; no
// production code reaches them today), all go through the door.
//
// Three rules keep the door to the caller's writes, one slot at a time:
//
//   - A read-only transaction takes no slot, and nor does any transaction under a cut, which is
//     read-only (begin). The limit keeps the pool's other connections for the readers, and a
//     read-only transaction is one of them: a slot it waited for behind the writes would answer a
//     read 503 under exactly the write load the limit exists to bear.
//   - A request holds one slot at a time. The slot follows the request's hold mark, as its one
//     connection does (ErrNestedAcquire): the mark records the slot while it is held
//     (holding.slot), and a begin or an acquire under a mark that holds one takes none. A begin
//     inside an open transaction is refused by the guard before it reaches the door, so a request
//     that opens two transactions in turn holds one slot at a time, and none waits for a second
//     slot while it holds one.
//   - The server's own work takes the limiter off with the caller's mark where it starts
//     (WithoutCallerWriteDeadline), so its transactions take no slot here, as its owner-lock waits
//     meet no caller's bound (lockOwnersAt), except those it opens through api's server.begin,
//     which puts its own server's limiter back on.
func WithWriteLimiter(ctx context.Context, l WriteLimiter) context.Context {
	return context.WithValue(ctx, writeLimiterKey{}, l)
}

// writeLimiterOf is the limiter ctx carries (WithWriteLimiter), and nil for one that carries none
// or whose limiter was taken off (WithoutCallerWriteDeadline).
func writeLimiterOf(ctx context.Context) WriteLimiter {
	l, _ := ctx.Value(writeLimiterKey{}).(WriteLimiter)
	return l
}

// withoutWriteLimiter is ctx with its limiter taken off, or ctx as it is where it carries none. A
// context value cannot be deleted, so the limiter is set to nil, which writeLimiterOf reads as
// none.
func withoutWriteLimiter(ctx context.Context) context.Context {
	if writeLimiterOf(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, writeLimiterKey{}, WriteLimiter(nil))
}

// owedWriteSlot is the limiter a begin or an acquire on ctx takes a slot of, with the request's
// hold mark that records it, nil where ctx carries none; and a nil limiter where it takes none: ctx
// carries no limiter, or its request holds a slot already.
func owedWriteSlot(ctx context.Context) (WriteLimiter, *holding) {
	l := writeLimiterOf(ctx)
	if l == nil {
		return nil, nil
	}
	state, _ := ctx.Value(holdingKey{}).(*holding)
	if state != nil && state.slot.Load() {
		return nil, nil
	}
	return l, state
}

// takeWriteSlot holds a slot of l for ctx's request and answers what gives it back, once. state,
// the request's hold mark, records the slot until then; a context with no mark records nothing, and
// each begin on it takes a slot of its own, as it takes a connection of its own unguarded.
func takeWriteSlot(ctx context.Context, l WriteLimiter, state *holding) (func(), error) {
	give, err := l.Take(ctx)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return sync.OnceFunc(give), nil
	}
	state.slot.Store(true)
	return sync.OnceFunc(func() {
		state.slot.Store(false)
		give()
	}), nil
}

// writeSlotKey is where a connection Acquire handed out holding a write slot keeps what gives the
// slot back (PgConn.CustomData), for writeSlotReleaser to run at the connection's release.
const writeSlotKey = "dispatch.store.writeSlot"

// errNoWriteSlotRelease refuses a connection Acquire would hand out holding a write slot on a pool
// that cannot give the slot back when the connection is released: one whose tracer holds no
// writeSlotReleaser, which Open installs, such as a test's pool opened with a tracer of its own.
// Handed out anyway, the connection would keep its slot for good.
var errNoWriteSlotRelease = errors.New(
	"this pool cannot give a write slot back when a connection is released (its tracer holds no writeSlotReleaser, which store.Open installs), so it hands out no connection on a context that carries a write limiter",
)

// ReleaseWriteSlot gives back the write slot conn, a connection Acquire handed out, holds, and does
// nothing for one that holds none or has given its slot back already. A hijacked connection
// (pgxpool.Conn.Hijack) never comes back to its pool, so writeSlotReleaser never sees it: every path
// that may hijack a connection of this pool acquired on a limited context calls this first, while
// the caller still owns the connection, as docs' freeRoomLock and the decision step's release do
// ahead of duty.FreeSessionLock, which hijacks a connection whose session lock it could not free.
// Called then, it gives the slot back one bounded unlock statement before the connection comes
// back, which is safe: the connection holds no transaction by then, only a session lock its
// caller is giving up, so the slot bounds nothing the next writer could wait behind. Called after
// the connection is back, it could give back the slot of the next caller that took it.
func ReleaseWriteSlot(conn *pgx.Conn) {
	custom := conn.PgConn().CustomData()
	if release, held := custom[writeSlotKey].(func()); held {
		delete(custom, writeSlotKey)
		release()
	}
}

// writeSlotReleaser gives a connection's write slot back when the connection returns to its pool:
// pgxpool runs a ReleaseTracer at the start of every Release, on the releasing caller's goroutine
// (argumentReleaser says why that and not AfterRelease), and a connection that holds no slot costs
// one map read. Open installs it last on the shared pool's tracer (withWriteSlotRelease), so the
// slot comes back after argumentReleaser's overwrite, the last statement the connection sends.
type writeSlotReleaser struct{}

// withWriteSlotRelease is tracer with writeSlotReleaser after it. A multitracer takes it as one
// more release tracer of its own, which it changes, so no statement runs a query hook of it; any
// other tracer goes into a multitracer beside it.
func withWriteSlotRelease(tracer pgx.QueryTracer) pgx.QueryTracer {
	switch t := tracer.(type) {
	case nil:
		return writeSlotReleaser{}
	case *multitracer.Tracer:
		t.PoolReleaseTracers = append(t.PoolReleaseTracers, writeSlotReleaser{})
		return t
	}
	return multitracer.New(tracer, writeSlotReleaser{})
}

func (writeSlotReleaser) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (writeSlotReleaser) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (writeSlotReleaser) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	ReleaseWriteSlot(data.Conn)
}

// releasesWriteSlots reports whether tracer, a pool's, runs writeSlotReleaser at each release:
// it is one, or a multitracer holding one, however deep.
func releasesWriteSlots(tracer any) bool {
	switch t := tracer.(type) {
	case writeSlotReleaser:
		return true
	case *multitracer.Tracer:
		for _, each := range t.PoolReleaseTracers {
			if releasesWriteSlots(each) {
				return true
			}
		}
	}
	return false
}
