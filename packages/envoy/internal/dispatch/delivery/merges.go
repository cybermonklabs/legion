package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type MergedPullRequest struct {
	Repo            string
	Number          int
	BaseRef         string
	HeadSHA         string
	MergeCommitSHA  string
	MergedAt        *time.Time
	AttributionRule int
}

func (pull MergedPullRequest) MergeTime() MergeTime {
	return MergeTime{Repo: pull.Repo, Number: pull.Number, MergedAt: pull.MergedAt, AttributionRule: pull.AttributionRule}
}

const mergedColumns = `repo, number, base_ref, head_sha, merge_commit_sha, merged_at, attribution_rule`

const NewestMergeFirst = `merged_at desc nulls last, number desc, repo`

func readMerged(ctx context.Context, q store.Queryer, answers HeadAnswers, what string, statement headsStatement, parameters ...any) ([]MergedPullRequest, error) {
	query, args := statement.query(answers, parameters...)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	defer rows.Close()
	var merged []MergedPullRequest
	for rows.Next() {
		var pull MergedPullRequest
		if err := rows.Scan(&pull.Repo, &pull.Number, &pull.BaseRef, &pull.HeadSHA, &pull.MergeCommitSHA,
			&pull.MergedAt, &pull.AttributionRule); err != nil {
			return nil, fmt.Errorf("read %s: %w", what, err)
		}
		merged = append(merged, pull)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return merged, nil
}

func (a *Attributor) MergeOfIssue(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, "the merged pull requests of "+issueKey, mergeOfIssueRead, issueKey)
}

var mergeOfIssueQuery = `
	select ` + mergedColumns + ` from pull_request_heads
	where issue_key = $1 and state = 'merged' and read_via is null
	order by ` + NewestMergeFirst

var mergeOfIssueRead = newHeadsStatement("", mergeOfIssueQuery, 1, "")

func (a *Attributor) MergeIn(ctx context.Context, q store.Queryer, issueKey, repoFull string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, fmt.Sprintf("the merged pull requests %s links in %s", issueKey, repoFull),
		a.mergeInRead, issueKey, repoFull)
}

func LandingOf(ctx context.Context, q store.Queryer, repo, branch string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, fmt.Sprintf("the merged pull requests of %s from %s", repo, branch), landingRead, repo, branch)
}

var landingQuery = `
	select ` + mergedColumns + ` from pull_request_heads
	where lower(repo) = lower($1) and head_ref = $2 and state = 'merged'
	order by ` + NewestMergeFirst

var landingRead = newHeadsStatement("", landingQuery, 2, "")

func MergedPullRequestOf(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (MergedPullRequest, bool, error) {
	merged, err := readMerged(ctx, q, answers, fmt.Sprintf("the merged pull request %s#%d", repo, number), mergedPullRequestRead, repo, number)
	if err != nil || len(merged) == 0 {
		return MergedPullRequest{}, false, err
	}
	return merged[0], true, nil
}

var mergedPullRequestOfQuery = `
	select ` + mergedColumns + ` from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and state = 'merged'`

var mergedPullRequestRead = newHeadsStatement("", mergedPullRequestOfQuery, 2, "")

func headForRefresh(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (PullRequestHead, bool, error) {
	query, args := headForRefreshRead.query(answers, repo, number)
	var head PullRequestHead
	err := q.QueryRow(ctx, query, args...).Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef,
		&head.BaseRef, &head.State, &head.IssueKey, &head.EventAt, &head.MergeCommitSHA, &head.MergedAt,
		&head.AttributionComplete)
	if errors.Is(err, pgx.ErrNoRows) {
		return PullRequestHead{}, false, nil
	}
	if err != nil {
		return PullRequestHead{}, false, fmt.Errorf("read the current pull request head a refresh would stamp: %w", err)
	}
	return head, true, nil
}

var headForRefreshQuery = `
	select repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at,
		merge_commit_sha, merged_at, attribution_complete
	from pull_request_heads where repo = $1 and number = $2`

var headForRefreshRead = newHeadsStatement("", headForRefreshQuery, 2, "")

type HoldAnswer int

const (
	HoldUnknown HoldAnswer = iota
	Holds
	DoesNotHold
)

func (a HoldAnswer) String() string {
	switch a {
	case Holds:
		return "holds"
	case DoesNotHold:
		return "does not hold"
	default:
		return "unknown"
	}
}

func (c *Branches) CommitHolds(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, repoFull, commit, merge string, now time.Time, readOnly bool,
) HoldAnswer {
	answer, _ := c.commitHolds(ctx, pool, client, repoFull, commit, merge, now, readOnly)
	return answer
}

func (c *Branches) commitHolds(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, repoFull, commit, merge string, now time.Time, readOnly bool,
) (HoldAnswer, error) {
	var holds bool
	err := pool.QueryRow(ctx, `
		select holds from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3
	`, repoFull, commit, merge).Scan(&holds)
	switch {
	case err == nil:
		return holdAnswerOf(holds), nil
	case !errors.Is(err, pgx.ErrNoRows):
		slog.Warn("dispatch: read whether a commit holds a merge", "repo", repoFull, "commit", commit, "merge", merge, "error", err)
	}
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err == nil {
		holds, err = client.CommitOnBranch(ctx, token, owner, repo, commit, merge)
	}
	if err != nil {
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: ask whether a commit holds a merge", "repo", repoFull, "commit", commit, "merge", merge, "error", err)
		}
		return HoldUnknown, err
	}
	if readOnly {
		return holdAnswerOf(holds), nil
	}
	storeCommitHolds(ctx, pool, repoFull, commit, merge, holds, now)
	return holdAnswerOf(holds), nil
}

func pairFailure(err error) bool {
	return errors.Is(err, githubapp.ErrCompareNotFound)
}

func storeCommitHolds(ctx context.Context, pool *store.Pool, repoFull, commit, merge string, holds bool, now time.Time) {
	if _, err := pool.Exec(ctx, `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, commit_sha, merge_sha) do nothing
	`, repoFull, commit, merge, holds, now); err != nil {
		slog.Warn("dispatch: record whether a commit holds a merge", "repo", repoFull, "commit", commit, "merge", merge, "holds", holds, "error", err)
	}
}

func holdAnswerOf(holds bool) HoldAnswer {
	if holds {
		return Holds
	}
	return DoesNotHold
}
