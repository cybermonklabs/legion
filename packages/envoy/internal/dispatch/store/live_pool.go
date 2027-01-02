package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/pgdsn"
)

// LivePoolSize is how many connections the live pages' pool holds (OpenLive). A process whose roles open
// that pool takes them out of the size that DISPATCH_POOL_SIZE_SHARED gives its shared pool.
const LivePoolSize = 8

const liveApplicationName = "dispatch-live"

// OpenLive opens the live pages' pool, and is a no-op once it is open. An open live socket, the relay of
// events and the passes that feed the live views read there, and each open socket's credential is checked
// there. No statement of a request runs on it, so requests that have taken the whole shared pool close no
// open page and hold back no event.
//
// It holds eight connections: the live views are read again at most three at a time, each with up to two
// reads side by side, and the intake of those views and the relay each send one statement at a time. The
// checks of the sockets and a page's own catch-up reads are short and take turns with these. The pool
// dials a connection when a read needs it.
//
// It refuses a process whose roles do not open the pool (ErrPoolOutsideRoles), and every process once
// Close has begun (ErrPoolClosed).
func (p *Pool) OpenLive() error {
	if err := p.refuseOnRequest("the live pages' pool"); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	opened := p.live.Load()
	opened, err := p.openSeparateForRoleLocked(&opened, poolTable[livePool], p.poolSizes[livePool], nil, func(config *pgxpool.Config) {
		pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "standard_conforming_strings", "on")
	})
	if err == nil {
		p.live.Store(opened)
	}
	return err
}

// OnLivePool marks ctx so that every statement this pool or its request pool sends under it runs on the
// live pages' pool (LivePoolSize), as OnRelayPool does for the delivery relay's. A read of a viewer runs
// there in the role of requests and with the viewer's settings, which its own transaction sets and ends,
// so the connection is the tables' owner's again for the next read. A read under the mark joins no
// shared read that a request began (connwait.BesideRequests), since that one waits for a connection of
// a request's pool.
//
// Where the pool is not open, the statement runs where it would without the mark.
func OnLivePool(ctx context.Context) context.Context {
	return context.WithValue(connwait.BesideRequests(ctx), poolMarkKey{}, livePool)
}

// LiveOpen says whether the live pages' pool is open.
func (p *Pool) LiveOpen() bool { return p.livePgx() != nil }

func (p *Pool) livePgx() *pgxpool.Pool {
	if p.request != nil {
		return p.request.system.live.Load()
	}
	return p.live.Load()
}

// LivePool is a Pool's live pages' pool for a caller whose contexts do not all carry OnLivePool: the
// event log's safe horizon, which also sends statements on contexts of its own.
type LivePool struct{ pool *Pool }

// Live is p's live pages' pool.
func (p *Pool) Live() LivePool { return LivePool{pool: p} }

// Acquire takes a connection as Pool.AcquireJudged does, so the pool keeps it once it is given back.
func (l LivePool) Acquire(ctx context.Context) (*JudgedConn, error) {
	return l.pool.AcquireJudged(OnLivePool(ctx))
}

func (l LivePool) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return l.pool.SendBatch(OnLivePool(ctx), batch)
}

func (l LivePool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return l.pool.QueryRow(OnLivePool(ctx), sql, args...)
}
