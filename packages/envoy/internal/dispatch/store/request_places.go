package store

import (
	"context"
	"fmt"
	"math"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

const requestPlaceKey = "dispatch.request-place"

// DefaultRequestShare is the share of a pool's connections that requests have or wait for up to which
// a new request is let in. With the whole pool, the requests that have started go before the new ones
// and nothing else changes.
const DefaultRequestShare = 1.0

// WithRequestShare sets the share of the shared pool's connections up to which a new request is let in
// (connwait.Places), DefaultRequestShare without it. Each other pool that requests use has the default.
func WithRequestShare(share float64) OpenOption {
	return func(o *openOptions) { o.requestShare = share }
}

// CheckRequestShare refuses a share that is not above 0 and at most 1.
func CheckRequestShare(share float64) error {
	if share > 0 && share <= 1 {
		return nil
	}
	return fmt.Errorf("the share %v of the connections is not above 0 and at most 1", share)
}

type requestPlaces struct {
	mu    sync.Mutex
	pools map[*pgxpool.Pool]*connwait.Places
}

func (p *requestPlaces) share(pool *pgxpool.Pool, share float64) *connwait.Places {
	p.mu.Lock()
	defer p.mu.Unlock()
	places := p.pools[pool]
	if places == nil {
		if p.pools == nil {
			p.pools = make(map[*pgxpool.Pool]*connwait.Places)
		}
		places = connwait.NewPlaces(int(math.Round(share * float64(pool.Stat().MaxConns()))))
		p.pools[pool] = places
	}
	return places
}

func (p *requestPlaces) of(pool *pgxpool.Pool) *connwait.Places {
	if p == nil {
		return connwait.NewPlaces(math.MaxInt)
	}
	return p.share(pool, DefaultRequestShare)
}

func (p *requestPlaces) counts(pool *pgxpool.Pool) *connwait.PlaceCounts {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	places := p.pools[pool]
	p.mu.Unlock()
	if places == nil {
		return nil
	}
	counts := places.Counts()
	return &counts
}

type poolAheadKey struct{}

// GoesOnTo is ctx for a request that waits for its first connection at another pool and then goes on
// to p: it is let in only while p has room too.
func (p *Pool) GoesOnTo(ctx context.Context) context.Context {
	return context.WithValue(ctx, poolAheadKey{}, p.pool)
}

func (p *requestPlaces) ahead(ctx context.Context, at *pgxpool.Pool) *connwait.Places {
	ahead, _ := ctx.Value(poolAheadKey{}).(*pgxpool.Pool)
	if ahead == nil || ahead == at {
		return nil
	}
	return p.of(ahead)
}
