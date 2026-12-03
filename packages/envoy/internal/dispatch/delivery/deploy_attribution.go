package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The attribution of a merged pull request to the deploy that shipped it (dispatch://INFRA-7389,
// R1 and R2): the first deploy of the pull request's repository, in order of deployed_at then id,
// whose commit holds the pull request's merge commit. A deploy of a repository is a row of deploys
// under its name in lower case, a route's or a delivery run's. The answer is stored once in
// pull_request_deploys and never changed, so a rollback, whose commit no longer holds a merge an
// earlier deploy held, ships nothing again; and it holds for a pull request of any repository that
// has deploys, whatever the times of the merge and the deploys. Every reader of a pull request's
// deploy reads the stored row (pullRequestShipJoin), and none decides by time.

// PullRequestDeploy is the deploy that shipped a merged pull request, as pull_request_deploys
// attributes it.
type PullRequestDeploy struct {
	DeployID int64
	// RunID is the production run of a deploy the delivery timeline recorded, nil for a deploy a
	// route recorded.
	RunID      *int64
	DeployedAt time.Time
}

// attributionPassPullRequests is how many pull requests one pass of the attribution step reads:
// its database work stays short whatever the backlog.
const attributionPassPullRequests = 200

// attributionPassCalls is how many GitHub calls one pass of the attribution step spends: at one pass
// each ReconcileInterval, at most 1,200 an hour, 24% of an installation's 5,000, which leaves the
// rest of the pass, attributionBackfillCalls among it, theirs.
const attributionPassCalls = 100

// A deploy is a candidate for a pull request only where it was recorded and deployed at or after
// the merge. A deploy that happened before the merge cannot hold the merge commit, so the bound
// removes only pairs that answer "does not hold" and changes no attribution. Each bound covers a
// case the other misses: recorded_at a sender's deployed_at later than the truth, and deployed_at
// a row recorded late, such as the first RecordProductionDeploys pass, which records every
// historical deploy at once.

// unattributedPullRequestsQuery lists the merged pull requests the attribution step can still
// attribute, oldest merge first: those with a merge commit and no row of pull_request_deploys, for
// which some candidate deploy of their repository has no stored answer, or a stored yes the step did
// not store a row for. A pull request every candidate is known not to hold waits, unlisted, for the
// next deploy, so a pull request no deploy ships never holds a place another needs. commit_holds
// keys one answer by (repo, commit_sha, merge_sha) and holds is never null, so "no answer or a
// yes" is "no stored no".
const unattributedPullRequestsQuery = `
	select pr.repo, pr.number, pr.merge_commit_sha, pr.merged_at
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
	order by pr.merged_at, pr.repo, pr.number
	limit $1`

// deployCandidatesQuery is, for one pull request, each candidate deploy of its repository, in order
// of deployed_at then id, with the answer commit_holds stores for the pair of the deploy's commit
// and the merge commit, null where none is stored: one statement for every pair of the pull
// request.
const deployCandidatesQuery = `
	select d.id, d.commit_sha, h.holds
	from deploys d
	left join commit_holds h on h.repo = lower(d.repo) and h.commit_sha = d.commit_sha and h.merge_sha = $3
	where lower(d.repo) = lower($1) and d.recorded_at >= $2 and d.deployed_at >= $2
	order by d.deployed_at, d.id`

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

// reconcileDeployAttribution is the reconcile's attribution step: for each listed pull request,
// oldest merge first, it reads the deploys that can hold its merge and their stored answers, and
// asks GitHub (Branches.CommitHolds) for each pair the store lacks, oldest deploy first, until one
// deploy holds the merge, which it stores as the pull request's deploy. Each ask takes one call of
// the pass's allowance (attributionPassCalls), and the pass ends when the allowance is spent: the
// pairs it did not reach wait for the next pass. Where the compare cannot answer for a pair
// (HoldUnknown), the step asks whether the repository holds the deploy's commit, with one more call
// (firstHoldingDeploy): GitHub's proof that it does not is that deploy's DoesNotHold, stored so no
// later pass asks about the pair again, and the step goes on to the next deploy. Where the compare
// or that read fails for the repository (one the App cannot read, a rate limit, a 5xx, a transport
// failure), or the read finds the commit, which leaves the compare's failure unexplained, the pull
// request's turn ends with the pair unknown, so a later deploy is never taken for an earlier one
// that was not read, and the repository is unanswered for the rest of the pass: the step asks
// nothing more about its pull requests, which stay listed, and goes on with the other
// repositories. A repository GitHub cannot read therefore costs at most two calls a pass and holds
// back no pull request of another repository.
func (r *Reconcile) reconcileDeployAttribution(ctx context.Context) error {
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
	for _, pr := range pending {
		repo := strings.ToLower(pr.repo)
		if unanswered[repo] {
			continue
		}
		holder, ended, err := r.firstHoldingDeploy(ctx, pr, budget)
		if err != nil {
			return err
		}
		if holder != 0 {
			if err := attributePullRequest(ctx, r.pool, pr, holder); err != nil {
				return fmt.Errorf("attribute %s#%d to deploy %d: %w", pr.repo, pr.number, holder, err)
			}
			attributed++
		}
		switch ended {
		case passSpent:
			return nil
		case passUnanswered:
			unanswered[repo] = true
		}
	}
	return nil
}

// passAnswer is how a pull request's turn of the attribution step ended.
type passAnswer int

const (
	// passRead is a turn that read every candidate it needed: a holder, or none that holds.
	passRead passAnswer = iota
	// passSpent is a turn the pass's allowance ran out in, before the candidates did.
	passSpent
	// passUnanswered is a turn that ended at a candidate GitHub could not answer for: the compare
	// answered HoldUnknown and the read of the candidate's commit proved no absence.
	passUnanswered
)

// firstHoldingDeploy is the first deploy of pr's candidates whose commit holds its merge, 0 where
// none does yet or the pass cannot tell, and how the turn ended. Two candidates of one commit (a
// config-only roll, two programs of one build) are asked about once: the second takes the first's
// answer and no call of the allowance.
//
// Where GitHub's compare cannot answer for a candidate (HoldUnknown), the turn asks whether the
// repository holds the candidate's commit (absentCommitHolds), with one more call of the
// allowance. A route can record a deploy at a commit the repository does not hold, since it refuses
// only a proof of absence (api's recordDeploy), and the compare of such a commit answers 404 on
// every pass. The read's proof of absence, GitHub's 422 No commit found for SHA, is the candidate's
// DoesNotHold: it is stored in commit_holds as the compare's answer would be, so no later pass asks
// about the pair again, and the turn goes on to the next candidate. Any other answer of that read,
// the commit held or a read that failed, leaves the pair HoldUnknown, and the turn ends
// passUnanswered, which ends the pass's work on pr's repository.
func (r *Reconcile) firstHoldingDeploy(ctx context.Context, pr unattributedPullRequest, budget *callBudget) (holder int64, ended passAnswer, err error) {
	candidates, err := listDeployCandidates(ctx, r.pool, pr)
	if err != nil {
		return 0, passRead, fmt.Errorf("read the deploys that can hold %s#%d: %w", pr.repo, pr.number, err)
	}
	asked := map[string]HoldAnswer{}
	for _, candidate := range candidates {
		answer, known := asked[candidate.commit]
		switch {
		case known:
		case candidate.stored != nil:
			answer = holdAnswerOf(*candidate.stored)
		case !budget.reserve(1):
			return 0, passSpent, nil
		default:
			answer = r.branches.CommitHolds(ctx, r.pool, r.github, pr.repo, candidate.commit, pr.merge, time.Now(), false)
			budget.settle(1, 1)
			if answer == HoldUnknown {
				if !budget.reserve(1) {
					return 0, passSpent, nil
				}
				answer = r.absentCommitHolds(ctx, pr, candidate.commit)
				budget.settle(1, 1)
			}
		}
		asked[candidate.commit] = answer
		switch answer {
		case Holds:
			return candidate.id, passRead, nil
		case HoldUnknown:
			return 0, passUnanswered, nil
		}
	}
	return 0, passRead, nil
}

// absentCommitHolds is the second call of a pair the compare could not answer: DoesNotHold for
// commit and pr's merge where GitHub proves pr's repository does not hold commit
// (RepositoryHoldsCommit's false with no error), stored in commit_holds as Branches.CommitHolds
// stores the compare's answer, so no later pass asks about the pair; else HoldUnknown, where the
// read fails (a repository the App cannot read, a rate limit, a 5xx, a transport failure) or finds
// the commit, which leaves the compare's failure unexplained.
func (r *Reconcile) absentCommitHolds(ctx context.Context, pr unattributedPullRequest, commit string) HoldAnswer {
	held, err := RepositoryHoldsCommit(ctx, r.github, pr.repo, commit)
	if err != nil {
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: ask whether a repository holds a deploy's commit", "repo", pr.repo, "commit", commit, "error", err)
		}
		return HoldUnknown
	}
	if held {
		return HoldUnknown
	}
	if _, err := r.pool.Exec(ctx, `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values (lower($1), $2, $3, false, $4)
		on conflict (repo, commit_sha, merge_sha) do nothing
	`, pr.repo, commit, pr.merge, time.Now()); err != nil {
		slog.Warn("dispatch: record that a repository does not hold a deploy's commit", "repo", pr.repo, "commit", commit, "merge", pr.merge, "error", err)
	}
	return DoesNotHold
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

// attributePullRequest stores deploy as the deploy that shipped pr, once, and logs the change of
// the pull request's delivery row (delivery_change_log), as a write of the row would, so each view
// that reads the pull request's deploy reads it again.
func attributePullRequest(ctx context.Context, pool *store.Pool, pr unattributedPullRequest, deploy int64) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		values (lower($1), $2, $3, $4) on conflict (repo, number) do nothing`, pr.repo, pr.number, pr.merge, deploy)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		if _, err := tx.Exec(ctx, `select delivery_change_log('pull_request', null::text, $1::text, $2::integer::text, $3::timestamptz, $3::timestamptz)`,
			pr.repo, pr.number, pr.mergedAt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// pullRequestShipJoin attaches to the pull request of delivery_pull_requests aliased alias the
// deploy that shipped it, as the columns of pullRequestShipColumns, null where none is attributed.
func pullRequestShipJoin(alias string) string {
	return `left join lateral (
			select d.id as ship_deploy, d.run_id as ship_run, d.deployed_at as ship_at
			from pull_request_deploys a join deploys d on d.id = a.deploy_id
			where a.repo = lower(` + alias + `.repo) and a.number = ` + alias + `.number
		) ship on true`
}

// pullRequestShipColumns are the columns pullRequestShipJoin attaches, in the order
// scanShippedPullRequest reads them.
const pullRequestShipColumns = `ship.ship_deploy, ship.ship_run, ship.ship_at`

// scanShippedPullRequest decodes one row of PullRequestColumns, then pullRequestShipColumns, then
// extra, into a DeliveryPullRequest with its Deploy.
func scanShippedPullRequest(row pgx.Row, extra ...any) (DeliveryPullRequest, error) {
	var deployID *int64
	var deploy PullRequestDeploy
	var deployedAt *time.Time
	pr, err := scanPullRequest(row, append([]any{&deployID, &deploy.RunID, &deployedAt}, extra...)...)
	if err != nil {
		return DeliveryPullRequest{}, err
	}
	if deployID != nil && deployedAt != nil {
		deploy.DeployID, deploy.DeployedAt = *deployID, deployedAt.UTC()
		pr.Deploy = &deploy
	}
	return pr, nil
}

// ReadDeployedRepositories is every repository that has a deploy, in lower case: a pull request of
// one of them is tracked whether or not it is the deploy repository's (ComputeDeployedStatus).
func ReadDeployedRepositories(ctx context.Context, q Querier) (map[string]bool, error) {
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
