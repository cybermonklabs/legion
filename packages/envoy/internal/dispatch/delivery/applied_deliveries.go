package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A GitHub delivery can reach the intake more than once: NATS hands an envelope back after a
// handler error, and Dispatch's redelivery sweep asks GitHub to send the deliveries of the last
// three days again. applied_deliveries keys each claim by GitHub's delivery ID (the envelope's
// SourceEventID) and the effect's name. The claim commits with the effect's write, or, for
// merge_window, with a successful park instead of the event's facts. A redelivery skips a claimed
// effect and can retry one that has no claim. The reconcile's own writes carry no delivery ID.

// The effects a delivery applies, each one write of its own: a pull request's head row with the
// attribution event it appends, its delivery row, a run, its jobs, each issue.deployed a delivery
// writes, the production deploys it records, the authority a GitHub authority event ends
// (applyGitHubAuthority), and the merge window's application or parking of the event.
const (
	effectPullRequestHead = "pull_request_head"
	effectAttribution     = "attribution_event"
	effectPullRequest     = "pull_request"
	effectRun             = "run"
	effectRunJobs         = "run_jobs"
	effectDeployedEvent   = "deployed_event"
	effectDeployRecorded  = "deploy_recorded"
	effectGitHubAuthority = "github_authority"
	effectMergeWindow     = "merge_window"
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

// withDeliveryID is ctx carrying the GitHub delivery whose envelope the intake handles: every
// effect written under it is written once for that delivery (appliedOnce, claimEffect).
func withDeliveryID(ctx context.Context, delivery string) context.Context {
	if delivery == "" {
		return ctx
	}
	return context.WithValue(ctx, deliveryIDKey{}, delivery)
}

// deliveryIDOf is the delivery ctx carries, "" for none.
func deliveryIDOf(ctx context.Context) string {
	delivery, _ := ctx.Value(deliveryIDKey{}).(string)
	return delivery
}

// dbWriter is what a write of one effect runs on: the pool, or the transaction that records the
// effect beside it.
type dbWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// claimEffect claims effect in tx for the delivery ctx carries. It returns false if the claim
// already exists. A ctx with no delivery claims nothing and returns true.
func claimEffect(ctx context.Context, tx pgx.Tx, effect string) (bool, error) {
	delivery := deliveryIDOf(ctx)
	if delivery == "" {
		return true, nil
	}
	tag, err := tx.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
		on conflict (delivery_id, effect) do nothing`, delivery, effect)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// effectClaimed reports whether the delivery ctx carries already has a claim for effect. It is
// false for a ctx with no delivery. The merge_window claim can come from a successful park, so
// its presence does not prove the event's facts were written.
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

// appliedOnce runs write as effect of the delivery ctx carries, once: in one transaction with the
// effect's claim, and not at all where the delivery applied the effect before. A ctx with no
// delivery runs write on db. When db is the event's transaction, Begin opens a savepoint.
func appliedOnce(ctx context.Context, db windowDB, effect string, write func(q dbWriter) error) error {
	if deliveryIDOf(ctx) == "" {
		return write(db)
	}
	tx, err := db.Begin(ctx)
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
