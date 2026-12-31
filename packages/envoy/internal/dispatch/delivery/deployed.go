package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
	DeployID    int64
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
		select pr.repo, pr.number, pr.issue_key, ship.ship_deploy, ship.ship_run, ship.ship_at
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
		if err := rows.Scan(&pr.Repo, &pr.Number, &pr.IssueKey, &pr.DeployID, &pr.RunID, &pr.CompletedAt); err != nil {
			return nil, err
		}
		shipped = append(shipped, pr)
	}
	return shipped, rows.Err()
}

func recordDeployedEvent(ctx context.Context, pool *store.Pool, broker *events.Broker, pr shippedPullRequest) (bool, error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(pr.IssueKey)); err != nil {
		return false, err
	}
	if claimed, err := claimEffect(ctx, tx, fmt.Sprintf("%s %s#%d", effectDeployedEvent, strings.ToLower(pr.Repo), pr.Number)); err != nil || !claimed {
		return false, err
	}
	event, err := broker.Append(ctx, tx, model.IssueDeployed.New(model.Event{IssueKey: &pr.IssueKey}, DeployedEventActor,
		model.IssueDeployedEventPayload{Repo: pr.Repo, Number: pr.Number, RunID: pr.RunID, CompletedAt: pr.CompletedAt.UTC()}))
	if err != nil {
		return false, err
	}
	if err := lockPullRequestRows(ctx, tx, pr.Repo, pr.Number); err != nil {
		return false, fmt.Errorf("lock the pull request: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		update delivery_pull_requests pr set deployed_event_at = now()
		where lower(pr.repo) = lower($1) and pr.number = $2 and pr.issue_key = $3 and pr.deploy_id = $4 and not `+deployedEventRecorded+`
	`, pr.Repo, pr.Number, pr.IssueKey, pr.DeployID)
	if err != nil {
		return false, fmt.Errorf("mark the pull request: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	broker.Publish(event)
	return true, nil
}
