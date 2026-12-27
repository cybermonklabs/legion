package privacyanswer

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// RefreshEvery is how often Run checks.
	RefreshEvery = 5 * time.Second
	// ListenerLifetime is how long the open answer of one check stands, counted from before its first statement.
	ListenerLifetime = 30 * time.Second
)

const checkTimeout = 2 * time.Second

const lockKey = `hashtext('dispatch-privacy-answer'), 0`

// Guard is this process's answer to whether nothing is restricted: no project private or in preparation to be, and no
// person limited. Clock defaults to the real clock.
//
// Two builds serve one database while a release rolls, so a later build may restrict access beside this one. That
// build takes lockKey in the transaction of its restriction and holds it for 35 seconds before the restriction commits.
// It relies on every other process dropping an open answer ListenerLifetime after the start of the check that gave
// it, and on no check renewing one without the lock. This build relies on that wait, since it reads nothing between two checks.
// So neither the lock nor the time can change in one build alone. A restriction written by hand in SQL waits for
// nobody, and the next check finds it.
type Guard struct {
	Clock clock.Clock

	mu         sync.Mutex
	open       bool
	openSince  time.Time
	restricted []func()
}

// HeldOpen reports whether a check that began within the last ListenerLifetime found nothing restricted.
func (g *Guard) HeldOpen() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.open && g.clock().Now().Sub(g.openSince) < ListenerLifetime
}

// OnRestricted registers f to run when a check finds a restriction and the check before it that got an answer found
// none, however long ago that was. f must not block.
func (g *Guard) OnRestricted(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.restricted = append(g.restricted, f)
}

func (g *Guard) holdOpen(began time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open, g.openSince = true, began
}

func (g *Guard) endOpen() {
	g.mu.Lock()
	ended, restricted := g.open, slices.Clone(g.restricted)
	g.open = false
	g.mu.Unlock()
	if !ended {
		return
	}
	for _, f := range restricted {
		f()
	}
}

func (g *Guard) clock() clock.Clock {
	if g.Clock != nil {
		return g.Clock
	}
	return clock.Real()
}

// Check reads whether anything is restricted. A check that fails, or that finds the lock taken and nothing restricted,
// leaves the answer that is held as it is.
func (g *Guard) Check(ctx context.Context, db *store.Store) error {
	began := g.clock().Now()
	ctx, cancel := g.clock().WithTimeout(store.WithSystemWork(ctx), checkTimeout)
	defer cancel()
	// The read needs a snapshot from after the lock: one from before it can miss a restriction that committed as the
	// lock came free. Read committed gives each statement its own, and the pool's default may be another level.
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin the privacy answer check: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(`+lockKey+`)`).Scan(&locked); err != nil {
		return fmt.Errorf("try the privacy answer lock: %w", err)
	}
	required, err := Required(ctx, tx)
	if err != nil {
		return err
	}
	switch {
	case required:
		g.endOpen()
	case locked:
		g.holdOpen(began)
	}
	return nil
}

// Run checks each RefreshEvery until ctx ends. Startup calls Check before serving.
func (g *Guard) Run(ctx context.Context, db *store.Store) {
	ticks := clock.NewTicker(g.clock(), RefreshEvery, false)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			if err := g.Check(ctx, db); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "dispatch: could not check whether anything is private or limited", "error", err)
			}
			ticks.Next()
		}
	}
}
