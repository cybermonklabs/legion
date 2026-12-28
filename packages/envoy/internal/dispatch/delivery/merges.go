package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergedPullRequest is one merged pull request as pull_request_heads stores it: what a reader
// needs to name the merge it made and to order it among others. HeadSHA is its final head, the
// commit the merge commit merged. An empty MergeCommitSHA or nil MergedAt means the store has
// no record of that fact. AttributionRule is the rule that last judged the row. The reconcile
// offers a row judged by an older rule or a row a writer left unread (ListStalePullRequestHeads).
// Proven is whether its credit is proven (headProven); MergeIn answers every row it finds by a link
// proven (mergeInQuery). Incomplete is the stamp of the read that left the row's attribution incomplete,
// or that stamped such a row read (MarkPullRequestHeadChecked), zero where the row holds none.
type MergedPullRequest struct {
	Repo            string
	Number          int
	BaseRef         string
	HeadSHA         string
	MergeCommitSHA  string
	MergedAt        *time.Time
	AttributionRule int
	Incomplete      EarlierRead
	Proven          bool
}

// MergeTime carries the fields used to order merged pull requests.
func (pull MergedPullRequest) MergeTime() MergeTime {
	return MergeTime{Repo: pull.Repo, Number: pull.Number, MergedAt: pull.MergedAt, AttributionRule: pull.AttributionRule}
}

const mergedColumns = `repo, number, base_ref, head_sha, merge_commit_sha, merged_at, attribution_rule, ` +
	`attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at`

var mergedRow = mergedColumns + `, ` + headProven("pull_request_heads")

// NewestMergeFirst orders merged rows by merge time, latest first, with missing times last.
// A higher pull request number breaks a time tie, then the repository breaks a number tie,
// so the result does not depend on the planner's row order. It is not event_at, the newest
// event's updated_at, which an edit of a pull request that merged earlier moves past a later merge.
const NewestMergeFirst = `merged_at desc nulls last, number desc, repo`

func readMerged(ctx context.Context, q store.Queryer, answers HeadAnswers, what, writerSQL, answeredSQL string, args ...any) ([]MergedPullRequest, error) {
	var rows pgx.Rows
	var err error
	if answers.empty() {
		rows, err = q.Query(ctx, writerSQL, args...)
	} else {
		rows, err = q.Query(ctx, answeredSQL, append(args, answers.args()...)...)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	defer rows.Close()
	var merged []MergedPullRequest
	for rows.Next() {
		var pull MergedPullRequest
		var by, cause *string
		var at *time.Time
		if err := rows.Scan(&pull.Repo, &pull.Number, &pull.BaseRef, &pull.HeadSHA, &pull.MergeCommitSHA,
			&pull.MergedAt, &pull.AttributionRule, &by, &cause, &at, &pull.Proven); err != nil {
			return nil, fmt.Errorf("read %s: %w", what, err)
		}
		pull.Incomplete = earlierReadOf(by, cause, at)
		merged = append(merged, pull)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return merged, nil
}

// MergeOfIssue is every merged pull request attributed to issueKey, newest merge first
// (NewestMergeFirst): the merges of the issue's work in the repository it resolves to, each on
// the branch it merged into, and each with whether its credit is proven (Proven). The rows are read
// through pull_request_heads_issue_head's leading column.
func (a *Attributor) MergeOfIssue(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, "the merged pull requests of "+issueKey, mergeOfIssueWriterRead, mergeOfIssueAnsweredRead, issueKey)
}

var mergeOfIssueQuery = `
	select ` + mergedRow + ` from pull_request_heads
	where issue_key = $1 and state = 'merged' and read_via is null
	order by ` + NewestMergeFirst

var mergeOfIssueWriterRead = storedHeadsWith + mergeOfIssueQuery

var mergeOfIssueAnsweredRead = "with recursive " + answeredHeadsRelation(2, "") + "\n" + mergeOfIssueQuery

// MergeIn is MergeOfIssue for repoFull, a repository issueKey does not resolve to: every merged
// pull request the issue's external links name there (linkedPullRequestTerms), newest merge
// first. A repository the issue resolves to answers none. A pull request two links name is listed
// once.
func (a *Attributor) MergeIn(ctx context.Context, q store.Queryer, issueKey, repoFull string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, fmt.Sprintf("the merged pull requests %s links in %s", issueKey, repoFull),
		mergeInWriterRead, mergeInAnsweredRead, issueKey, repoFull)
}

var (
	mergeInWriterRead   = "with recursive " + linkedPullRequestTerms() + ",\n\t" + storedHeadsRelation + "\n" + mergeInQuery
	mergeInAnsweredRead = "with recursive " + linkedPullRequestTerms() + ",\n\t" + answeredHeadsRelation(3, "") + "\n" + mergeInQuery
)

// LandingOf is every merged pull request of repo whose head was branch, newest merge first: the
// pull requests that landed branch on the base each merged into. A reader that follows an
// issue's merge on an integration branch to the default branch asks it of that branch, and takes
// the newest one whose final head holds the merge it follows (api/results_merge.go). repo is
// compared without case, as HeadStoredAt compares it, since a row an envelope wrote carries
// GitHub's spelling; the branch is compared as it is, since a git branch name is case-sensitive.
// The read is one lookup on pull_request_heads_merged_head_ref (migration 20261125125702).
func LandingOf(ctx context.Context, q store.Queryer, repo, branch string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, fmt.Sprintf("the merged pull requests of %s from %s", repo, branch),
		landingWriterRead, landingAnsweredRead, repo, branch)
}

var landingQuery = `
	select ` + mergedRow + ` from pull_request_heads
	where lower(repo) = lower($1) and head_ref = $2 and state = 'merged'
	order by ` + NewestMergeFirst

var landingWriterRead = storedHeadsWith + landingQuery

var landingAnsweredRead = "with recursive " + answeredHeadsRelation(3, "") + "\n" + landingQuery

// MergedPullRequestOf is pull request number of repo where it merged, as pull_request_heads holds
// it with answers laid over it (HeadAnswers), and false where no merged row of it is held, with
// the merge commit, the time of merge and the stamp of the read that left it incomplete. repo is
// compared without case, as LandingOf compares it.
func MergedPullRequestOf(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (MergedPullRequest, bool, error) {
	merged, err := readMerged(ctx, q, answers, fmt.Sprintf("the merged pull request %s#%d", repo, number),
		mergedPullRequestWriterRead, mergedPullRequestAnsweredRead, repo, number)
	if err != nil || len(merged) == 0 {
		return MergedPullRequest{}, false, err
	}
	return merged[0], true, nil
}

var mergedPullRequestOfQuery = `
	select ` + mergedRow + ` from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and state = 'merged'`

var mergedPullRequestWriterRead = storedHeadsWith + mergedPullRequestOfQuery

var mergedPullRequestAnsweredRead = "with recursive " + answeredHeadsRelation(3, "") + "\n" + mergedPullRequestOfQuery

// HoldAnswer is what Dispatch can say about one commit's history holding one merge commit.
// HoldUnknown is that it cannot say now: the read failed, or the App cannot read the repository.
// It is kept apart from DoesNotHold, as BranchAnswer keeps BranchUnknown apart, because a read
// that failed is no verdict about the work.
type HoldAnswer int

const (
	// HoldUnknown is no answer: nothing stored answers, and GitHub could not be read.
	HoldUnknown HoldAnswer = iota
	// Holds is that the commit is the merge commit or a later commit whose history holds it.
	Holds
	// DoesNotHold is that the commit's history does not hold the merge commit.
	DoesNotHold
)

// String names the answer for a log line and a test's failure message.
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

// StoredCommitHolds is the stored answer whether commit's history holds merge in repo
// (commit_holds), and false where none is stored. repo is compared without case.
func StoredCommitHolds(ctx context.Context, q store.Queryer, repo, commit, merge string) (HoldAnswer, bool, error) {
	var holds bool
	err := q.QueryRow(ctx, `
		select holds from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3
	`, repo, commit, merge).Scan(&holds)
	if errors.Is(err, pgx.ErrNoRows) {
		return HoldUnknown, false, nil
	}
	if err != nil {
		return HoldUnknown, false, fmt.Errorf("read whether %s@%s holds %s: %w", repo, commit, merge, err)
	}
	return holdAnswerOf(holds), true, nil
}

// ReadCommitHolds answers whether commit's history holds merge, in repo, the repository of the
// commit. A stored answer answers first (StoredCommitHolds) and sends nothing; else it asks GitHub's
// compare of commit with merge (githubapp.Client.CommitOnBranch with commit as its base side:
// `behind` and `identical` say the commit holds the merge), one call after the token mint, which
// takes no call slot, and, only where GitHub answers that compare 404, one read of the repository
// after it (confirmCommitAbsent, a call of its own). GitHub's answer is kept for good, a no as a yes
// is, since two commits never change: one transaction inserts it into commit_holds and deletes the
// pair's commit_holds_unread row. GitHub's 422 `not_available`, a diff it cannot build, is such a
// no, which CommitOnBranch answers as it answers `ahead`. The repository is lowercased in the key,
// since one repository reaches here under GitHub's spelling and under the lowercased one an issue's
// repository is stored under.
//
// A read that fails stores nothing itself and answers HoldUnknown with its error, so the next read
// asks GitHub again unless its caller stores the failure: a 403 or a 404 (the App cannot read the
// repository, or the repository does not hold one of the commits), a rate limit, a 5xx, a timeout,
// the token mint's failure, a name GitHub's names do not allow, the GitHub deadline or the caller's
// end; pairFailure reads from it whether the failure is the pair's. A compare's 404 answers as
// confirmCommitAbsent says: commit_not_found where GitHub answers the repository's read,
// repository_unreadable where it answers that read 403 or 404, and the read's own failure, no
// refusal, where that read fails otherwise or its permit is refused (RefusalOf). A store that
// fails answers GitHub's answer with the store's error, and leaves both tables as they were.
func ReadCommitHolds(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo, commit, merge string, now time.Time) (HoldAnswer, error) {
	return readCommitHolds(ctx, pool, client, repo, commit, merge, now, true)
}

// readCommitHolds is ReadCommitHolds, which reads the repository after a compare's 404 only where
// confirm is true: a caller that settles that 404 by a read of its own (the deploy attribution's
// read of the deploy's commit) sends no second one.
func readCommitHolds(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo, commit, merge string, now time.Time, confirm bool) (HoldAnswer, error) {
	answer, found, err := StoredCommitHolds(ctx, pool, repo, commit, merge)
	if err != nil || found {
		return answer, err
	}
	holds, err := askHoldsConfirming(ctx, client, repo, commit, merge, confirm)
	if err != nil {
		return HoldUnknown, err
	}
	return holdAnswerOf(holds), storeCommitHolds(ctx, pool, repo, commit, merge, holds, now)
}

func askHolds(ctx context.Context, client *githubapp.Client, repoFull, commit, merge string) (bool, error) {
	return askHoldsConfirming(ctx, client, repoFull, commit, merge, true)
}

func askHoldsConfirming(ctx context.Context, client *githubapp.Client, repoFull, commit, merge string, confirm bool) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return false, err
	}
	holds, err := askCommitHolds(ctx, client, token, owner, repo, commit, merge)
	if err != nil && confirm {
		return false, confirmCommitAbsent(ctx, client, token, owner, repo, err)
	}
	return holds, err
}

func askCommitHolds(ctx context.Context, client *githubapp.Client, token, owner, repo, commit, merge string) (bool, error) {
	return askGitHub(ctx, func(call context.Context) (bool, error) {
		return client.CommitOnBranch(call, token, owner, repo, commit, merge)
	})
}

func pairFailure(err error) bool {
	return errors.Is(err, githubapp.ErrCompareNotFound)
}

func storeCommitHolds(ctx context.Context, pool *store.Pool, repoFull, commit, merge string, holds bool, now time.Time) error {
	tx, err := pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("record whether %s@%s holds %s: %w", repoFull, commit, merge, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, commit_sha, merge_sha) do nothing
	`, repoFull, commit, merge, holds, now); err != nil {
		return fmt.Errorf("record whether %s@%s holds %s: %w", repoFull, commit, merge, err)
	}
	if _, err := tx.Exec(ctx, `
		delete from commit_holds_unread where repo = lower($1) and commit_sha = $2 and merge_sha = $3
	`, repoFull, commit, merge); err != nil {
		return fmt.Errorf("record whether %s@%s holds %s: %w", repoFull, commit, merge, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("record whether %s@%s holds %s: %w", repoFull, commit, merge, err)
	}
	return nil
}

func holdAnswerOf(holds bool) HoldAnswer {
	if holds {
		return Holds
	}
	return DoesNotHold
}
