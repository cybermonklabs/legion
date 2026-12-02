package upkeep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// Channel carries commit notifications from the search upkeep mark triggers.
	Channel      = "dispatch_upkeep"
	holdName     = "search-upkeep"
	pollInterval = time.Second
)

// ReserveLeases reserves the worker's connection and its hold renewal's connection.
func ReserveLeases(callers *store.LeaseCallers) (*pgxpool.Pool, error) {
	return callers.ForAll("search upkeep", "search upkeep hold renewal")
}

// Config joins the worker to the server's notification hub and serving lifetime.
type Config struct {
	Leases  *pgxpool.Pool
	Serving <-chan struct{}
	Wake    <-chan struct{}
	Logger  *slog.Logger
}

type runner struct {
	Config
	holder               uuid.UUID
	afterIssueMarks      func(context.Context) error
	beforeBatchCommit    func(context.Context) error
	beforeActivationFill func(context.Context) error
	beforeReconcileWrite func(context.Context) error
}

// Run waits for the process to serve, then runs search upkeep until ctx ends.
func Run(ctx context.Context, cfg Config) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	r := runner{Config: cfg, holder: uuid.New()}
	select {
	case <-ctx.Done():
		return
	case <-cfg.Serving:
	}

	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	warned := false
	for ctx.Err() == nil {
		g, err := ReadGate(ctx, cfg.Leases)
		if err == nil {
			unexpected := g.older && !g.KeptTriggers
			if unexpected && !warned {
				r.Logger.Warn("dispatch upkeep: an older process registered without the kept triggers")
			}
			warned = unexpected
			var hold *duty.Hold
			hold, err = duty.TryHold(ctx, cfg.Leases, holdName, r.holder, duty.HoldOptions{
				TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second, Logger: cfg.Logger,
			})
			if hold != nil {
				r.Logger.Info("dispatch upkeep: took the hold", "holder", r.holder)
				err = r.underHold(ctx, hold, tick.C, &warned)
				release, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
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

func (r *runner) underHold(parent context.Context, hold *duty.Hold, tick <-chan time.Time, warned *bool) error {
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
			unexpected := g.older && !g.KeptTriggers
			if unexpected && !*warned {
				r.Logger.Warn("dispatch upkeep: an older process registered without the kept triggers")
			}
			*warned = unexpected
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

func (r *runner) checkHold(ctx context.Context, tx pgx.Tx, lock bool) error {
	query := `select holder = $2 and expires_at > clock_timestamp() from duty_holds where name = $1`
	if lock {
		query += ` for share`
	}
	var mine bool
	err := tx.QueryRow(ctx, query, holdName, r.holder).Scan(&mine)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !mine {
		return duty.ErrHoldLost
	}
	if err != nil {
		return fmt.Errorf("check the search upkeep hold: %w", err)
	}
	return nil
}

// write does not take the hold's share lock until its last statement, so a batch
// waiting for an owner or a slot cannot block the hold's renewal.
func (r *runner) write(ctx context.Context, work func(pgx.Tx) error) error {
	tx, err := r.Leases.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := r.checkHold(ctx, tx, false); err != nil {
		return err
	}
	if err := work(tx); err != nil {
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
		g, err := readGate(ctx, tx)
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

func lockState(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select id from search_upkeep_state where id for update`)
	return err
}
