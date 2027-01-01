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

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	Channel           = "dispatch_upkeep"
	HoldName          = "search-upkeep"
	pollInterval      = time.Second
	maxReleaseTimeout = 2 * time.Second
	rollbackTimeout   = 2 * time.Second
	gateTimeout       = 5 * time.Second
)

func rollback(ctx context.Context, tx pgx.Tx) {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_ = tx.Rollback(bounded)
}

// LeaseCallers returns the names that boot reserves for the search upkeep: its work and its hold's
// renewal.
func LeaseCallers() []string { return []string{"search upkeep", "search upkeep hold renewal"} }

// Leases is what the search upkeep takes, renews and works under its hold through.
type Leases interface {
	duty.Holds
	store.Queryer
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

type Config struct {
	Leases         Leases
	Wake           <-chan struct{}
	Logger         *slog.Logger
	ReleaseTimeout time.Duration
}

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
	on                   bool
	askedAt              time.Time
	afterIssueMarks      func(context.Context) error
	beforeBatchCommit    func(context.Context) error
	beforeActivationFill func(context.Context, pgx.Tx) error
	beforeReconcileWrite func(context.Context) error
	afterPendingBatch    func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error
	reconcileBatchSize   int
	markBatchSize        int
	markAfter            int64
	beforeHeldRetry      func()
	activity             string
}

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
			r.on = false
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

func (r *runner) keepGate(g Gate) {
	r.noteGate(g)
	r.on, r.askedAt = g.On, time.Now()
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
		g, err := Gate{On: true}, error(nil)
		if !r.on {
			if g, err = ReadGate(ctx, r.Leases); err == nil {
				r.keepGate(g)
			}
		}
		if err == nil {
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
		if err != nil {
			r.on = false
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

var errNoBatchWrites = errors.New("the batch made no writes")

func (r *runner) checkHold(ctx context.Context, tx pgx.Tx, lock bool) error {
	err := duty.CheckHolder(ctx, tx, HoldName, r.holder, lock)
	if err != nil && err != duty.ErrHoldLost {
		return fmt.Errorf("check the search upkeep hold: %w", err)
	}
	return err
}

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
			return nil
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
		rows, err := tx.Query(ctx, firstMarks, OwnSources, batchSize, 0)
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

func lockState(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `select id from search_upkeep_state where id for update`)
}
