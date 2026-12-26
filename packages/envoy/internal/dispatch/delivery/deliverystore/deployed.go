package deliverystore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var listUnrecordedShipped = store.NewStatement("delivery.listUnrecordedShipped", `
	select pr.repo, pr.number, pr.issue_key, ship.ship_run, ship.ship_at
	from delivery_pull_requests pr
	`+pullRequestShipJoinPR+`
	where lower(pr.repo) = lower($1) and pr.merged_at is not null and pr.issue_key is not null
		and pr.deployed_event_at is null and ship.ship_run is not null
	order by pr.merged_at, (pr.repo || '#' || pr.number) collate "C"`, store.Read)

var markPullRequestDeployedEvent = store.NewStatement("delivery.markPullRequestDeployedEvent", `
	update delivery_pull_requests set deployed_event_at = now()
	where repo = $1 and number = $2 and issue_key = $3 and deployed_event_at is null`, store.Write)

// ListUnrecordedShipped returns merged pull requests shipped by a run without an issue.deployed event.
func ListUnrecordedShipped(ctx context.Context, db *store.Pool, deployRepo string) ([]deliverydata.ShippedPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.ShippedPullRequest, error) {
		rows, err := listUnrecordedShipped.Query(ctx, tx, deployRepo)
		if err != nil {
			return nil, fmt.Errorf("list shipped pull requests without their issue.deployed: %w", err)
		}
		shipped, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.ShippedPullRequest, error) {
			var pr deliverydata.ShippedPullRequest
			err := row.Scan(&pr.Repo, &pr.Number, &pr.IssueKey, &pr.RunID, &pr.CompletedAt)
			return pr, err
		})
		if len(shipped) == 0 {
			return nil, err
		}
		return shipped, err
	})
}

// MarkPullRequestDeployedEvent sets deployed_event_at once for the attributed issue and reports whether the row changed.
func MarkPullRequestDeployedEvent(ctx context.Context, tx pgx.Tx, repo string, number int, issueKey string) (bool, error) {
	tag, err := markPullRequestDeployedEvent.Exec(ctx, tx, repo, number, issueKey)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
