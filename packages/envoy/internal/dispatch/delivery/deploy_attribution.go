package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

type PullRequestDeploy struct {
	DeployID   int64
	RunID      *int64
	DeployedAt time.Time
	LeadTimed  bool
}

const attributionPassPullRequests = 200

const attributionPassCalls = 100

const attributionTurnCalls = 10

const mergeOfPullRequest = `(
				select nullif(merged.merge_commit_sha, '') from delivery_pull_requests merged
				where lower(merged.repo) = lower(pr.repo) and merged.number = pr.number and merged.merged_at is not null
				order by merged.merged_at desc, nullif(merged.merge_commit_sha, '') is null, merged.repo collate "C"
				limit 1
			)`

const unattributedPullRequestsQuery = `
	select repo, number, merge_commit_sha, merged_at
	from (
		select pr.repo, pr.number, pr.merge_commit_sha, pr.merged_at, pr.attribution_tried_at,
			row_number() over (
				partition by lower(pr.repo) order by pr.attribution_tried_at nulls first, pr.merged_at, pr.number
			) as turn
		from delivery_pull_requests pr
		where pr.merged_at is not null and pr.deploy_id is null
			and not exists (
				select 1 from delivery_pull_requests other
				where lower(other.repo) = lower(pr.repo) and other.number = pr.number and other.deploy_id is not null
			)
			and pr.merge_commit_sha = ` + mergeOfPullRequest + `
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
	limit $1`

const deployCandidatesQuery = `
	select d.id, d.commit_sha, h.holds
	from deploys d
	left join commit_holds h on h.repo = lower(d.repo) and h.commit_sha = d.commit_sha and h.merge_sha = $3
	where lower(d.repo) = lower($1) and d.recorded_at >= $2 and d.deployed_at >= $2
	order by d.deployed_at, d.id`

const deployOfOtherRow = `lower(other.repo) = lower(pr.repo) and other.number = pr.number and other.deploy_id is not null
		and pr.deploy_id is null and pr.merged_at is not null
		and coalesce(other.deploy_merge_sha, '') in ('', ` + mergeOfPullRequest + `)`

const pullRequestsWithDeploysOfOtherRowsQuery = `
	select distinct lower(pr.repo) as repo, pr.number
	from delivery_pull_requests pr
	join delivery_pull_requests other on ` + deployOfOtherRow + `
	order by repo, number`

const deployOfOtherRowQuery = `
	update delivery_pull_requests pr
	set deploy_id = other.deploy_id, deploy_merge_sha = other.deploy_merge_sha, deploy_attributed_at = other.deploy_attributed_at
	from delivery_pull_requests other
	where lower(pr.repo) = lower($1) and pr.number = $2 and ` + deployOfOtherRow + `
	returning pr.repo, pr.number, pr.merged_at`

const foundDeployQuery = `
	update delivery_pull_requests pr
	set deploy_id = $4, deploy_merge_sha = $3, deploy_attributed_at = now()
	where lower(pr.repo) = lower($1) and pr.number = $2 and pr.deploy_id is null
		and not exists (
			select 1 from delivery_pull_requests attributed
			where lower(attributed.repo) = lower($1) and attributed.number = $2 and attributed.deploy_id is not null
		)
		and $3 = ` + mergeOfPullRequest + `
	returning pr.repo, pr.number, pr.merged_at`

const deployOfAnotherMergeQuery = `
	update delivery_pull_requests pr
	set deploy_id = null, deploy_merge_sha = null, deploy_attributed_at = null, deployed_event_at = null
	where lower(pr.repo) = lower($1) and pr.number = $2 and pr.deploy_merge_sha <> ''
		and pr.deploy_merge_sha <> ` + mergeOfPullRequest + `
	returning pr.repo, pr.number, pr.merged_at`

type unattributedPullRequest struct {
	repo     string
	number   int
	merge    string
	mergedAt time.Time
}

type deployCandidate struct {
	id     int64
	commit string
	stored *bool
}

func (r *Reconcile) reconcileDeployAttribution(ctx context.Context) error {
	if err := takeDeploysOfOtherRows(ctx, r.pool); err != nil {
		return fmt.Errorf("give merged pull requests the deploys that their other rows have: %w", err)
	}
	pending, err := listUnattributedPullRequests(ctx, r.pool, attributionPassPullRequests)
	if err != nil {
		return fmt.Errorf("list the pull requests no deploy is attributed: %w", err)
	}
	budget := newCallBudget(attributionPassCalls)
	attributed := 0
	defer func() {
		if len(pending) > 0 {
			slog.Info("dispatch delivery: attributed pull requests to deploys", "listed", len(pending), "pull_requests", attributed, "calls", budget.spent)
		}
	}()
	unanswered := map[string]bool{}
	reads := map[deployCommit]deployCommitAnswer{}
	for _, pr := range pending {
		repo := strings.ToLower(pr.repo)
		if unanswered[repo] {
			continue
		}
		holder, ended, err := r.firstHoldingDeploy(ctx, pr, budget, reads)
		if err != nil {
			return err
		}
		switch ended {
		case passAttributed:
			stored, err := attributePullRequest(ctx, r.pool, pr, holder)
			if err != nil {
				return fmt.Errorf("attribute %s#%d to deploy %d: %w", pr.repo, pr.number, holder, err)
			}
			if stored {
				attributed++
			}
		case passTried:
			if err := markAttributionTried(ctx, r.pool, pr); err != nil {
				return fmt.Errorf("record that the turn of %s#%d ended with no holder: %w", pr.repo, pr.number, err)
			}
		case passUnanswered:
			unanswered[repo] = true
		case passSpent:
			return nil
		}
	}
	return nil
}

type passAnswer int

const (
	passAttributed passAnswer = iota
	passTried
	passUnanswered
	passSpent
)

type deployCommit struct {
	repo, commit string
}

type deployCommitAnswer int

const (
	deployCommitAbsent deployCommitAnswer = iota
	deployCommitHeld
	deployCommitUnread
)

func (r *Reconcile) firstHoldingDeploy(
	ctx context.Context, pr unattributedPullRequest, budget *callBudget, reads map[deployCommit]deployCommitAnswer,
) (holder int64, ended passAnswer, err error) {
	candidates, err := listDeployCandidates(ctx, r.pool, pr)
	if err != nil {
		return 0, passSpent, fmt.Errorf("read the deploys that can hold %s#%d: %w", pr.repo, pr.number, err)
	}
	calls := 0
	mayCall := func() (passAnswer, bool) {
		if calls == attributionTurnCalls {
			return passTried, false
		}
		if !budget.reserve(1) {
			return passSpent, false
		}
		calls++
		return 0, true
	}
	asked := map[string]HoldAnswer{}
	for _, candidate := range candidates {
		answer, known := asked[candidate.commit]
		var failure error
		switch {
		case known:
		case candidate.stored != nil:
			answer = holdAnswerOf(*candidate.stored)
		default:
			if end, ok := mayCall(); !ok {
				return 0, end, nil
			}
			answer, failure = r.branches.CommitHolds(ctx, r.pool, r.github, pr.repo, candidate.commit, pr.merge, time.Now(), false)
			budget.settle(1, 1)
		}
		if answer == HoldUnknown {
			if !pairFailure(failure) {
				return 0, passUnanswered, nil
			}
			key := deployCommit{repo: strings.ToLower(pr.repo), commit: candidate.commit}
			read, cached := reads[key]
			if !cached {
				if end, ok := mayCall(); !ok {
					return 0, end, nil
				}
				read = r.readDeployCommit(ctx, pr.repo, candidate.commit)
				budget.settle(1, 1)
				reads[key] = read
			}
			switch read {
			case deployCommitHeld:
				return 0, passTried, nil
			case deployCommitUnread:
				return 0, passUnanswered, nil
			}
			storeCommitHolds(ctx, r.pool, pr.repo, candidate.commit, pr.merge, false, time.Now())
			answer = DoesNotHold
		}
		asked[candidate.commit] = answer
		if answer == Holds {
			return candidate.id, passAttributed, nil
		}
	}
	return 0, passTried, nil
}

func (r *Reconcile) readDeployCommit(ctx context.Context, repoFull, commit string) deployCommitAnswer {
	held, err := RepositoryHoldsCommit(ctx, r.github, repoFull, commit)
	switch {
	case err != nil:
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: ask whether a repository holds a deploy's commit", "repo", repoFull, "commit", commit, "error", err)
		}
		return deployCommitUnread
	case held:
		return deployCommitHeld
	default:
		return deployCommitAbsent
	}
}

func markAttributionTried(ctx context.Context, pool *store.Pool, pr unattributedPullRequest) error {
	_, err := pool.Exec(ctx, `update delivery_pull_requests set attribution_tried_at = now() where repo = $1 and number = $2`, pr.repo, pr.number)
	return err
}

func listUnattributedPullRequests(ctx context.Context, pool *store.Pool, limit int) ([]unattributedPullRequest, error) {
	rows, err := pool.Query(ctx, unattributedPullRequestsQuery, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (unattributedPullRequest, error) {
		var pr unattributedPullRequest
		err := row.Scan(&pr.repo, &pr.number, &pr.merge, &pr.mergedAt)
		return pr, err
	})
}

func listDeployCandidates(ctx context.Context, pool *store.Pool, pr unattributedPullRequest) ([]deployCandidate, error) {
	rows, err := pool.Query(ctx, deployCandidatesQuery, pr.repo, pr.mergedAt, pr.merge)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deployCandidate, error) {
		var candidate deployCandidate
		err := row.Scan(&candidate.id, &candidate.commit, &candidate.stored)
		return candidate, err
	})
}

func takeDeploysOfOtherRows(ctx context.Context, pool *store.Pool) error {
	rows, err := pool.Query(ctx, pullRequestsWithDeploysOfOtherRowsQuery)
	if err != nil {
		return err
	}
	type pullRequest struct {
		Repo   string
		Number int
	}
	listed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pullRequest])
	if err != nil {
		return err
	}
	for _, pr := range listed {
		if err := duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if err := lockPullRequestRows(ctx, tx, pr.Repo, pr.Number); err != nil {
				return err
			}
			_, err := writeAttributions(ctx, tx, deployOfOtherRowQuery, pr.Repo, pr.Number)
			return err
		}); err != nil {
			return fmt.Errorf("%s#%d: %w", pr.Repo, pr.Number, err)
		}
	}
	return nil
}

func attributePullRequest(ctx context.Context, pool *store.Pool, pr unattributedPullRequest, deploy int64) (stored bool, err error) {
	err = duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockPullRequestRows(ctx, tx, pr.repo, pr.number); err != nil {
			return err
		}
		written, err := writeAttributions(ctx, tx, foundDeployQuery, pr.repo, pr.number, pr.merge, deploy)
		stored = written > 0
		return err
	})
	return stored, err
}

func lockPullRequestRows(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	_, err := tx.Exec(ctx, `select from delivery_pull_requests where lower(repo) = lower($1) and number = $2
		order by repo collate "C" for no key update`, repo, number)
	return err
}

func writeAttributions(ctx context.Context, tx pgx.Tx, update string, args ...any) (written int, err error) {
	type attributedRow struct {
		repo     string
		number   int
		mergedAt *time.Time
	}
	rows, err := tx.Query(ctx, update, args...)
	if err != nil {
		return 0, err
	}
	attributed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (attributedRow, error) {
		var pr attributedRow
		err := row.Scan(&pr.repo, &pr.number, &pr.mergedAt)
		return pr, err
	})
	if err != nil {
		return 0, err
	}
	logChange := "select " + advisorystore.DeliveryChangeLogCall(`'pull_request'`, "null::text", "$1::text", "$2::integer::text", "$3::timestamptz", "$3::timestamptz")
	for _, pr := range attributed {
		if _, err := tx.Exec(ctx, logChange, pr.repo, pr.number, pr.mergedAt); err != nil {
			return 0, err
		}
	}
	return len(attributed), nil
}

func pullRequestShipJoin(alias string) string {
	return `left join lateral (
			select d.id as ship_deploy, d.run_id as ship_run, d.deployed_at as ship_at
			from deploys d
			where d.id = ` + alias + `.deploy_id
		) ship on true`
}

const pullRequestShipColumns = `ship.ship_deploy, ship.ship_run, ship.ship_at,
	merged_at >= (
		select min(earliest.deployed_at) from deploys earliest
		where lower(earliest.repo) = (select lower(shipping.repo) from deploys shipping where shipping.id = ship.ship_deploy)
	) as ship_lead_timed`

func scanShippedPullRequest(row pgx.Row) (DeliveryPullRequest, error) {
	var deployID *int64
	var deploy PullRequestDeploy
	var deployedAt *time.Time
	var leadTimed *bool
	pr, err := scanPullRequest(row, &deployID, &deploy.RunID, &deployedAt, &leadTimed)
	if err != nil {
		return DeliveryPullRequest{}, err
	}
	if deployID != nil && deployedAt != nil {
		deploy.DeployID, deploy.DeployedAt = *deployID, deployedAt.UTC()
		deploy.LeadTimed = leadTimed != nil && *leadTimed
		pr.Deploy = &deploy
	}
	return pr, nil
}

func ReadDeployedRepositories(ctx context.Context, q store.Queryer) (map[string]bool, error) {
	rows, err := q.Query(ctx, `select distinct repo from deploys`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	repos := map[string]bool{}
	for rows.Next() {
		var repo string
		if err := rows.Scan(&repo); err != nil {
			return nil, err
		}
		repos[strings.ToLower(repo)] = true
	}
	return repos, rows.Err()
}
