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
	effectPushHandOff     = "push_hand_off"
	// effectRunRead is a workflow delivery whose run GitHub answered unfinished, stored in the
	// run's own write (UpsertRun): the delivery is handled, and the run's completion is its own
	// later delivery's to read.
	effectRunRead = "run_read"
	// effectResultsReadOwed is a completed CI-results delivery whose read GitHub answered pending
	// or failed: the delivery is handled, and the CI-results repair pass (CIResultsRepair) owes
	// the run's read, as it owes every completed run with no recorded read. Its name keeps clear of
	// the CI receipts' "ci_<kind>" effects.
	effectResultsReadOwed = "results_read_owed"
	// effectJobEvent is a job event the job intake received (JobIntake.receive): a repeat of it
	// schedules no read of the run's jobs.
	effectJobEvent = "job_event"
)

const AppliedDeliveriesKept = 7 * 24 * time.Hour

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

func claimEffect(ctx context.Context, tx dbWriter, effect string) (bool, error) {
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

// anyEffectClaimed is whether the delivery in ctx claimed any of effects; a ctx with no delivery
// id claimed none.
func anyEffectClaimed(ctx context.Context, q dbWriter, effects ...string) (bool, error) {
	delivery := deliveryIDOf(ctx)
	if delivery == "" {
		return false, nil
	}
	var claimed bool
	err := q.QueryRow(ctx, `select exists (select 1 from applied_deliveries where delivery_id = $1 and effect = any($2))`,
		delivery, effects).Scan(&claimed)
	return claimed, err
}

func appliedOnce(ctx context.Context, db windowDB, effect string, write func(q dbWriter) error) error {
	if deliveryIDOf(ctx) == "" {
		return write(db)
	}
	return appliedInTx(ctx, db, effect, write)
}

func appliedInTx(ctx context.Context, db windowDB, effect string, write func(q dbWriter) error) error {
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

func PruneAppliedDeliveries(ctx context.Context, pool *store.Pool, before time.Time) (int64, error) {
	receiptBefore := before.Add(AppliedDeliveriesKept - contracts.GitHubCIReceiptTTL)
	var pruned int64
	err := pool.QueryRow(ctx, `with removed as (
			delete from applied_deliveries a where a.applied_at < $1 and not exists (
				select 1 from delivery_owed_envelopes o where o.delivery_guid = a.delivery_id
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
		select count(*) from removed`, before, receiptBefore).Scan(&pruned)
	return pruned, err
}
