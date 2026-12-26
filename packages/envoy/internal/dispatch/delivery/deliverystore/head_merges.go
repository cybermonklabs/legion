package deliverystore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const mergedColumns = `repo, number, base_ref, head_sha, merge_commit_sha, merged_at, attribution_rule`

// NewestMergeFirst orders by merge time, then pull request number and repository.
const NewestMergeFirst = `merged_at desc nulls last, number desc, repo`

// MergeOfIssueQuery selects merges attributed to an issue in its own repository.
const MergeOfIssueQuery = `
	select ` + mergedColumns + ` from pull_request_heads
	where issue_key = $1 and state = 'merged' and read_via is null
	order by ` + NewestMergeFirst

var mergeOfIssueStoredStatement = store.NewStatement("delivery.mergeOfIssueStored", storedHeadsWith+MergeOfIssueQuery, store.Read)
var mergeOfIssueAnsweredStatement = store.NewStatement("delivery.mergeOfIssueAnswered", "with recursive "+answeredHeads2+"\n"+MergeOfIssueQuery, store.Read).Compose(allHeadAnswers)

// MergeInQuery selects distinct linked merges in a repository.
const MergeInQuery = `
	select ` + mergedColumns + ` from (
		select distinct h.repo, h.number, h.base_ref, h.head_sha, h.merge_commit_sha,
			h.merged_at, h.attribution_rule
		from linked_pulls l
		` + linkedHeadJoin + `
		where lower(l.repo) = lower($2) and h.state = 'merged'
	) merged
	order by ` + NewestMergeFirst

var mergeInStoredStatement = store.NewStatement("delivery.mergeInStored", "with recursive "+linkedPullRequestTerms+",\n\t"+storedHeadsRelation+"\n"+MergeInQuery, store.Read)
var mergeInAnsweredStatement = store.NewStatement("delivery.mergeInAnswered", "with recursive "+linkedPullRequestTerms+",\n\t"+answeredHeads3+"\n"+MergeInQuery, store.Read).Compose(allHeadAnswers)

// LandingQuery selects merges whose final head branch is the requested branch.
const LandingQuery = `
	select ` + mergedColumns + ` from pull_request_heads
	where lower(repo) = lower($1) and head_ref = $2 and state = 'merged'
	order by ` + NewestMergeFirst

var landingStoredStatement = store.NewStatement("delivery.landingStored", storedHeadsWith+LandingQuery, store.Read)
var landingAnsweredStatement = store.NewStatement("delivery.landingAnswered", "with recursive "+answeredHeads3+"\n"+LandingQuery, store.Read).Compose(allHeadAnswers)

// MergedPullRequestOfQuery selects a merged pull request under any repository case spelling.
const MergedPullRequestOfQuery = `
	select ` + mergedColumns + ` from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and state = 'merged'`

var mergedPullRequestStoredStatement = store.NewStatement("delivery.mergedPullRequestStored", storedHeadsWith+MergedPullRequestOfQuery, store.Read)
var mergedPullRequestAnsweredStatement = store.NewStatement("delivery.mergedPullRequestAnswered", "with recursive "+answeredHeads3+"\n"+MergedPullRequestOfQuery, store.Read).Compose(allHeadAnswers)

// HeadForRefreshQuery selects the effective facts a refused refresh may stamp.
const HeadForRefreshQuery = `
	select repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at,
		merge_commit_sha, merged_at, attribution_complete
	from pull_request_heads where repo = $1 and number = $2`

var headForRefreshStoredStatement = store.NewStatement("delivery.headForRefreshStored", storedHeadsWith+HeadForRefreshQuery, store.Read)
var headForRefreshAnsweredStatement = store.NewStatement("delivery.headForRefreshAnswered", "with recursive "+answeredHeads3+"\n"+HeadForRefreshQuery, store.Read).Compose(allHeadAnswers)

func collectMerged(rows pgx.Rows, err error, what string) ([]deliverydata.MergedPullRequest, error) {
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	merged, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.MergedPullRequest, error) {
		var pull deliverydata.MergedPullRequest
		err := row.Scan(&pull.Repo, &pull.Number, &pull.BaseRef, &pull.HeadSHA, &pull.MergeCommitSHA, &pull.MergedAt, &pull.AttributionRule)
		return pull, err
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return merged, nil
}

// MergeOfIssue reads merged heads attributed to an issue.
func MergeOfIssue(ctx context.Context, db any, issue string, answers []any) ([]deliverydata.MergedPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.MergedPullRequest, error) {
		var rows pgx.Rows
		var err error
		if len(answers) == 0 {
			rows, err = mergeOfIssueStoredStatement.Query(ctx, tx, issue)
		} else {
			rows, err = mergeOfIssueAnsweredStatement.Query(ctx, tx, append([]any{issue}, answers...)...)
		}
		return collectMerged(rows, err, "the merged pull requests of "+issue)
	})
}

// MergeIn reads merged heads explicitly linked in another repository.
func MergeIn(ctx context.Context, db any, issue, repo string, answers []any) ([]deliverydata.MergedPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.MergedPullRequest, error) {
		var rows pgx.Rows
		var err error
		if len(answers) == 0 {
			rows, err = mergeInStoredStatement.Query(ctx, tx, issue, repo)
		} else {
			rows, err = mergeInAnsweredStatement.Query(ctx, tx, append([]any{issue, repo}, answers...)...)
		}
		return collectMerged(rows, err, fmt.Sprintf("the merged pull requests %s links in %s", issue, repo))
	})
}

// LandingOf reads the merges made from one branch.
func LandingOf(ctx context.Context, db any, repo, branch string, answers []any) ([]deliverydata.MergedPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.MergedPullRequest, error) {
		var rows pgx.Rows
		var err error
		if len(answers) == 0 {
			rows, err = landingStoredStatement.Query(ctx, tx, repo, branch)
		} else {
			rows, err = landingAnsweredStatement.Query(ctx, tx, append([]any{repo, branch}, answers...)...)
		}
		return collectMerged(rows, err, fmt.Sprintf("the merged pull requests of %s from %s", repo, branch))
	})
}

// MergedPullRequestOf reads one effective merged pull request.
func MergedPullRequestOf(ctx context.Context, db any, repo string, number int, answers []any) (deliverydata.MergedPullRequest, bool, error) {
	type result struct {
		pull  deliverydata.MergedPullRequest
		found bool
	}
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (result, error) {
		var rows pgx.Rows
		var err error
		if len(answers) == 0 {
			rows, err = mergedPullRequestStoredStatement.Query(ctx, tx, repo, number)
		} else {
			rows, err = mergedPullRequestAnsweredStatement.Query(ctx, tx, append([]any{repo, number}, answers...)...)
		}
		merged, err := collectMerged(rows, err, fmt.Sprintf("the merged pull request %s#%d", repo, number))
		if err != nil || len(merged) == 0 {
			return result{}, err
		}
		return result{pull: merged[0], found: true}, nil
	})
	return read.pull, read.found, err
}

// HeadForRefresh reads the effective row without reading or writing GitHub.
func HeadForRefresh(ctx context.Context, db any, repo string, number int, answers []any) (deliverydata.HeadRecord, bool, error) {
	type result struct {
		head  deliverydata.HeadRecord
		found bool
	}
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (result, error) {
		var row pgx.Row
		if len(answers) == 0 {
			row = headForRefreshStoredStatement.QueryRow(ctx, tx, repo, number)
		} else {
			row = headForRefreshAnsweredStatement.QueryRow(ctx, tx, append([]any{repo, number}, answers...)...)
		}
		var head deliverydata.HeadRecord
		err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.BaseRef, &head.State, &head.IssueKey, &head.EventAt, &head.MergeCommitSHA, &head.MergedAt, &head.AttributionComplete)
		if errors.Is(err, pgx.ErrNoRows) {
			return result{}, nil
		}
		return result{head: head, found: err == nil}, err
	})
	if err != nil {
		return deliverydata.HeadRecord{}, false, fmt.Errorf("read the current pull request head a refresh would stamp: %w", err)
	}
	return read.head, read.found, nil
}
