package deliverystore

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const pullRequestShipJoin = `left join lateral (
		select d.id as ship_deploy, d.run_id as ship_run, d.deployed_at as ship_at
		from pull_request_deploys a join deploys d on d.id = a.deploy_id
		where a.repo = lower(delivery_pull_requests.repo) and a.number = delivery_pull_requests.number
	) ship on true`

const pullRequestShipJoinPR = `left join lateral (
		select d.id as ship_deploy, d.run_id as ship_run, d.deployed_at as ship_at
		from pull_request_deploys a join deploys d on d.id = a.deploy_id
		where a.repo = lower(pr.repo) and a.number = pr.number
	) ship on true`

const pullRequestShipColumns = `ship.ship_deploy, ship.ship_run, ship.ship_at,
	merged_at >= (
		select min(earliest.deployed_at) from deploys earliest
		where lower(earliest.repo) = (select lower(shipping.repo) from deploys shipping where shipping.id = ship.ship_deploy)
	) as ship_lead_timed`

var unattributedPullRequests = store.NewStatement("delivery.unattributedPullRequests", `
	select repo, number, merge_commit_sha, merged_at
	from (
		select pr.repo, pr.number, pr.merge_commit_sha, pr.merged_at, pr.attribution_tried_at,
			row_number() over (
				partition by lower(pr.repo) order by pr.attribution_tried_at nulls first, pr.merged_at, pr.number
			) as turn
		from delivery_pull_requests pr
		where pr.merged_at is not null and pr.merge_commit_sha is not null and pr.merge_commit_sha <> ''
			and not exists (select 1 from pull_request_deploys a where a.repo = lower(pr.repo) and a.number = pr.number)
			and exists (
				select 1 from deploys d
				where lower(d.repo) = lower(pr.repo) and d.recorded_at >= pr.merged_at and d.deployed_at >= pr.merged_at
					and not exists (
						select 1 from commit_holds h
						where h.repo = lower(d.repo) and h.commit_sha = d.commit_sha and h.merge_sha = pr.merge_commit_sha and not h.holds
					)
			)
	) listed
	order by turn, attribution_tried_at nulls first, merged_at, repo, number
	limit $1`, store.Read)

var deployCandidates = store.NewStatement("delivery.deployCandidates", `
	select d.id, d.commit_sha, h.holds
	from deploys d
	left join commit_holds h on h.repo = lower(d.repo) and h.commit_sha = d.commit_sha and h.merge_sha = $3
	where lower(d.repo) = lower($1) and d.recorded_at >= $2 and d.deployed_at >= $2
	order by d.deployed_at, d.id`, store.Read)

var markAttributionTried = store.NewStatement("delivery.markAttributionTried", `update delivery_pull_requests set attribution_tried_at = now() where repo = $1 and number = $2`, store.Write)

var insertPullRequestDeploy = store.NewStatement("delivery.insertPullRequestDeploy", `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
	values (lower($1), $2, $3, $4) on conflict (repo, number) do nothing`, store.Write)

var logPullRequestDeployChange = store.NewStatement("delivery.logPullRequestDeployChange", `select delivery_change_log('pull_request', null::text, $1::text, $2::integer::text, $3::timestamptz, $3::timestamptz)`, store.Write)

var deployedRepositories = store.NewStatement("delivery.deployedRepositories", `select distinct repo from deploys`, store.Read)

func scanShippedPullRequest(row pgx.Row, extra ...any) (deliverydata.DeliveryPullRequest, error) {
	var deployID *int64
	var deploy deliverydata.PullRequestDeploy
	var deployedAt *time.Time
	var leadTimed *bool
	pr, err := scanPullRequest(row, append([]any{&deployID, &deploy.RunID, &deployedAt, &leadTimed}, extra...)...)
	if err != nil {
		return deliverydata.DeliveryPullRequest{}, err
	}
	if deployID != nil && deployedAt != nil {
		deploy.DeployID, deploy.DeployedAt = *deployID, deployedAt.UTC()
		deploy.LeadTimed = leadTimed != nil && *leadTimed
		pr.Deploy = &deploy
	}
	return pr, nil
}

// MarkAttributionTried records that an attribution turn ended without finding a containing deploy.
func MarkAttributionTried(ctx context.Context, db *store.Pool, pr deliverydata.UnattributedPullRequest) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := markAttributionTried.Exec(ctx, tx, pr.Repo, pr.Number)
		return err
	})
}

// ListUnattributedPullRequests returns merged pull requests queued for deploy attribution in turn order.
func ListUnattributedPullRequests(ctx context.Context, db *store.Pool, limit int) ([]deliverydata.UnattributedPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.UnattributedPullRequest, error) {
		rows, err := unattributedPullRequests.Query(ctx, tx, limit)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.UnattributedPullRequest, error) {
			var pr deliverydata.UnattributedPullRequest
			err := row.Scan(&pr.Repo, &pr.Number, &pr.Merge, &pr.MergedAt)
			return pr, err
		})
	})
}

// ListDeployCandidates returns deploys eligible to hold a pull request's merge commit in deploy order.
func ListDeployCandidates(ctx context.Context, db *store.Pool, pr deliverydata.UnattributedPullRequest) ([]deliverydata.DeployCandidate, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeployCandidate, error) {
		rows, err := deployCandidates.Query(ctx, tx, pr.Repo, pr.MergedAt, pr.Merge)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.DeployCandidate, error) {
			var candidate deliverydata.DeployCandidate
			err := row.Scan(&candidate.ID, &candidate.Commit, &candidate.Stored)
			return candidate, err
		})
	})
}

// AttributePullRequest records a pull request's first holding deploy and logs the delivery change once.
func AttributePullRequest(ctx context.Context, db *store.Pool, pr deliverydata.UnattributedPullRequest, deploy int64) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		tag, err := insertPullRequestDeploy.Exec(ctx, tx, pr.Repo, pr.Number, pr.Merge, deploy)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			if _, err := logPullRequestDeployChange.Exec(ctx, tx, pr.Repo, pr.Number, pr.MergedAt); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReadDeployedRepositories returns the set of lowercased repository names that have at least one deploy.
func ReadDeployedRepositories(ctx context.Context, db store.Queryer) (map[string]bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (map[string]bool, error) {
		rows, err := deployedRepositories.Query(ctx, tx)
		if err != nil {
			return nil, err
		}
		listed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		repos := make(map[string]bool, len(listed))
		for _, repo := range listed {
			repos[strings.ToLower(repo)] = true
		}
		return repos, nil
	})
}
