package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var DeployedEventActor = model.Actor{Kind: "system", ID: "delivery-timeline"}

type shippedPullRequest struct {
	Repo        string
	Number      int
	IssueKey    string
	RunID       int64
	CompletedAt time.Time
}

const deployedEventRecorded = `exists (
				select 1 from delivery_pull_requests recorded
				where lower(recorded.repo) = lower(pr.repo) and recorded.number = pr.number and recorded.issue_key = pr.issue_key
					and recorded.deploy_id = pr.deploy_id and recorded.deployed_event_at is not null
			)`

func RecordDeployedEvents(ctx context.Context, pool *store.Pool, settings DeliverySettings, broker *events.Broker) (int, error) {
	shipped, err := listUnrecordedShipped(ctx, pool, settings.DeployRepo)
	if err != nil {
		return 0, err
	}
	ctx = store.WithBackgroundPass(ctx)
	written := 0
	for _, pr := range shipped {
		wrote, err := recordDeployedEvent(ctx, pool, broker, pr)
		if err != nil {
			return written, fmt.Errorf("record issue.deployed for %s#%d on %s: %w", pr.Repo, pr.Number, pr.IssueKey, err)
		}
		if wrote {
			written++
		}
	}
	return written, nil
}

func (in *Intake) recordDeployed(ctx context.Context, settings DeliverySettings) {
	written, err := RecordDeployedEvents(ctx, in.pool, settings, in.events)
	if written > 0 {
		in.tuning.log.Info("dispatch delivery: recorded issue.deployed", "events", written, "by", "intake")
	}
	if fencedOut(ctx) {
		return
	}
	if err != nil {
		in.tuning.log.Error("dispatch delivery: record issue.deployed after an envelope", "error", err)
	}
	if _, err := RecordProductionDeploys(ctx, in.pool, in.events, settings); err != nil && !fencedOut(ctx) {
		in.tuning.log.Error("dispatch delivery: record production deploys after an envelope", "error", err)
	}
}

func listUnrecordedShipped(ctx context.Context, pool *store.Pool, deployRepo string) ([]shippedPullRequest, error) {
	rows, err := pool.Query(ctx, `
		select pr.repo, pr.number, pr.issue_key, ship.ship_run, ship.ship_at
		from delivery_pull_requests pr
		`+pullRequestShipJoin("pr")+`
		where lower(pr.repo) = lower($1) and pr.merged_at is not null and pr.issue_key is not null
			and pr.deployed_event_at is null and ship.ship_run is not null and not `+deployedEventRecorded+`
		order by pr.merged_at, (pr.repo || '#' || pr.number) collate "C"
	`, deployRepo)
	if err != nil {
		return nil, fmt.Errorf("list shipped pull requests without their issue.deployed: %w", err)
	}
	defer rows.Close()
	var shipped []shippedPullRequest
	for rows.Next() {
		var pr shippedPullRequest
		if err := rows.Scan(&pr.Repo, &pr.Number, &pr.IssueKey, &pr.RunID, &pr.CompletedAt); err != nil {
			return nil, err
		}
		shipped = append(shipped, pr)
	}
	return shipped, rows.Err()
}

func recordDeployedEvent(ctx context.Context, pool *store.Pool, broker *events.Broker, pr shippedPullRequest) (recorded bool, err error) {
	var event model.Event
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "deployed-event", Subject: pr.IssueKey,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := duty.CheckFence(ctx, tx); err != nil {
				return err
			}
			if err := lockHeadLinkReadOf(ctx, tx, pr.Repo, pr.Number); err != nil {
				return err
			}
			return store.LockOwner(ctx, tx, store.IssueOwner(pr.IssueKey))
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			var deploy int64
			switch err := tx.QueryRow(ctx, `
				select ship.ship_deploy, ship.ship_run, ship.ship_at
				from delivery_pull_requests pr
				`+pullRequestShipJoin("pr")+`
				where pr.repo = $1 and pr.number = $2 and pr.issue_key = $3 and pr.merged_at is not null and pr.deployed_event_at is null
					and ship.ship_run is not null and not `+deployedEventRecorded+`
			`, pr.Repo, pr.Number, pr.IssueKey).Scan(&deploy, &pr.RunID, &pr.CompletedAt); {
			case errors.Is(err, pgx.ErrNoRows):
				return tx.Rollback(ctx)
			case err != nil:
				return fmt.Errorf("read the deploy of the pull request again: %w", err)
			}
			claimed, err := claimEffect(ctx, tx, fmt.Sprintf("%s %s#%d", effectDeployedEvent, strings.ToLower(pr.Repo), pr.Number))
			if err != nil {
				return err
			}
			if !claimed {
				return tx.Rollback(ctx)
			}
			event, err = broker.Append(ctx, tx, model.IssueDeployed.New(model.Event{IssueKey: &pr.IssueKey}, DeployedEventActor,
				model.IssueDeployedEventPayload{Repo: pr.Repo, Number: pr.Number, RunID: pr.RunID, CompletedAt: pr.CompletedAt.UTC()}))
			if err != nil {
				return err
			}
			var marked int64
			batch := &store.LockBatch{}
			queuePullRequestRowLocks(batch, PullRequestKey{Repo: pr.Repo, Number: pr.Number})
			batch.Queue(`
				update delivery_pull_requests pr set deployed_event_at = now()
				where lower(pr.repo) = lower($1) and pr.number = $2 and pr.issue_key = $3 and pr.deploy_id = $4 and not `+deployedEventRecorded+`
			`, pr.Repo, pr.Number, pr.IssueKey, deploy).Exec(func(tag pgconn.CommandTag) error {
				marked = tag.RowsAffected()
				return nil
			})
			if err := store.SendBatch(ctx, tx, batch); err != nil {
				return fmt.Errorf("lock and mark the pull request: %w", err)
			}
			if marked == 0 {
				return tx.Rollback(ctx)
			}
			recorded = true
			return nil
		},
	})
	if err != nil || !recorded {
		return false, err
	}
	broker.Publish(event)
	return true, nil
}
