package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A GitHub delivery can reach the intake more than once: NATS hands an envelope back after a
// handler error, and Dispatch's redelivery sweep asks GitHub to send the deliveries of the last
// three days again. applied_deliveries records each effect a delivery applied, keyed by GitHub's
// delivery id (the envelope's SourceEventID) and the effect's name, in the transaction of the
// effect: a delivery seen again writes none of the effects it applied, and a failed apply records
// nothing, so its redelivery applies it again. The reconcile's own writes carry no delivery and
// are not keyed.

// The effects a delivery applies, each one write of its own: a pull request's head row with the
// attribution event it appends, its delivery row, a run, its jobs, each issue.deployed a delivery
// writes, the production deploys it records, and the authority a GitHub authority event ends
// (applyGitHubAuthority).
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

// claimEffect records in tx that the delivery ctx carries applied effect, and answers whether tx
// is to write the effect: false where the delivery applied it before. A ctx with no delivery claims
// nothing and answers true.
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

// effectClaimed reports whether the delivery ctx carries recorded effect before: false for a ctx
// with no delivery. A claim commits with its effect's write (claimEffect), so true says the write
// landed.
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
// delivery runs write on the pool.
func appliedOnce(ctx context.Context, pool *store.Pool, effect string, write func(q dbWriter) error) error {
	if deliveryIDOf(ctx) == "" {
		return write(pool)
	}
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
	// An exact raw claim must not become unread when its deduplication record leaves the database.
	receiptBefore := before.Add(AppliedDeliveriesKept - contracts.GitHubCIReceiptTTL)
	var pruned int64
	err := pool.QueryRow(ctx, `with removed as (
			delete from applied_deliveries where applied_at < $1 returning delivery_id, effect
		), preserve as (
			update ci_receipt_debts d set answered_through = d.raw_seq from removed a
			where d.received_at >= $2 and d.answered_through < d.raw_seq
				and d.delivery_guid = a.delivery_id and a.effect = 'ci_' || d.kind
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)
		), discard as (
			delete from ci_receipt_debts d where d.received_at < $2 and not exists (
				select 1 from ci_receipt_uncovered u where
					(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
					(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid))
		)
		select count(*) from removed`, before, receiptBefore).Scan(&pruned)
	return pruned, err
}
