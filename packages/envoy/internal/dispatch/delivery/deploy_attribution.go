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

// The attribution of a merged pull request to the deploy that shipped it: the first deploy of the
// pull request's repository, in order of deployed_at then id, whose commit holds the pull
// request's merge commit. A deploy of a repository is a row of deploys under its name in lower
// case, a route's or a delivery run's. The answer is stored once in pull_request_deploys and never
// changed, so a rollback, whose commit no longer holds a merge an earlier deploy held, ships
// nothing again; and it holds for a pull request of any repository that has deploys. The
// candidates are the deploys recorded and deployed at or after the merge: an earlier deploy cannot
// hold the merge commit, so that bound changes no attribution. Every reader of a pull request's
// deploy reads the stored row (pullRequestShipJoin), and none decides by time.

// PullRequestDeploy is the deploy that shipped a merged pull request, as pull_request_deploys
// attributes it.
type PullRequestDeploy struct {
	DeployID int64
	// RunID is the production run of a deploy the delivery timeline recorded, nil for a deploy a
	// route recorded.
	RunID      *int64
	DeployedAt time.Time
	// LeadTimed is whether the pull request merged at or after the deployed_at of its repository's
	// first deploy (any source). One merged before it is attributed to the first deploy whose
	// commit holds its merge and reads deployed all the same, but Dispatch has no record of the
	// deploy that shipped it first, so the measures count no lead time to production for it
	// (measures.PR.LeadTimed).
	LeadTimed bool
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
// attribute: those with a merge commit and no row of pull_request_deploys, for which some
// candidate deploy of their repository has no stored answer, or a stored yes the step did not
// store a row for. A pull request every candidate is known not to hold waits, unlisted, for the
// next deploy, so a pull request no deploy ships never holds a place another needs. commit_holds
// keys one answer by (repo, commit_sha, merge_sha) and holds is never null, so "no answer or a
// yes" is "no stored no". A new row of pull_request_deploys ends a pull request's listing.
//
// The listing ranks those pull requests within each repository, in lower case: first the ones
// whose turn never ended at a pair GitHub could not answer (attribution_unknown_at null), then the
// others by the time their last such turn ended, oldest first, and within each, oldest merge
// first, then by number. It answers the limit of lowest rank, ordered by rank, then
// attribution_unknown_at (nulls first), then oldest merge first. So a pass lists the first pull
// requests of every repository before the second of any, and no repository fills the listing; a
// pull request whose pair failed goes behind every pull request of its repository not tried
// since, and the pull requests whose pairs fail take turns. No other read takes
// attribution_unknown_at.
const unattributedPullRequestsQuery = `
	select repo, number, merge_commit_sha, merged_at
	from (
		select pr.repo, pr.number, pr.merge_commit_sha, pr.merged_at, pr.attribution_unknown_at,
			row_number() over (
				partition by lower(pr.repo) order by pr.attribution_unknown_at nulls first, pr.merged_at, pr.number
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
	order by turn, attribution_unknown_at nulls first, merged_at, repo, number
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
// in the listing's order (unattributedPullRequestsQuery), it reads the deploys that can hold its
// merge and their stored answers, and asks GitHub (Branches.CommitHolds) for each pair the store
// lacks, oldest deploy first, until one deploy holds the merge, which it stores as the pull
// request's deploy. Each ask takes one call of the pass's allowance (attributionPassCalls), and the
// pass ends when the allowance is spent: the pairs it did not reach wait for the next pass.
//
// Where the compare cannot answer for a pair (HoldUnknown), the step asks whether the repository
// holds the deploy's commit (RepositoryHoldsCommit), with one more call, once a pass for each
// commit of a repository (firstHoldingDeploy), and that read's answer decides:
//
//   - GitHub's proof that the repository does not hold the commit is that pair's DoesNotHold,
//     stored in commit_holds so no later pass asks about the pair again, and the turn goes on to
//     the next deploy.
//   - Where the read finds the commit, the repository is readable, so the failure is the pair's:
//     the step stores nothing for the pair, sets the pull request's attribution_unknown_at to the
//     time its turn ended (markAttributionUnknown), and goes on to the next pull request, of the
//     same repository too.
//   - Where the read fails too (a repository the App cannot read, a rate limit, a 5xx, a
//     transport failure), the failure is the repository's: the repository is unanswered for the
//     rest of the pass, and the step asks nothing more about its pull requests, which stay listed,
//     and goes on with the other repositories.
//
// Either way an unknown pair ends the pull request's turn, so a later deploy is never taken for an
// earlier one that was not read. A repository GitHub cannot read therefore costs at most two calls
// a pass and holds back no pull request of another repository, and a pair that fails in a readable
// repository holds back no other pull request.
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
		case passPairUnknown:
			if err := markAttributionUnknown(ctx, r.pool, pr); err != nil {
				return fmt.Errorf("record that the turn of %s#%d ended at a pair GitHub could not answer: %w", pr.repo, pr.number, err)
			}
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
	// passUnanswered is a turn that ended at a candidate GitHub could not answer for the
	// repository: the compare answered HoldUnknown and the read of the candidate's commit failed
	// (deployCommitUnread). It ends the pass's work on the repository.
	passUnanswered
	// passPairUnknown is a turn that ended at a candidate whose compare answered HoldUnknown in a
	// repository that holds the candidate's commit (deployCommitHeld): the failure is the pair's,
	// and the pass goes on with the next pull request, of the same repository too.
	passPairUnknown
)

// deployCommit names a deploy's commit in a repository, in lower case: the key of a read of the
// commit within a pass.
type deployCommit struct {
	repo, commit string
}

// deployCommitAnswer is what the read of a deploy's commit (readDeployCommit) answers for a pair
// the compare could not answer: three outcomes, each of which ends the candidate its own way
// (firstHoldingDeploy).
type deployCommitAnswer int

const (
	// deployCommitAbsent is GitHub's proof that the repository does not hold the commit.
	deployCommitAbsent deployCommitAnswer = iota
	// deployCommitHeld is a repository that holds the commit: it is readable, so the compare's
	// failure is the pair's.
	deployCommitHeld
	// deployCommitUnread is a read that failed: the repository could not be answered for.
	deployCommitUnread
)

// firstHoldingDeploy is the first deploy of pr's candidates whose commit holds its merge, 0 where
// none does yet or the pass cannot tell, and how the turn ended. Two candidates of one commit (a
// config-only roll, two programs of one build) are asked about once: the second takes the first's
// answer and no call of the allowance.
//
// Where GitHub's compare cannot answer for a candidate (HoldUnknown), the turn reads whether the
// repository holds the candidate's commit (readDeployCommit), with one more call of the allowance,
// unless reads holds the answer of an earlier read of that commit in that repository in the same
// pass: the answer is the commit's whatever the merge, so a pass reads it once and stores it in
// reads. A route can record a deploy at a commit the repository does not hold, since it refuses
// only a proof of absence (api's recordDeploy), and the compare of such a commit answers 404 on
// every pass. The read's answer ends the candidate one of three ways:
//
//   - deployCommitAbsent, GitHub's 422 No commit found for SHA, is the candidate's DoesNotHold: it
//     is stored in commit_holds as the compare's answer would be (storeCommitHolds), so no later
//     pass asks about the pair again, and the turn goes on to the next candidate.
//   - deployCommitHeld stores nothing for the pair, which stays unknown: the turn ends
//     passPairUnknown, and the pass goes on with the next pull request, of pr's repository too.
//   - deployCommitUnread leaves the pair unknown: the turn ends passUnanswered, which ends the
//     pass's work on pr's repository.
func (r *Reconcile) firstHoldingDeploy(
	ctx context.Context, pr unattributedPullRequest, budget *callBudget, reads map[deployCommit]deployCommitAnswer,
) (holder int64, ended passAnswer, err error) {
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
		}
		if answer == HoldUnknown {
			key := deployCommit{repo: strings.ToLower(pr.repo), commit: candidate.commit}
			read, cached := reads[key]
			if !cached {
				if !budget.reserve(1) {
					return 0, passSpent, nil
				}
				read = r.readDeployCommit(ctx, pr.repo, candidate.commit)
				budget.settle(1, 1)
				reads[key] = read
			}
			switch read {
			case deployCommitHeld:
				return 0, passPairUnknown, nil
			case deployCommitUnread:
				return 0, passUnanswered, nil
			}
			storeCommitHolds(ctx, r.pool, pr.repo, candidate.commit, pr.merge, false, time.Now())
			answer = DoesNotHold
		}
		asked[candidate.commit] = answer
		if answer == Holds {
			return candidate.id, passRead, nil
		}
	}
	return 0, passRead, nil
}

// readDeployCommit is the second call of a pair the compare could not answer: whether repoFull
// holds commit (RepositoryHoldsCommit), as one of three answers. RepositoryHoldsCommit's false
// with no error, GitHub's proof of absence, is deployCommitAbsent; its true with no error is
// deployCommitHeld; and its error is deployCommitUnread, whether the App cannot read the
// repository, GitHub limits the rate, answers a 5xx or cannot be reached. It stores nothing.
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

// markAttributionUnknown sets pr's attribution_unknown_at to the database's now(), the time its
// turn of the attribution step ended at a pair GitHub could not answer in a repository it could
// read. Only the listing reads the column (unattributedPullRequestsQuery), which puts pr behind
// every pull request of its repository not tried since; the row's change trigger ignores it, so
// the write logs no change of the row for the views (delivery_pull_requests_changed).
func markAttributionUnknown(ctx context.Context, pool *store.Pool, pr unattributedPullRequest) error {
	_, err := pool.Exec(ctx, `update delivery_pull_requests set attribution_unknown_at = now() where repo = $1 and number = $2`, pr.repo, pr.number)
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
// scanShippedPullRequest reads them, then ship_lead_timed, PullRequestDeploy.LeadTimed: whether
// the pull request merged (merged_at, a column of PullRequestColumns) at or after the deployed_at
// of the first deploy of its repository in lower case, null where none is attributed. That
// repository is the attributed deploy's, since the attribution step's candidates are deploys of
// the pull request's repository, so the column reads the pull request through ship.ship_deploy
// alone, and a statement whose ship is a from item of its own (earlierPullRequests) reads it as
// well: one read of deploys by its key and one of deploys_repository_deployed, whose first entry
// for the repository is the minimum. A statement that selects these columns from a subquery
// selects each by the name it ends in here (shipColumnsOf).
const pullRequestShipColumns = `ship.ship_deploy, ship.ship_run, ship.ship_at,
	merged_at >= (
		select min(earliest.deployed_at) from deploys earliest
		where lower(earliest.repo) = (select lower(shipping.repo) from deploys shipping where shipping.id = ship.ship_deploy)
	) as ship_lead_timed`

// scanShippedPullRequest decodes one row of PullRequestColumns, then pullRequestShipColumns, then
// extra, into a DeliveryPullRequest with its Deploy.
func scanShippedPullRequest(row pgx.Row, extra ...any) (DeliveryPullRequest, error) {
	var deployID *int64
	var deploy PullRequestDeploy
	var deployedAt *time.Time
	var leadTimed *bool
	pr, err := scanPullRequest(row, append([]any{&deployID, &deploy.RunID, &deployedAt, &leadTimed}, extra...)...)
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
