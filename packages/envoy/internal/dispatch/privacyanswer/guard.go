//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-10021
//envoyboundary:allow handle bus.Client.ConnectedConn dispatch://INFRA-10021

// Package privacyanswer orders restrictive database writes with the hub's stored privacy answer.
package privacyanswer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// RefreshEvery bounds the interval between stored-answer checks.
	RefreshEvery = 5 * time.Second
	// ListenerLifetime is the longest a listener can retain an open answer.
	ListenerLifetime = 30 * time.Second
	// RestrictWait outlasts every listener's retained open answer before a restriction can commit.
	RestrictWait = ListenerLifetime + 5*time.Second
)

const checkTimeout = 2 * time.Second
const hubTimeout = time.Second
const lockKey = `hashtext('dispatch-privacy-answer'), 0`

// Guard publishes the privacy answer before a restrictive transaction changes access.
// Clock defaults to the real clock.
type Guard struct {
	Client *bus.Client
	Clock  clock.Clock
}

// Required reports whether the database requires recipient checks, including a project's latest closing preparation.
func Required(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select exists (select 1 from public.projects where visibility = 'private')
				or exists (select 1 from public.people where member_kind = 'restricted')
				or exists (
					select 1 from (
						select distinct on (project_key) state
						from public.project_privacy_preparations
						order by project_key, revision desc
					) latest where state in ('preparing', 'committed')
				)
		`).Scan(&required)
	})
	if err != nil {
		return false, fmt.Errorf("read whether the privacy answer must be restricted: %w", err)
	}
	return required, nil
}

func (g *Guard) clock() clock.Clock {
	if g.Clock != nil {
		return g.Clock
	}
	return clock.Real()
}

func (g *Guard) connected() error {
	if g.Client == nil || g.Client.ConnectedConn() == nil {
		return errors.New("the privacy answer requires a connected NATS client")
	}
	return nil
}

func (g *Guard) write(ctx context.Context, value string, previous *uint64) error {
	ctx, cancel := g.clock().WithTimeout(ctx, hubTimeout)
	defer cancel()
	if err := g.connected(); err != nil {
		return err
	}
	if _, err := bus.WritePrivacyAnswer(ctx, g.Client, value, previous); err != nil {
		return fmt.Errorf("store the %s privacy answer: %w", value, err)
	}
	return nil
}

// Restrict takes the transaction's first mutation lock, stores a new restricted answer, and waits for open answers to expire.
// The caller must retain tx until its restrictive write commits.
func (g *Guard) Restrict(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(`+lockKey+`)`); err != nil {
		return fmt.Errorf("lock the privacy answer before restricting access: %w", err)
	}
	if err := g.write(bus.WithLockHeld(ctx), bus.PrivacyAnswerRestricted, nil); err != nil {
		return err
	}
	if err := g.clock().Sleep(ctx, RestrictWait); err != nil {
		return fmt.Errorf("wait for open privacy answers to expire: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := holdsLock(ctx, tx); err != nil {
		return err
	}
	return nil
}

func holdsLock(ctx context.Context, tx pgx.Tx) error {
	var held bool
	if err := tx.QueryRow(ctx, `
		select exists (
			select 1 from pg_catalog.pg_locks
			where pid = pg_backend_pid() and locktype = 'advisory'
				and classid = hashtext('dispatch-privacy-answer')::oid
				and objid = 0 and objsubid = 2 and mode = 'ExclusiveLock' and granted
		)
	`).Scan(&held); err != nil {
		return fmt.Errorf("confirm the privacy answer transaction still holds its lock: %w", err)
	}
	if !held {
		return errors.New("the privacy answer transaction lost its lock")
	}
	return nil
}

// Check refreshes the stored answer without waiting for a restrictive transaction's lock.
func (g *Guard) Check(ctx context.Context, db *store.Store) error {
	if err := g.connected(); err != nil {
		return err
	}
	ctx, cancel := g.clock().WithTimeout(store.WithSystemWork(ctx), checkTimeout)
	defer cancel()
	required, err := Required(ctx, db.Pool)
	if err != nil {
		return err
	}
	if required {
		return g.write(ctx, bus.PrivacyAnswerRestricted, nil)
	}
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin the privacy answer check: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(`+lockKey+`)`).Scan(&locked); err != nil {
		return fmt.Errorf("try the privacy answer lock: %w", err)
	}
	if !locked {
		return nil
	}
	ctx = bus.WithLockHeld(ctx)
	readCtx, stopRead := g.clock().WithTimeout(ctx, hubTimeout)
	answer, err := bus.ReadPrivacyAnswer(readCtx, g.Client)
	stopRead()
	if err != nil {
		return fmt.Errorf("read the privacy answer revision: %w", err)
	}
	required, err = Required(ctx, tx)
	if err != nil {
		return err
	}
	if required {
		return g.write(ctx, bus.PrivacyAnswerRestricted, nil)
	}
	if err := holdsLock(ctx, tx); err != nil {
		return err
	}
	return g.write(ctx, bus.PrivacyAnswerOpen, &answer.Revision)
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
				slog.WarnContext(ctx, "dispatch: could not refresh the stored privacy answer", "error", err)
			}
			ticks.Next()
		}
	}
}
