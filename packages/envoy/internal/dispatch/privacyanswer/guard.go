package privacyanswer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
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
// Clock defaults to the real clock. In a process with no NATS client, Client is nil: its checks answer for its own
// sockets from the database and store nothing, and Restrict refuses.
type Guard struct {
	Client *envoybus.PrivacyAnswer
	Clock  clock.Clock

	mu         sync.Mutex
	open       bool
	openSince  time.Time
	restricted []func()
}

// HeldOpen reports whether a check found nothing restricted within the last ListenerLifetime, counted from its start. No
// restriction made through Restrict can have committed while it does, since the first one waits RestrictWait
// after it stores its own answer.
func (g *Guard) HeldOpen() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.open && g.clock().Now().Sub(g.openSince) < ListenerLifetime
}

// OnRestricted registers f to run when a restriction ends an answer held open. f must not block.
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
	held, restricted := g.open, slices.Clone(g.restricted)
	g.open = false
	g.mu.Unlock()
	if !held {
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

func (g *Guard) connected() error {
	if g.Client == nil || !g.Client.Connected() {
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
	if _, err := g.Client.Write(ctx, value, previous); err != nil {
		return fmt.Errorf("store the %s privacy answer: %w", value, err)
	}
	return nil
}

// publish stores what a check found, where this process has a hub to store it in.
func (g *Guard) publish(ctx context.Context, value string, previous *uint64) error {
	if g.Client == nil {
		return nil
	}
	return g.write(ctx, value, previous)
}

// Restrict takes the transaction's first mutation lock, stores a new restricted answer, and waits for open answers to
// expire where no restriction stands yet.
// The caller must retain tx until its restrictive write commits.
func (g *Guard) Restrict(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(`+lockKey+`)`); err != nil {
		return fmt.Errorf("lock the privacy answer before restricting access: %w", err)
	}
	// Under the lock, so that no check that still stores open can hold it open again.
	g.endOpen()
	if err := g.write(envoybus.WithLockHeld(ctx), envoybus.PrivacyAnswerRestricted, nil); err != nil {
		return err
	}
	stands, err := restrictionStands(ctx, tx)
	if err != nil {
		return err
	}
	if !stands {
		if err := g.clock().Sleep(ctx, RestrictWait); err != nil {
			return fmt.Errorf("wait for open privacy answers to expire: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return holdsLock(ctx, tx, "ExclusiveLock")
}

func holdsLock(ctx context.Context, tx pgx.Tx, mode string) error {
	var held bool
	if err := tx.QueryRow(ctx, `
		select exists (
			select 1 from pg_catalog.pg_locks
			where pid = pg_backend_pid() and locktype = 'advisory'
				and classid = hashtext('dispatch-privacy-answer')::oid
				and objid = 0 and objsubid = 2 and mode = $1 and granted
		)
	`, mode).Scan(&held); err != nil {
		return fmt.Errorf("confirm the privacy answer transaction still holds its lock: %w", err)
	}
	if !held {
		return errors.New("the privacy answer transaction lost its lock")
	}
	return nil
}

// Check refreshes the stored answer without waiting for a restrictive transaction's lock. It shares that lock with the
// checks of other processes, so that none of them loses its round to another. Where the database does not answer, an
// open answer that the hub holds keeps the sockets open, as it keeps a listener delivering: the first restriction stores
// its own answer before its wait.
func (g *Guard) Check(ctx context.Context, db *store.Store) error {
	unanswered, unstored := g.checkDatabase(ctx, db)
	if unanswered == nil {
		return unstored
	}
	asked := g.clock().Now()
	if open, err := g.storedOpen(ctx); err == nil && open {
		g.holdOpen(asked)
	}
	return unanswered
}

// checkDatabase answers the failure of the database apart from the failure to store its answer.
func (g *Guard) checkDatabase(ctx context.Context, db *store.Store) (unanswered, unstored error) {
	began := g.clock().Now()
	ctx, cancel := g.clock().WithTimeout(store.WithSystemWork(ctx), checkTimeout)
	defer cancel()
	required, err := Required(ctx, db.Pool)
	if err != nil {
		return err, nil
	}
	if required {
		g.endOpen()
		return nil, g.publish(ctx, envoybus.PrivacyAnswerRestricted, nil)
	}
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin the privacy answer check: %w", err), nil
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+lockKey+`)`).Scan(&locked); err != nil {
		return fmt.Errorf("try the privacy answer lock: %w", err), nil
	}
	if !locked {
		return nil, nil
	}
	ctx = envoybus.WithLockHeld(ctx)
	var revision uint64
	var unread error
	if g.Client != nil {
		revision, unread = g.revision(ctx)
	}
	required, err = Required(ctx, tx)
	if err != nil {
		return err, nil
	}
	if required {
		g.endOpen()
		return nil, g.publish(ctx, envoybus.PrivacyAnswerRestricted, nil)
	}
	if err := holdsLock(ctx, tx, "ShareLock"); err != nil {
		return err, nil
	}
	// Restrict takes this same lock before its wait, so the mark needs nothing of the hub: a missing bucket or an
	// outage must not close the sockets.
	g.holdOpen(began)
	if unread != nil {
		return nil, unread
	}
	// A refused write leaves a newer answer in place: that of a check beside this one, or a restricted one.
	if err := g.publish(ctx, envoybus.PrivacyAnswerOpen, &revision); !envoybus.PrivacyAnswerMoved(err) {
		return nil, err
	}
	return nil, nil
}

func (g *Guard) storedOpen(ctx context.Context) (bool, error) {
	answer, err := g.read(ctx)
	return answer.Kind == envoybus.PrivacyAnswerPut && string(answer.Value) == envoybus.PrivacyAnswerOpen, err
}

func (g *Guard) revision(ctx context.Context) (uint64, error) {
	answer, err := g.read(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the privacy answer revision: %w", err)
	}
	return answer.Revision, nil
}

func (g *Guard) read(ctx context.Context) (envoybus.PrivacyAnswerEntry, error) {
	if err := g.connected(); err != nil {
		return envoybus.PrivacyAnswerEntry{}, err
	}
	ctx, cancel := g.clock().WithTimeout(ctx, hubTimeout)
	defer cancel()
	return g.Client.Read(ctx)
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
