package delivery

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// headClaimLockTry makes the head write's claim a short try, not a consumer timeout. A conflict
// rolls the whole effect transaction back before waitForHeadClaim waits for the older writer.
const headClaimLockTry = time.Millisecond

const (
	headClaimInsert = `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
		on conflict (delivery_id, effect) do nothing`
	headClaimSaveTimeout    = `select set_config('dispatch.head_claim_lock_timeout', current_setting('lock_timeout'), true)`
	headClaimSetTimeout     = `select set_config('lock_timeout', $1, true)`
	headClaimRestoreTimeout = `select set_config('lock_timeout', current_setting('dispatch.head_claim_lock_timeout'), true)`
)

var errHeadClaimBusy = errors.New("another transaction holds the delivery's head claim")

// tryHeadClaim is claimEffect for the head write alone. It saves the exact current lock_timeout,
// sets the short try, inserts the claim and restores that setting in separate statements of one
// batch. Other claimEffect callers keep their existing behavior. A successful claim stays atomic
// with the effect; a busy claim aborts the entire effect transaction and is never a caller refusal.
func tryHeadClaim(ctx context.Context, tx pgx.Tx) (bool, error) {
	delivery := deliveryIDOf(ctx)
	if delivery == "" {
		return true, nil
	}
	batch := &pgx.Batch{}
	batch.Queue(headClaimSaveTimeout)
	batch.Queue(headClaimSetTimeout, strconv.FormatInt(headClaimLockTry.Milliseconds(), 10))
	claimed := false
	batch.Queue(headClaimInsert, delivery, effectPullRequestHead).Exec(func(tag pgconn.CommandTag) error {
		claimed = tag.RowsAffected() == 1
		return nil
	})
	batch.Queue(headClaimRestoreTimeout)
	err := tx.SendBatch(ctx, batch).Close()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return false, errHeadClaimBusy
	}
	return claimed, err
}

// waitForHeadClaim probes the same claim in explicit transactions that ALWAYS roll back. An
// implicit insert would commit a claim without its effect and lose that effect on redelivery.
// Each fresh probe has the caller's deadline and a whole-attempt budget of SessionLockTry,
// including BEGIN and setup, as well as SQL statement_timeout and lock_timeout of that span.
// The statement bound covers successive conflicting writers within one insert, not only each
// lock acquisition. A 55P03 or 57014 (including pg_cancel_backend), or an expired probe while ctx
// still lives, starts a fresh probe only after rollback. There is no attempt cap.
func waitForHeadClaim(ctx context.Context, pool *store.Pool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		probeCtx, cancel := context.WithTimeout(ctx, store.SessionLockTry)
		err := probeHeadClaim(probeCtx, pool)
		expired := probeCtx.Err() != nil
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if expired || (errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014")) {
			continue
		}
		return err
	}
}

// probeHeadClaim never commits, even when its insert succeeds. Its rollback finishes before
// waitForHeadClaim begins another probe or the head's effect is tried again.
func probeHeadClaim(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	batch := &pgx.Batch{}
	batch.Queue(headClaimSetTimeout, strconv.FormatInt(store.SessionLockTry.Milliseconds(), 10))
	batch.Queue(store.StatementTimeoutSetting(store.SessionLockTry))
	batch.Queue(headClaimInsert, deliveryIDOf(ctx), effectPullRequestHead)
	return tx.SendBatch(ctx, batch).Close()
}
