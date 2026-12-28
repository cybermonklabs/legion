package delivery

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

const unattributedPullRequestsQuery = `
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
	limit $1`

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
		switch ended {
		case passAttributed:
			if err := attributePullRequest(ctx, r.pool, pr, holder); err != nil {
				return fmt.Errorf("attribute %s#%d to deploy %d: %w", pr.repo, pr.number, holder, err)
			}
			attributed++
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
	// deployCommitRefused is a read of the deploy's commit GitHub refused for the repository: a 403
	// or 404, or no installation (RepositoryUnreadable).
	deployCommitRefused
)

// deployAttributionReader names the deploy attribution in the refusals it stores where its pass
// carries no read id (ReadIDOf).
const deployAttributionReader = "deploy_attribution"

// firstHoldingDeploy is the first of pr's deploy candidates whose commit holds pr's merge. A pair
// commit_holds does not answer is read as a writer's read of it is, with one difference: a pair
// whose refusal commit_holds_unread stores, and that is not stale (StoredHoldsUnread), is not
// asked again. A stored refusal of the repository (or of a branch or pull request) ends the turn
// unanswered with no call, and a stored commit_not_found is settled by the read of the deploy's
// commit, as a compare's 404 is. A compare GitHub answers 404 sends no read of the repository
// (readCommitHolds with confirm false): the read of the deploy's commit (RepositoryHoldsCommit)
// tells the two 404s apart, and each call the turn makes is charged to budget. GitHub's refusal of
// a pair it asked about is stored as FactReads.Resolve stores one (StoreRefusal): a 403 or no
// installation as repository_unreadable; a compare's 404 or 422 "No commit found" as
// commit_not_found where GitHub holds the deploy's commit, and as repository_unreadable where
// GitHub refuses the read of the deploy's commit for the repository. A deploy's commit GitHub does
// not hold stores the pair's no in commit_holds, as before.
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
		fact := MissingFact{Kind: FactHolds, Repo: pr.repo, Commit: candidate.commit, Merge: pr.merge}
		stored := false
		switch {
		case known:
		case candidate.stored != nil:
			answer = holdAnswerOf(*candidate.stored)
		default:
			refused, err := storedPairRefusal(ctx, r.pool, fact)
			if err != nil {
				return 0, passSpent, err
			}
			if refused.Refusal != "" && candidate.commit == "" {
				if refused.Refusal != RefusedCommitNotFound {
					return 0, passUnanswered, nil
				}
				stored = true
				answer, failure = HoldUnknown, fmt.Errorf("%w: GitHub refused the pair before (%s, %s)", githubapp.ErrCompareNotFound, refused.Refusal, refused.Cause)
				break
			}
			if end, ok := mayCall(); !ok {
				return 0, end, nil
			}
			answer, failure = readCommitHolds(ctx, r.pool, r.github, pr.repo, candidate.commit, pr.merge, time.Now(), false)
			switch {
			case answer != HoldUnknown && failure != nil:
				slog.Warn("dispatch: record whether a commit holds a merge", "repo", pr.repo, "commit", candidate.commit, "merge", pr.merge, "error", failure)
			case answer == HoldUnknown && !cannotSeeRepository(failure):
				slog.Warn("dispatch: ask whether a commit holds a merge", "repo", pr.repo, "commit", candidate.commit, "merge", pr.merge, "error", failure)
			}
			budget.settle(1, 1)
		}
		if answer == HoldUnknown {
			if !pairFailure(failure) {
				r.storePairRefusal(ctx, fact, failure)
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
				if !stored {
					r.storePairRefusal(ctx, fact, fmt.Errorf("%w: %s holds the deploy's commit %s, so GitHub does not have the merge %s there: %s",
						githubapp.ErrCompareNotFound, pr.repo, candidate.commit, pr.merge, causeText(failure)))
				}
				return 0, passTried, nil
			case deployCommitRefused:
				r.storePairRefusal(ctx, fact, fmt.Errorf("%w: %s refused the read of the deploy's commit %s", githubapp.ErrRepositoryUnreadable, pr.repo, candidate.commit))
				return 0, passUnanswered, nil
			case deployCommitUnread:
				return 0, passUnanswered, nil
			}
			if err := storeCommitHolds(ctx, r.pool, pr.repo, candidate.commit, pr.merge, false, time.Now()); err != nil {
				slog.Warn("dispatch: record whether a commit holds a merge", "repo", pr.repo, "commit", candidate.commit, "merge", pr.merge, "holds", false, "error", err)
			}
			answer = DoesNotHold
		}
		asked[candidate.commit] = answer
		if answer == Holds {
			return candidate.id, passAttributed, nil
		}
	}
	return 0, passTried, nil
}

// storedPairRefusal is the refusal commit_holds_unread stores of fact's pair, where it stores one
// that is not stale (StoredHoldsUnread), and else the zero EarlierRead.
func storedPairRefusal(ctx context.Context, pool *store.Pool, fact MissingFact) (EarlierRead, error) {
	unread, stale, held, err := StoredHoldsUnread(ctx, pool, fact.Repo, fact.Commit, fact.Merge)
	if err != nil {
		return EarlierRead{}, fmt.Errorf("read the stored refusal of %s: %w", fact, err)
	}
	if !held || stale || unread.Reason != ReadRefused {
		return EarlierRead{}, nil
	}
	return unread, nil
}

// storePairRefusal stores err, a failure of the read of fact's pair, where it is GitHub's refusal
// (StoreRefusal), and logs a store that fails: the pass goes on either way.
func (r *Reconcile) storePairRefusal(ctx context.Context, fact MissingFact, err error) {
	if _, stored := StoreRefusal(ctx, r.pool, fact, cmp.Or(ReadIDOf(ctx), deployAttributionReader), err); stored != nil {
		slog.Warn("dispatch: store GitHub's refusal of a deploy's merge-hold pair", "fact", fact.String(), "error", stored)
	}
}

func (r *Reconcile) readDeployCommit(ctx context.Context, repoFull, commit string) deployCommitAnswer {
	held, err := RepositoryHoldsCommit(ctx, r.github, repoFull, commit)
	switch {
	case err != nil && RepositoryUnreadable(err):
		return deployCommitRefused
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

func pullRequestShipJoin(alias string) string {
	return `left join lateral (
			select d.id as ship_deploy, d.run_id as ship_run, d.deployed_at as ship_at
			from pull_request_deploys a join deploys d on d.id = a.deploy_id
			where a.repo = lower(` + alias + `.repo) and a.number = ` + alias + `.number
		) ship on true`
}

const pullRequestShipColumns = `ship.ship_deploy, ship.ship_run, ship.ship_at,
	merged_at >= (
		select min(earliest.deployed_at) from deploys earliest
		where lower(earliest.repo) = (select lower(shipping.repo) from deploys shipping where shipping.id = ship.ship_deploy)
	) as ship_lead_timed`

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
