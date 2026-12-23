// The issue.deployed event (LEGION-781): the delivery timeline tells a pull request's issue that
// the pull request reached production, the moment the timeline first knows which run shipped it,
// by intake or by the reconcile. It is published on the issue's subject
// (notifications.dispatch.issue.<KEY>.issue.deployed) as every issue event is; the Legion daemon
// no longer reads it, since nothing but the checking agent's own wake starts a production check's
// look.
package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const DeployedEventType = "issue.deployed"

// DeployedEventActor writes every issue.deployed: a system actor, since no person or session caused
// the deploy the timeline observed. Broker.Notify is false for a system actor, which keeps the event
// out of inboxes and routed delivery only; the outbox publishes it on the issue's subject as it does
// every unpublished event, and the event feed and the event log carry it, whoever the actor is.
var DeployedEventActor = model.Actor{Kind: "system", ID: "delivery-timeline"}

// IssueDeployedEventPayload holds the pull request, the production run that shipped it, and
// the time that run's production job completed in UTC. The Legion daemon decodes this payload.
// packages/contracts/src/dispatch-api-issues.ts defines the TypeScript IssueDeployedEventPayload.
type IssueDeployedEventPayload struct {
	Repo        string    `json:"repo"`
	Number      int       `json:"number"`
	RunID       int64     `json:"run_id"`
	CompletedAt time.Time `json:"completed_at"`
}

type shippedPullRequest struct {
	Repo        string
	Number      int
	IssueKey    string
	RunID       int64
	CompletedAt time.Time
}

// RecordDeployedEvents appends issue.deployed on the issue of every merged pull request of the
// deploy repository that a production run has shipped and that carries no deployed_event_at yet,
// and sets that marker, each in a transaction of its own; it answers how many it wrote. The run is
// that of the deploy attributed to the pull request (pull_request_deploys), the one the timeline's
// waiting line reads, so the event names the run the Delivery page shows. Once per pull request:
// the marker is set in the event's transaction, under the row's lock and only while still null. If
// two passes cross, or the row no longer names the same issue, the pass that cannot set the marker
// rolls back the event it appended. A failed row ends the pass with its error: the rows before it
// stay written, and the rest wait for the next call. The event uses IssueDeployedEventPayload and
// DeployedEventActor. The marker uses the database's now() because readers only check for null.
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

func listUnrecordedShipped(ctx context.Context, pool *store.Pool, deployRepo string) ([]shippedPullRequest, error) {
	rows, err := pool.Query(ctx, `
		select pr.repo, pr.number, pr.issue_key, ship.ship_run, ship.ship_at
		from delivery_pull_requests pr
		`+pullRequestShipJoin("pr")+`
		where pr.repo = $1 and pr.merged_at is not null and pr.issue_key is not null
			and pr.deployed_event_at is null and ship.ship_run is not null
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

func recordDeployedEvent(ctx context.Context, pool *store.Pool, broker *events.Broker, pr shippedPullRequest) (bool, error) {
	return retryClaim(ctx, pool, func() (bool, error) { return recordDeployedEventOnce(ctx, pool, broker, pr) })
}

// recordDeployedEventOnce is one transaction of recordDeployedEvent. It answers *claimBusy, having
// rolled back, where another transaction holds the delivery's claim.
func recordDeployedEventOnce(ctx context.Context, pool *store.Pool, broker *events.Broker, pr shippedPullRequest) (bool, error) {
	// The owner is waited for before BEGIN and a held claim rolls back to be waited for outside, so the write waits inside for neither.
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldOwners(store.IssueOwner(pr.IssueKey)))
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
	event, err := broker.Append(ctx, tx, model.Event{
		IssueKey: &pr.IssueKey,
		Type:     DeployedEventType,
		Actor:    DeployedEventActor,
		Payload: IssueDeployedEventPayload{
			Repo: pr.Repo, Number: pr.Number, RunID: pr.RunID, CompletedAt: pr.CompletedAt.UTC(),
		},
	})
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		update delivery_pull_requests set deployed_event_at = now()
		where repo = $1 and number = $2 and issue_key = $3 and deployed_event_at is null
	`, pr.Repo, pr.Number, pr.IssueKey)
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
