package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// merges.go owns what Dispatch knows of the merge of an issue's work: which merged pull
// requests are an issue's, in its own repository and in a repository it links one in, newest
// merge first (MergeOfIssue, MergeIn); which merged pull requests landed a branch on the base it
// merged into (LandingOf); one merged pull request by its number (MergedPullRequestOf); and
// whether a commit's history holds a merge commit (CommitHolds).
// The results read (api/results_merge.go) chooses from these the merge each branch a check is
// compared with must hold, and holds no store or GitHub read of its own.

// MergedPullRequest is one merged pull request as pull_request_heads stores it: what a reader
// needs to name the merge it made and to order it among others. HeadSHA is its final head, the
// commit the merge commit merged. MergeCommitSHA is "" where no write has carried it yet, and
// MergedAt nil where no write has carried the time. AttributionRule is the row's attribution_rule.
// Proven is whether its credit is proven (headProven); MergeIn answers every row it finds by a
// link proven (mergeInQuery). Incomplete is the stamp of the read that left the row's attribution
// incomplete, or that stamped such a row read (MarkPullRequestHeadChecked), zero where the row
// holds none.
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

// MergeTime is pull's row as a read orders merged pull requests by when each merged
// (api's fillMergeTimes), as AttributedHead.MergeTime is a head's.
func (pull MergedPullRequest) MergeTime() MergeTime {
	return MergeTime{Repo: pull.Repo, Number: pull.Number, MergedAt: pull.MergedAt, AttributionRule: pull.AttributionRule}
}

// mergedColumns are the columns every read of merged rows here takes, in readMerged's order, but
// the last, whether the row is proven, which mergedRow adds over the relation itself and a read
// that finds rows by a link answers true (mergeInQuery).
const mergedColumns = `repo, number, base_ref, head_sha, merge_commit_sha, merged_at, attribution_rule, ` +
	`attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at`

// mergedRow is mergedColumns and the row's proven flag (headProven), over the relation
// pull_request_heads.
var mergedRow = mergedColumns + `, ` + headProven("pull_request_heads")

// NewestMergeFirst orders merged rows by merge time, latest first, with missing times last.
// A higher pull request number breaks a time tie, then the repository breaks a number tie,
// so the result does not depend on the planner's row order. It is not event_at, the newest
// event's updated_at, which an edit of a pull request that merged earlier moves past a later merge.
const NewestMergeFirst = `merged_at desc nulls last, number desc, repo`

// readMerged runs query, which selects mergedColumns, and reads its rows; what names them in an
// error.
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
	return readMerged(ctx, q, answers, "the merged pull requests of "+issueKey, mergeOfIssueRead, issueKey)
}

var mergeOfIssueQuery = `
	select ` + mergedRow + ` from pull_request_heads
	where issue_key = $1 and state = 'merged'
	order by ` + NewestMergeFirst

var mergeOfIssueRead = newHeadsStatement("", mergeOfIssueQuery, 1, "")

// MergeIn is MergeOfIssue for repoFull, a repository issueKey does not resolve to: every merged
// pull request the issue's external links name there (linkedPullRequestTerms), newest merge
// first. A repository the issue resolves to answers none. A pull request two links name is listed
// once.
func (a *Attributor) MergeIn(ctx context.Context, q store.Queryer, issueKey, repoFull string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, fmt.Sprintf("the merged pull requests %s links in %s", issueKey, repoFull),
		a.mergeInRead, issueKey, repoFull)
}

// LandingOf is every merged pull request of repo whose head was branch, newest merge first: the
// pull requests that landed branch on the base each merged into. A reader that follows an
// issue's merge on an integration branch to the default branch asks it of that branch, and takes
// the newest one whose final head holds the merge it follows (api/results_merge.go). repo is
// compared without case, as HeadStoredAt compares it, since a row an envelope wrote carries
// GitHub's spelling; the branch is compared as it is, since a git branch name is case-sensitive.
// The read is one lookup on pull_request_heads_merged_head_ref (migration 20261125125702).
func LandingOf(ctx context.Context, q store.Queryer, repo, branch string, answers HeadAnswers) ([]MergedPullRequest, error) {
	return readMerged(ctx, q, answers, fmt.Sprintf("the merged pull requests of %s from %s", repo, branch), landingRead, repo, branch)
}

var landingQuery = `
	select ` + mergedRow + ` from pull_request_heads
	where lower(repo) = lower($1) and head_ref = $2 and state = 'merged'
	order by ` + NewestMergeFirst

var landingRead = newHeadsStatement("", landingQuery, 2, "")

// MergedPullRequestOf is pull request number of repo where it merged, as pull_request_heads holds
// it with answers laid over it (HeadAnswers), and false where no merged row of it is held, with
// the merge commit, the time of merge and the stamp of the read that left it incomplete. repo is
// compared without case, as LandingOf compares it.
func MergedPullRequestOf(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (MergedPullRequest, bool, error) {
	merged, err := readMerged(ctx, q, answers, fmt.Sprintf("the merged pull request %s#%d", repo, number), mergedPullRequestRead, repo, number)
	if err != nil || len(merged) == 0 {
		return MergedPullRequest{}, false, err
	}
	return merged[0], true, nil
}

var mergedPullRequestOfQuery = `
	select ` + mergedRow + ` from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and state = 'merged'`

var mergedPullRequestRead = newHeadsStatement("", mergedPullRequestOfQuery, 2, "")

// headForRefresh is the current request's row that a writer's unreadable refresh would stamp.
// It uses the same head relation as every comparison, including earlier local learning. The row
// carries its attribution, its completeness, its proof (attribution_complete, stampedProof) and
// the stamp of the read that left it incomplete.
func headForRefresh(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (PullRequestHead, bool, error) {
	query, args := headForRefreshRead.query(answers, repo, number)
	var head PullRequestHead
	var proof stampedProof
	var by, cause *string
	var at *time.Time
	err := q.QueryRow(ctx, query, args...).Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef,
		&head.BaseRef, &head.State, &head.IssueKey, &head.AttributionSource, &head.EventAt, &head.MergeCommitSHA,
		&head.MergedAt, &head.AttributionComplete, &by, &cause, &at, &proof.wholeRead, &proof.historyDecided)
	if errors.Is(err, pgx.ErrNoRows) {
		return PullRequestHead{}, false, nil
	}
	if err != nil {
		return PullRequestHead{}, false, fmt.Errorf("read the current pull request head a refresh would stamp: %w", err)
	}
	head.stamp, head.incomplete = &proof, earlierReadOf(by, cause, at)
	return head, true, nil
}

var headForRefreshQuery = `
	select repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, event_at,
		merge_commit_sha, merged_at, attribution_complete, attribution_incomplete_by, attribution_incomplete_cause,
		attribution_incomplete_at, ` + headProofColumns + `
	from pull_request_heads where repo = $1 and number = $2`

var headForRefreshRead = newHeadsStatement("", headForRefreshQuery, 2, "")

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

// CommitHolds answers whether commit's history holds merge, in repoFull, the repository of the
// commit. A stored answer answers first; else GitHub's compare of commit with merge
// (githubapp.Client.CommitOnBranch with commit as its base side: `behind` and `identical` say the
// commit holds the merge) is asked, and the answer is stored in commit_holds, including
// when the request has a read-only credential. A stored yes or no never expires because
// the commits never change. A store that fails is logged (storeCommitHolds).
// GitHub's 422 `not_available`, a diff it cannot build, is such a no, which CommitOnBranch answers
// as it answers `ahead`. A read that fails is stored nowhere and answers HoldUnknown, so the next
// read asks GitHub again: a 403 or a 404 (the App cannot read the repository, or the repository
// does not hold one of the commits) as a rate limit, a 5xx or a timeout does. The repository is
// lowercased in the key, as branch_commits keys its own (readBranchCommit), since one repository
// reaches here under GitHub's spelling and under the lowercased one an issue's repository is stored
// under. The error is why the answer is HoldUnknown: GitHub's failure, the token mint's, a name
// GitHub's names do not allow, the GitHub deadline's or the caller's end. It is nil beside every
// other answer; pairFailure reads from it whether the failure is the pair's. The compare is one
// call (askCommitHolds), after the token mint, which takes no call slot.
func (c *Branches) CommitHolds(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, repoFull, commit, merge string, now time.Time,
) (HoldAnswer, error) {
	answer, err := readCommitHold(ctx, pool, repoFull, commit, merge)
	if !errors.Is(err, pgx.ErrNoRows) {
		return answer, err
	}

	// Only a cold pair needs a session. Register before inspecting ownership so a
	// contender cannot miss the owner's completion, and never hold a transaction
	// or consume a connection from the request pool while GitHub runs.
	ctx, cancel := context.WithTimeout(ctx, commitCompareBound)
	defer cancel()
	conn, err := pool.Listener(ctx)
	if err != nil {
		return HoldUnknown, err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		_ = conn.Close(cleanup)
	}()
	key := strings.ToLower(repoFull) + ":" + commit + ":" + merge
	hash := fnv.New64a()
	_, _ = hash.Write([]byte("dispatch-commit-hold:" + key))
	lock := int64(hash.Sum64())
	channel := fmt.Sprintf("dispatch_commit_hold_%016x", hash.Sum64())
	if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
		return HoldUnknown, err
	}
	var acquired bool
	if err := conn.QueryRow(ctx, "select pg_try_advisory_lock($1)", lock).Scan(&acquired); err != nil {
		return HoldUnknown, err
	}
	answer, err = readCommitHold(ctx, conn, repoFull, commit, merge)
	if !acquired {
		if !errors.Is(err, pgx.ErrNoRows) {
			return answer, err
		}
		return awaitCommitHold(ctx, conn, key, repoFull, commit, merge)
	}
	notice := commitHoldNotice{Key: key}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		payload, _ := json.Marshal(notice)
		// The release and the notification have one statement boundary: everyone
		// who observed the lock has already subscribed when this commit notifies.
		_, _ = conn.Exec(cleanup, "select pg_notify($1, $2), pg_advisory_unlock($3)", channel, string(payload), lock)
	}()
	if !errors.Is(err, pgx.ErrNoRows) {
		notice.record(err)
		return answer, err
	}
	if githubrate.CallerOf(ctx) == githubrate.ResultsCaller {
		ctx = githubrate.WithResultsComparison(ctx)
	}
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	var holds bool
	if err == nil {
		holds, err = askCommitHolds(ctx, client, token, owner, repo, commit, merge)
	}
	if err == nil {
		err = storeCommitHolds(ctx, pool, repoFull, commit, merge, holds, now)
	}
	if err != nil {
		notice.record(err)
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: answer whether a commit holds a merge", "repo", repoFull, "commit", commit, "merge", merge, "error", err)
		}
		return HoldUnknown, err
	}
	return holdAnswerOf(holds), nil
}

// This bounds an unbounded caller and a waiter whose owner stops without notifying.
// The results request's earlier deadline still applies.
const commitCompareBound = 40 * time.Second

type commitHoldRows interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readCommitHold(ctx context.Context, q commitHoldRows, repoFull, commit, merge string) (HoldAnswer, error) {
	var holds bool
	err := q.QueryRow(ctx, `
		select holds from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3
	`, repoFull, commit, merge).Scan(&holds)
	if err != nil {
		return HoldUnknown, err
	}
	return holdAnswerOf(holds), nil
}

// The notice is only for overlapping readers. A failed attempt never adds a
// verdict to commit_holds, and a later request can try again.
type commitHoldNotice struct {
	Key     string
	Failure string `json:",omitempty"`
	Missing bool   `json:",omitempty"`
}

func (n *commitHoldNotice) record(err error) {
	if err != nil {
		n.Failure = err.Error()
		n.Missing = pairFailure(err)
	}
}

func awaitCommitHold(ctx context.Context, conn *pgx.Conn, key, repoFull, commit, merge string) (HoldAnswer, error) {
	for {
		completed, err := conn.WaitForNotification(ctx)
		if err != nil {
			return HoldUnknown, fmt.Errorf("wait for the shared commit comparison: %w", err)
		}
		var notice commitHoldNotice
		if err := json.Unmarshal([]byte(completed.Payload), &notice); err != nil {
			return HoldUnknown, fmt.Errorf("read the shared commit comparison notice: %w", err)
		}
		if notice.Key != key {
			continue
		}
		if notice.Missing {
			return HoldUnknown, fmt.Errorf("%w: %s", githubapp.ErrCompareNotFound, notice.Failure)
		}
		if notice.Failure != "" {
			return HoldUnknown, errors.New(notice.Failure)
		}
		return readCommitHold(ctx, conn, repoFull, commit, merge)
	}
}

// askCommitHolds is GitHub's compare of commit with merge in owner/repo (CommitHolds), one call
// (askGitHub).
func askCommitHolds(ctx context.Context, client *githubapp.Client, token, owner, repo, commit, merge string) (bool, error) {
	return askGitHub(ctx, func(call context.Context) (bool, error) {
		return client.CommitOnBranch(call, token, owner, repo, commit, merge)
	})
}

// pairFailure reports whether err, the failure CommitHolds answers beside HoldUnknown, is the
// pair's, so that only the read of the deploy's commit can say whose failure it is
// (firstHoldingDeploy). It reads the tag githubapp.Client.CommitOnBranch puts on the pair's
// failures, githubapp.ErrCompareNotFound, and classes nothing itself: CommitOnBranch decides how
// GitHub's answer to the compare is classed. Every failure without that tag is the repository's,
// the compare's and those of the reads before it (repositoryRead's) alike. GitHub's 422
// `not_available` is no failure but an answer, "does not hold", so it never reaches here.
func pairFailure(err error) bool {
	return errors.Is(err, githubapp.ErrCompareNotFound)
}

// storeCommitHolds stores GitHub's answer for one pair, whether commit's history holds merge in
// repoFull, in commit_holds under the repository in lower case, checked at now, and keeps it for
// good: a pair that already has an answer keeps it. It is the one write of commit_holds, for the
// compare's answer (CommitHolds) and for the attribution step's proof that the repository does not
// hold commit (firstHoldingDeploy, from readDeployCommit's deployCommitAbsent). A write that fails
// is logged and stores nothing, so the next read of the pair asks GitHub again.
func storeCommitHolds(ctx context.Context, pool *store.Pool, repoFull, commit, merge string, holds bool, now time.Time) error {
	_, err := pool.Exec(ctx, `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, commit_sha, merge_sha) do nothing
	`, repoFull, commit, merge, holds, now)
	if err != nil {
		slog.Warn("dispatch: record whether a commit holds a merge", "repo", repoFull, "commit", commit, "merge", merge, "holds", holds, "error", err)
	}
	return err
}

// holdAnswerOf is GitHub's yes or no as a HoldAnswer.
func holdAnswerOf(holds bool) HoldAnswer {
	if holds {
		return Holds
	}
	return DoesNotHold
}
