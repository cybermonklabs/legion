package api

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

type searchHelperOpen struct {
	clock    clock.Clock
	settings []string
	wait     time.Duration
	held     *atomic.Int64
	rewrite  func(string) string
}

func (o searchHelperOpen) open(ctx context.Context, pool *store.Pool, snapshot string) (meaningConn, func(), error) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		opening := o.clock.Now()
		tx, err := asof.BeginImport(ctx, pool, o.wait, snapshot, o.settings...)
		if err != nil {
			return nil, nil, err
		}
		return tx, searchHelperHold(o.clock, o.held, opening, func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }), nil
	}
	acquiring, stopAcquiring := context.WithTimeout(ctx, o.wait)
	defer stopAcquiring()
	conn, err := pool.Acquire(acquiring)
	if err != nil {
		return nil, nil, err
	}
	acquired := o.clock.Now()
	hold := poolguard.Hold(ctx)
	release := searchHelperHold(o.clock, o.held, acquired, func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "rollback")
		conn.Release()
		hold()
	})
	open := "begin isolation level repeatable read read only; set transaction snapshot " + store.QuoteLiteral(snapshot) + "; " + strings.Join(o.settings, "; ")
	if o.rewrite != nil {
		open = o.rewrite(open)
	}
	if _, err := conn.Exec(ctx, open); err != nil {
		release()
		return nil, nil, err
	}
	return conn, release, nil
}

func searchHelperHold(c clock.Clock, held *atomic.Int64, from time.Time, release func()) func() {
	return func() {
		release()
		held.Add(int64(c.Now().Sub(from)))
	}
}
