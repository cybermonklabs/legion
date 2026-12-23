package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	effectPullRequestHead = "pull_request_head"
	effectAttribution     = "attribution_event"
	effectPullRequest     = "pull_request"
	effectRun             = "run"
	effectRunJobs         = "run_jobs"
	effectDeployedEvent   = "deployed_event"
	effectDeployRecorded  = "deploy_recorded"
	effectGitHubAuthority = "github_authority"
)

// AppliedDeliveriesKept is how long a delivery's effects stay recorded: more than twice the three
// days of deliveries the redelivery sweep asks GitHub for (redeliver/index.go keeps 72 hours).
const AppliedDeliveriesKept = 7 * 24 * time.Hour

// PullRequestEventsArrive reports whether the delivery intake applied a GitHub pull_request
// delivery's head (applied_deliveries, effect pull_request_head) within the last
// CommitPullHeldMost, by the database's clock. Only the intake records an applied delivery, so
// Dispatch's own read-throughs cannot make the evidence.
func PullRequestEventsArrive(ctx context.Context, q store.Queryer) (bool, error) {
	var arrive bool
	if err := q.QueryRow(ctx, `
		select exists (
			select 1 from applied_deliveries
			where effect = $1 and applied_at > now() - $2::interval
		)
	`, effectPullRequestHead, CommitPullHeldMost).Scan(&arrive); err != nil {
		return false, fmt.Errorf("read whether GitHub's pull request deliveries arrive: %w", err)
	}
	return arrive, nil
}

type deliveryIDKey struct{}

func withDeliveryID(ctx context.Context, delivery string) context.Context {
	if delivery == "" {
		return ctx
	}
	return context.WithValue(ctx, deliveryIDKey{}, delivery)
}

func deliveryIDOf(ctx context.Context) string {
	delivery, _ := ctx.Value(deliveryIDKey{}).(string)
	return delivery
}

type dbWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// A held claim rolls its effect's transaction back and is waited for outside it (retryClaim), so no claim waits inside one.
const claimLockTry = time.Millisecond

const (
	claimInsert = `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
		on conflict (delivery_id, effect) do nothing`
	claimSaveTimeout    = `select set_config('dispatch.claim_lock_timeout', current_setting('lock_timeout'), true)`
	claimSetTimeout     = `select set_config('lock_timeout', $1, true)`
	claimRestoreTimeout = `select set_config('lock_timeout', current_setting('dispatch.claim_lock_timeout'), true)`
)

type claimBusy struct {
	delivery, effect string
}

func (b *claimBusy) Error() string {
	return fmt.Sprintf("another transaction holds the claim of effect %q of delivery %s", b.effect, b.delivery)
}

func claimEffect(ctx context.Context, tx pgx.Tx, effect string) (bool, error) {
	delivery := deliveryIDOf(ctx)
	if delivery == "" {
		return true, nil
	}
	bounds := &pgx.Batch{}
	bounds.Queue(claimSaveTimeout)
	bounds.Queue(claimSetTimeout, strconv.FormatInt(claimLockTry.Milliseconds(), 10))
	err := tx.SendBatch(ctx, bounds).Close()
	claimed := false
	if err == nil {
		batch := &pgx.Batch{}
		batch.Queue(claimInsert, delivery, effect).Exec(func(tag pgconn.CommandTag) error {
			claimed = tag.RowsAffected() == 1
			return nil
		})
		batch.Queue(claimRestoreTimeout)
		err = tx.SendBatch(ctx, batch).Close()
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if store.IsLockNotAvailable(err) {
		return false, &claimBusy{delivery: delivery, effect: effect}
	}
	return claimed, err
}

// retryClaim runs attempt, one whole transaction of an effect with its claim (claimEffect). When
// attempt answers a *claimBusy, it has rolled its transaction back, with every lock it took. Then
// waitForClaim waits for the older writer outside any transaction, and attempt runs again from its
// start: it takes its locks again in their original order, and then the claim. There is no cap on
// attempts. Only ctx ends the retries, and its error is kept.
func retryClaim[T any](ctx context.Context, pool *store.Pool, attempt func() (T, error)) (T, error) {
	for {
		answer, err := attempt()
		var busy *claimBusy
		if !errors.As(err, &busy) {
			return answer, err
		}
		if err := waitForClaim(ctx, pool, busy); err != nil {
			var none T
			return none, fmt.Errorf("wait for the claim of effect %q of delivery %s: %w", busy.effect, busy.delivery, err)
		}
	}
}

// waitForClaim waits for busy's claim in explicit probe transactions that ALWAYS roll back. An
// implicit insert would commit a claim without its effect, and a redelivery would then lose that
// effect. Each probe is fresh and holds no other lock. Its insert is bounded whole by a local
// statement_timeout, and each lock it waits for by a local lock_timeout, of SessionLockTry, or what
// is left before ctx's deadline where that is less (at least a millisecond, since 0 turns a bound
// off), as waitForOwnerRow bounds an owner row try. The statement bound covers successive
// conflicting writers within one insert, not only each lock acquisition. A probe ends at its own
// bound, never at a context of its own: pgx answers a context that ends mid-statement by closing
// the connection, so a probe context begun before BEGIN, ending before the same-length SQL bounds
// begun after it, would close a pooled connection at each probe. A 55P03 or 57014
// (pg_cancel_backend included) starts a fresh probe only after the rollback. ctx keeps its own
// deadline, and only its end stops the probes, with its error; there is no cap on attempts.
func waitForClaim(ctx context.Context, pool *store.Pool, busy *claimBusy) error {
	deadline, bounded := ctx.Deadline()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		bound := store.SessionLockTry
		if bounded {
			left := time.Until(deadline)
			if left <= 0 {
				<-ctx.Done()
				return ctx.Err()
			}
			bound = min(bound, left)
		}
		err := probeClaim(ctx, pool, busy, bound)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			return nil
		}
		if store.TryEndedAtBound(err) {
			continue
		}
		return err
	}
}

// probeClaim never commits, even when its insert succeeds. Its insert, and each lock that insert
// waits for, is bounded by bound (waitForClaim), set in a round trip of its own before the insert
// is parsed (claimEffect). Its rollback finishes before waitForClaim begins another probe or the
// effect is tried again.
func probeClaim(ctx context.Context, pool *store.Pool, busy *claimBusy, bound time.Duration) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	bounds := &pgx.Batch{}
	bounds.Queue(claimSetTimeout, strconv.FormatInt(store.StatementTimeout(bound).Milliseconds(), 10))
	bounds.Queue(store.StatementTimeoutSetting(bound))
	if err := tx.SendBatch(ctx, bounds).Close(); err != nil {
		return err
	}
	probe := &pgx.Batch{}
	probe.Queue(claimInsert, busy.delivery, busy.effect)
	return tx.SendBatch(ctx, probe).Close()
}

func effectClaimed(ctx context.Context, q dbWriter, effect string) (bool, error) {
	delivery := deliveryIDOf(ctx)
	if delivery == "" {
		return false, nil
	}
	var claimed bool
	err := q.QueryRow(ctx, `select exists (select 1 from applied_deliveries where delivery_id = $1 and effect = $2)`,
		delivery, effect).Scan(&claimed)
	return claimed, err
}

func appliedOnce(ctx context.Context, pool *store.Pool, effect string, write func(q dbWriter) error) error {
	if deliveryIDOf(ctx) == "" {
		return write(pool)
	}
	_, err := retryClaim(ctx, pool, func() (struct{}, error) {
		return struct{}{}, appliedOnceAttempt(ctx, pool, effect, write)
	})
	return err
}

// appliedOnceAttempt is one transaction of appliedOnce. It answers *claimBusy, having rolled back,
// where another transaction holds the effect's claim.
func appliedOnceAttempt(ctx context.Context, pool *store.Pool, effect string, write func(q dbWriter) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := claimEffect(ctx, tx, effect)
	if err != nil || !claimed {
		return err
	}
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PruneAppliedDeliveries deletes the records of the effects applied before before, and answers how
// many it deleted.
func PruneAppliedDeliveries(ctx context.Context, pool *store.Pool, before time.Time) (int64, error) {
	tag, err := pool.Exec(ctx, `delete from applied_deliveries where applied_at < $1`, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
