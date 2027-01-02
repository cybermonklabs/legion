package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const earlierDeployPullRequestsQuery = `
	select repo, number, merge_commit_sha, merged_at, deploy_id
	from (
		select pr.repo, pr.number, pr.merge_commit_sha, pr.merged_at, pr.attribution_tried_at, a.deploy_id,
			row_number() over (
				partition by lower(pr.repo) order by pr.attribution_tried_at nulls first, pr.merged_at, pr.number
			) as turn
		from delivery_pull_requests pr
		join pull_request_deploys a on a.repo = lower(pr.repo) and a.number = pr.number
		join deploys named on named.id = a.deploy_id
		where pr.merged_at is not null and pr.merge_commit_sha is not null and pr.merge_commit_sha <> ''
			and exists (
				select 1 from deploys d
				where lower(d.repo) = lower(pr.repo) and d.recorded_at >= pr.merged_at and d.deployed_at >= pr.merged_at
					and d.deployed_at <= named.deployed_at and (d.deployed_at, d.id) < (named.deployed_at, named.id)
					and not exists (
						select 1 from commit_holds h
						where h.repo = lower(d.repo) and h.commit_sha = d.commit_sha and h.merge_sha = pr.merge_commit_sha and not h.holds
					)
			)
	) listed
	order by turn, attribution_tried_at nulls first, merged_at, repo, number
	limit $1`

type attributedPullRequest struct {
	unattributedPullRequest
	deploy int64
}

func (r *Reconcile) reconcileDeployAttributionRepair(ctx context.Context) error {
	pending, err := listPullRequestsWithAnEarlierDeploy(ctx, r.pool, attributionPassPullRequests)
	if err != nil {
		return fmt.Errorf("list the attributed pull requests an earlier deploy may hold: %w", err)
	}
	budget := newCallBudget(attributionPassCalls)
	moved := 0
	defer func() {
		if len(pending) > 0 {
			slog.Info("dispatch delivery: moved attributions to earlier deploys", "listed", len(pending), "pull_requests", moved, "calls", budget.spent)
		}
	}()
	unanswered := map[string]bool{}
	reads := map[deployCommit]deployCommitAnswer{}
	for _, pr := range pending {
		repo := strings.ToLower(pr.repo)
		if unanswered[repo] {
			continue
		}
		holder, ended, err := r.firstHoldingDeploy(ctx, pr.unattributedPullRequest, budget, reads)
		if err != nil {
			return err
		}
		switch ended {
		case passAttributed:
			done, err := moveAttribution(ctx, r.pool, pr, holder)
			if err != nil {
				return fmt.Errorf("move the attribution of %s#%d from deploy %d to deploy %d: %w", pr.repo, pr.number, pr.deploy, holder, err)
			}
			if done {
				moved++
				continue
			}
			if err := markAttributionTried(ctx, r.pool, pr.unattributedPullRequest); err != nil {
				return fmt.Errorf("record that the turn of %s#%d found no earlier holder: %w", pr.repo, pr.number, err)
			}
		case passTried:
			if err := markAttributionTried(ctx, r.pool, pr.unattributedPullRequest); err != nil {
				return fmt.Errorf("record that the turn of %s#%d ended with no earlier holder: %w", pr.repo, pr.number, err)
			}
		case passUnanswered:
			unanswered[repo] = true
		case passSpent:
			return nil
		}
	}
	return nil
}

func listPullRequestsWithAnEarlierDeploy(ctx context.Context, pool *store.Pool, limit int) ([]attributedPullRequest, error) {
	rows, err := pool.Query(ctx, earlierDeployPullRequestsQuery, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (attributedPullRequest, error) {
		var pr attributedPullRequest
		err := row.Scan(&pr.repo, &pr.number, &pr.merge, &pr.mergedAt, &pr.deploy)
		return pr, err
	})
}

func moveAttribution(ctx context.Context, pool *store.Pool, pr attributedPullRequest, deploy int64) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `update pull_request_deploys a set deploy_id = earlier.id, merge_sha = $3, attributed_at = now()
		from deploys earlier, deploys named
		where a.repo = lower($1) and a.number = $2 and a.deploy_id = $4 and named.id = a.deploy_id and earlier.id = $5
			and (earlier.deployed_at, earlier.id) < (named.deployed_at, named.id)`,
		pr.repo, pr.number, pr.merge, pr.deploy, deploy)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, "select "+advisorystore.DeliveryChangeLogCall(`'pull_request'`, "null::text", "$1::text", "$2::integer::text", "$3::timestamptz", "$3::timestamptz"),
		pr.repo, pr.number, pr.mergedAt); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
