package upkeep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// Channel carries commit notifications from the search upkeep mark triggers.
	Channel = "dispatch_upkeep"
	// HoldName is the exclusive hold of the search upkeep worker.
	HoldName     = "search-upkeep"
	pollInterval = time.Second
	// maxReleaseTimeout bounds the worker's release of its hold as Run stops, the bound a
	// deployment's release runs within; Config.ReleaseTimeout can only shorten it (releaseBound).
	maxReleaseTimeout = 2 * time.Second
	// rollbackTimeout bounds each deferred rollback of a search upkeep transaction (rollback).
	// It is no statement's bound: it ends a rollback the database will not take, as when the
	// worker's context ends while the database stops answering, so Run and each caller of
	// ReadGate return as a process stops. It is embedqueue's coverageRollbackTimeout.
	rollbackTimeout = 2 * time.Second
)

// rollback rolls tx back on a context of its own, bounded by rollbackTimeout: the caller's
// may have ended, and pgx answers a rollback on an ended context by closing the connection
// rather than ending the transaction on it.
func rollback(ctx context.Context, tx pgx.Tx) {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_ = tx.Rollback(bounded)
}

// ReserveLeases reserves the worker's connection and its hold renewal's connection.
func ReserveLeases(callers *store.LeaseCallers) (*pgxpool.Pool, error) {
	return callers.ForAll("search upkeep", "search upkeep hold renewal")
}

// Config joins the worker to the server's lease pool and notification hub.
type Config struct {
	Leases *pgxpool.Pool
	Wake   <-chan struct{}
	Logger *slog.Logger
	// ReleaseTimeout bounds the worker's release of its hold as Run stops: zero, as every
	// deployment leaves it, is two seconds (maxReleaseTimeout), and a larger value is cut to that,
	// so it can only shorten the release (releaseBound). cmd/dispatch sets it in a test process
	// (DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT), since a test whose database stops answering at
	// shutdown waits the release out before the process exits.
	ReleaseTimeout time.Duration
}

// releaseBound is how long the worker's release of its hold may take: maxReleaseTimeout, or
// c.ReleaseTimeout where that is set and shorter.
func (c Config) releaseBound() time.Duration {
	if c.ReleaseTimeout > 0 {
		return min(c.ReleaseTimeout, maxReleaseTimeout)
	}
	return maxReleaseTimeout
}

type runner struct {
	Config
	holder               uuid.UUID
	warnedOlder          bool
	afterIssueMarks      func(context.Context) error
	beforeBatchCommit    func(context.Context) error
	beforeActivationFill func(context.Context) error
	beforeReconcileWrite func(context.Context) error
	// afterPendingBatch runs after each batch of the reconcile's first pass commits, with the
	// pass's cursor, and reconcileBatchSize replaces batchSize in the reconcile (reconcileLimit):
	// test seams, unset outside tests.
	afterPendingBatch  func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error
	reconcileBatchSize int
	// activity is the relation the activation's wait set reads backends from in place of
	// pg_catalog.pg_stat_activity, with its pid, datname, usesysid and backend_type: a test seam
	// that stands in a backend of another type, unset outside tests.
	activity string
}

// Run runs search upkeep until ctx ends. Start it after the process begins serving.
func Run(ctx context.Context, cfg Config) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	r := runner{Config: cfg, holder: uuid.New()}
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for ctx.Err() == nil {
		g, err := ReadGate(ctx, cfg.Leases)
		if err == nil {
			r.noteGate(g)
			var hold *duty.Hold
			hold, err = duty.TryHold(ctx, cfg.Leases, HoldName, r.holder, duty.HoldOptions{
				TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second, Logger: cfg.Logger,
			})
			if hold != nil {
				r.Logger.Info("dispatch upkeep: took the hold", "holder", r.holder)
				err = r.underHold(ctx, hold, tick.C)
				release, done := context.WithTimeout(context.WithoutCancel(ctx), r.releaseBound())
				if releaseErr := hold.Release(release); releaseErr != nil {
					r.Logger.Warn("dispatch upkeep: release the hold", "error", releaseErr)
				}
				done()
			}
		}
		if err != nil && ctx.Err() == nil {
			r.Logger.Warn("dispatch upkeep: the hold ended", "holder", r.holder, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (r *runner) noteGate(g Gate) {
	unexpected := g.older && !g.KeptTriggers
	if unexpected && !r.warnedOlder {
		r.Logger.Warn("dispatch upkeep: an older process registered without the kept triggers")
	}
	r.warnedOlder = unexpected
}

func (r *runner) underHold(parent context.Context, hold *duty.Hold, tick <-chan time.Time) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	go func() {
		select {
		case <-hold.Lost():
			cancel(duty.ErrHoldLost)
		case <-ctx.Done():
		}
	}()

	periodic := true
	wake := r.Wake
	for ctx.Err() == nil {
		g, err := ReadGate(ctx, r.Leases)
		if err == nil {
			r.noteGate(g)
			switch {
			case g.On:
				var more bool
				more, err = r.batch(ctx)
				if err == nil && more {
					periodic = false
					continue
				}
			case periodic && g.canStart:
				err = r.activate(ctx)
				if err == nil {
					periodic = false
					continue
				}
			case periodic && (g.KeptTriggers && g.older || !g.marking):
				err = r.gateOff(ctx)
			}
		}
		if errors.Is(err, duty.ErrHoldLost) {
			return err
		}
		if err != nil && ctx.Err() == nil && !errors.Is(err, errGateChanged) {
			r.Logger.Warn("dispatch upkeep: work did not commit", "error", err)
		}
		periodic = false
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick:
			periodic = true
		case _, ok := <-wake:
			if !ok {
				wake = nil
			}
		}
	}
	return context.Cause(ctx)
}

var errGateChanged = errors.New("the search upkeep gate changed")

// errNoBatchWrites returns an empty batch without taking the final hold lock.
var errNoBatchWrites = errors.New("the batch made no writes")

func (r *runner) checkHold(ctx context.Context, tx pgx.Tx, lock bool) error {
	err := duty.CheckHolder(ctx, tx, HoldName, r.holder, lock)
	if err != nil && err != duty.ErrHoldLost {
		return fmt.Errorf("check the search upkeep hold: %w", err)
	}
	return err
}

// write does not take the hold's share lock until its last statement, so a batch
// waiting for an owner or a slot cannot block the hold's renewal.
func (r *runner) write(ctx context.Context, work func(pgx.Tx) error) error {
	tx, err := r.Leases.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollback(ctx, tx)
	if err := r.checkHold(ctx, tx, false); err != nil {
		return err
	}
	if err := work(tx); err != nil {
		if err == errNoBatchWrites {
			return nil // The deferred rollback releases this read-only batch.
		}
		return err
	}
	if err := r.checkHold(ctx, tx, true); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *runner) gateOff(ctx context.Context) error {
	return r.write(ctx, func(tx pgx.Tx) error {
		if err := lockState(ctx, tx); err != nil {
			return err
		}
		g, err := ReadGateInTx(ctx, tx)
		if err != nil {
			return err
		}
		if g.KeptTriggers && g.older {
			if _, err := tx.Exec(ctx, `update search_upkeep_state set older_seen_at = clock_timestamp(),
				marking = false, activated_at = null where id`); err != nil {
				return err
			}
			g.marking = false
		}
		if g.marking {
			return nil
		}
		rows, err := tx.Query(ctx, firstMarks, OwnSources, batchSize)
		if err != nil {
			return err
		}
		ids := make([]int64, 0, batchSize)
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id, nil, nil); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return deleteMarks(ctx, tx, ids)
	})
}

// lockState takes the state row for tx, a wait that lifts only the session's default
// statement_timeout and keeps any bound tx set of its own (store.ExecLockWait): a writer of the
// row ahead, an activation or a registration's trigger, holds it through its whole transaction.
func lockState(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `select id from search_upkeep_state where id for update`)
}
