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

// PruneAppliedDeliveries removes what the delivery intake and the CI intake keep of a delivery once
// it is past its retention: the claims of deliveries applied before before, and the receipt rows and
// withdrawals published more than 72 hours (contracts.GitHubCIReceiptTTL) before before's retention
// ends. A receipt row goes once no row of its delivery is uncovered (ci_receipt_uncovered), and a
// first receipt with no accepted copy (copy_seq 0) goes at 72 hours also where it still holds its
// context: 72 hours makes such a row eligible, and the reconcile pass that next reaches this prune
// ends its hold (20270101091002_ci_receipt_copy_proof); the commit marks the check states of each
// head whose first receipt it removes owed, as the commit that ends such a hold by the one-minute
// rule does (recordAppliedReceipts). The rolling-upgrade guard below keeps a row, of either kind,
// whose status answer a status receipt of the same delivery and context in another stream epoch still
// needs, while that receipt is uncovered; that receipt holds the same context, on main too.
func PruneAppliedDeliveries(ctx context.Context, pool *store.Pool, before time.Time) (int64, error) {
	receiptBefore := before.Add(AppliedDeliveriesKept - contracts.GitHubCIReceiptTTL)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := cievents.SettleReceiptsByStatusVersion(ctx, tx); err != nil {
		return 0, err
	}
	var pruned, marked int64
	if err := tx.QueryRow(ctx, `with removed as (
			delete from applied_deliveries a where a.applied_at < $1 and not exists (
				select 1 from delivery_owed_envelopes o where o.delivery_guid = a.delivery_id
			) returning a.delivery_id, a.effect
		), preserve as (
			update ci_receipt_debts d set answered_through = d.raw_seq from removed a
			where d.received_at >= $2 and d.answered_through < d.raw_seq
				and d.delivery_guid = a.delivery_id and a.effect = 'ci_' || d.kind
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)
		), discard as (
			delete from ci_receipt_debts d where d.received_at < $2 and (d.copy_seq = 0 or not exists (
				select 1 from ci_receipt_uncovered u where
					(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
					(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid)))
				-- A rolling upgrade can still need this answer to settle its sibling.
				and (d.answered_status_created_at is null or not exists (
					select 1 from ci_receipt_debts sibling
					join ci_receipt_uncovered u using (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid)
					where sibling.delivery_guid = d.delivery_guid and sibling.stream_epoch <> d.stream_epoch
						and sibling.kind = 'status'
						and (sibling.repo, sibling.head_sha, sibling.kind, sibling.object_id, sibling.context, sibling.attempt) =
							(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
						and (d.answered_status_created_at > sibling.status_created_at
							or (d.answered_status_created_at = sibling.status_created_at and (sibling.status_id is null
								or d.answered_status_id is null or sibling.status_id <= d.answered_status_id)))))
			returning d.repo, d.head_sha, d.copy_seq, d.raw_seq, d.answered_through
		), ended as (
			select check_states_owe_commit(h.repo, h.head_sha) from (
				select distinct repo, head_sha from discard where copy_seq = 0 and raw_seq > answered_through
			) h
		), withdrawals as (
			-- A withdrawal goes 72 hours after its publish, as the receipt rows do: the first receipt it
			-- names was published before it, so it has left ci_receipt_uncovered by then. The
			-- statement's one snapshot judges the receipt rows above with these rows still in place.
			delete from ci_receipt_withdrawals w where w.received_at < $2
		)
		select (select count(*) from removed), (select count(*) from ended)`, before, receiptBefore).Scan(&pruned, &marked); err != nil {
		return 0, err
	}
	return pruned, tx.Commit(ctx)
}
