package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	effectPullRequestHead  = "pull_request_head"
	effectPullRequestEvent = "pull_request_event"
	effectAttribution      = "attribution_event"
	effectPullRequest      = "pull_request"
	effectRun              = "run"
	effectRunJobs          = "run_jobs"
	effectDeployedEvent    = "deployed_event"
	effectDeployRecorded   = "deploy_recorded"
	effectGitHubAuthority  = "github_authority"
	effectMergeWindow      = "merge_window"
	effectPushHandOff      = "push_hand_off"
	effectPushLostClose    = "push_lost_close"
)

const AppliedDeliveriesKept = 7 * 24 * time.Hour

// PullRequestEventsHeardWithin is how recent a pull request delivery must be for
// PullRequestEventsArrive to answer yes, so that an answer naming no pull request headed at its
// commit may be held up to CommitPullHeldMost, and one naming only merged pull requests of issues up
// to CommitPullMergedHeldMost: the events that end such a hold are arriving.
const PullRequestEventsHeardWithin = 24 * time.Hour

func PullRequestEventsArrive(ctx context.Context, q store.Queryer) (bool, error) {
	var arrive bool
	if err := q.QueryRow(ctx, `
		select exists (
			select 1 from applied_deliveries
			where effect in ($1, $2) and applied_at > now() - $3::interval
		)
	`, effectPullRequestHead, effectPullRequestEvent, PullRequestEventsHeardWithin).Scan(&arrive); err != nil {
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

func claimEffect(ctx context.Context, tx pgx.Tx, effect string) (bool, error) {
	delivery := deliveryIDOf(ctx)
	if delivery == "" {
		return true, nil
	}
	return cievents.ClaimEffect(ctx, tx, delivery, effect)
}

func queueAttributionEffect(ctx context.Context, batch *store.WriteBatch) {
	if delivery := deliveryIDOf(ctx); delivery != "" {
		cievents.QueueEffect(batch, delivery, effectAttribution)
	}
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

func appliedOnce(ctx context.Context, db windowDB, effect string, write func(q dbWriter) error) error {
	if deliveryIDOf(ctx) == "" {
		return write(db)
	}
	return appliedInTx(ctx, db, effect, write)
}

func beginWindowWrite(ctx context.Context, db windowDB) (pgx.Tx, error) {
	if pool, ok := db.(duty.Writer); ok {
		return duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	}
	return db.Begin(ctx)
}

func appliedInTx(ctx context.Context, db windowDB, effect string, write func(q dbWriter) error) error {
	tx, err := beginWindowWrite(ctx, db)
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

// PruneAppliedDeliveries clears a retry marker before retiring the authority receipt that
// proves the stopped event already applied. It takes the locks in the order used by intake.
func PruneAppliedDeliveries(ctx context.Context, pool *store.Pool, before time.Time) (int64, error) {
	receiptBefore := before.Add(AppliedDeliveriesKept - contracts.GitHubCIReceiptTTL)
	var pruned int64
	err := pool.QueryRow(ctx, `with cleared_markers as (
			delete from delivery_authority_retry_attempts m where exists (
				select from applied_deliveries a where a.delivery_id = m.delivery_guid and a.effect = $3
			) returning m.delivery_guid
		), removed as (
			delete from applied_deliveries a where a.applied_at < $1 and not exists (
				select 1 from delivery_owed_envelopes o where o.delivery_guid = a.delivery_id
			) and (
				a.effect <> $3
				or not exists (select from delivery_authority_retry_attempts m where m.delivery_guid = a.delivery_id)
				or exists (select from cleared_markers m where m.delivery_guid = a.delivery_id)
			) returning a.delivery_id, a.effect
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
		select count(*) from removed`, before, receiptBefore, effectGitHubAuthority).Scan(&pruned)
	return pruned, err
}
