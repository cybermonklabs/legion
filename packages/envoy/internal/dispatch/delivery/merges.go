package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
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
// carries its attribution, its completeness, its proof (attribution_complete, stampedProof),
// whether the whole-read trigger judges it (stampedProof.judged) and the stamp of the read that
// left it incomplete.
func headForRefresh(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (PullRequestHead, bool, error) {
	query, args := headForRefreshRead.query(answers, repo, number)
	var head PullRequestHead
	var proof stampedProof
	var by, cause *string
	var at *time.Time
	err := q.QueryRow(ctx, query, args...).Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef,
		&head.BaseRef, &head.State, &head.IssueKey, &head.AttributionSource, &head.EventAt, &head.MergeCommitSHA,
		&head.MergedAt, &head.AttributionComplete, &by, &cause, &at, &proof.wholeRead, &proof.historyDecided, &proof.judged)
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
		attribution_incomplete_at, ` + headProofColumns + `, attribution_complete and not ` + headProven("pull_request_heads") + `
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

// CommitHolds answers whether commit's history holds merge in repoFull. A stored yes or no
// answers before GitHub App access is checked. On a miss, only the owner of the pair's durable
// lease asks GitHub, and only that attempt can publish. Overlapping readers see its outcome,
// including a failure that proves nothing about the commits. Later readers may retry a failure.
// GitHub's 422 not_available is a proved no (githubapp.Client.CommitOnBranch), not a failure.
func (c *Branches) CommitHolds(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, repoFull, commit, merge string, now time.Time,
) (HoldAnswer, error) {
	answer, err := readCommitHold(ctx, pool, repoFull, commit, merge)
	if !errors.Is(err, pgx.ErrNoRows) {
		return answer, err
	}

	ctx, cancel := context.WithTimeout(ctx, commitCompareBound)
	defer cancel()
	call, done := GitHubCall(ctx)
	defer done(nil)
	pair := commitHoldPair{repoFull, commit, merge}
	for {
		// Start the HTTP bound before taking the lease. A delayed claim or an owner
		// paused after claiming cannot start a live call near the lease's expiry.
		owner, stop := context.WithTimeout(call, commitCompareOwnerBound)
		attempt, claimed, err := pair.claim(owner, pool)
		if err == nil && claimed {
			answer, err := pair.compare(owner, pool, client, attempt, now)
			stop()
			return answer, err
		}
		stop()
		if err == nil {
			answer, err = pair.await(call, pool, attempt)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			err = fmt.Errorf("claim the shared commit comparison: %w", err)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			// The lease expired or was replaced. Look for the verdict before
			// trying ownership again. A different writer can have stored it.
			answer, err = readCommitHold(call, pool, repoFull, commit, merge)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
		}
		if cause := context.Cause(call); err != nil && cause != nil {
			return HoldUnknown, fmt.Errorf("wait for the shared commit comparison: %w", cause)
		}
		return answer, err
	}
}

const (
	commitCompareBound      = 40 * time.Second
	commitCompareOwnerBound = 30 * time.Second
	commitCompareLease      = 35 * time.Second
	commitComparePublish    = time.Second
)

var errCommitHoldLeaseLost = errors.New("the shared commit comparison attempt no longer owns its lease")

type commitHoldPair struct {
	repo, commit, merge string
}

// Notifications only wake readers of the attempt. The payload is not evidence.
func commitHoldChannel(attempt int64) string {
	return "dispatch_commit_hold_" + strconv.FormatInt(attempt, 10)
}

func (p commitHoldPair) claim(ctx context.Context, pool *store.Pool) (attempt int64, claimed bool, err error) {
	// An active row read at the start of the statement identifies the exact attempt to
	// wait for. An insert racing an uncommitted claim may see neither row and retry.
	// Reap expired rows on traffic, without a separate worker. Do not reap the active
	// row this statement could replace.
	err = pool.QueryRow(ctx, `
		with active as materialized (
			select attempt from commit_hold_attempts
			where repo = lower($1) and commit_sha = $2 and merge_sha = $3
				and failure is null and expires_at > clock_timestamp()
		), reaped as (
			delete from commit_hold_attempts where attempt in (
				select attempt from commit_hold_attempts
				where expires_at <= statement_timestamp()
					and (failure is not null or (repo, commit_sha, merge_sha) <> (lower($1), $2, $3))
				order by expires_at limit 32 for update skip locked
			)
		), claimed as (
			insert into commit_hold_attempts as a (repo, commit_sha, merge_sha, expires_at)
			select lower($1), $2, $3, clock_timestamp() + $4::bigint * interval '1 millisecond'
			where not exists (select from active)
			on conflict (repo, commit_sha, merge_sha) where failure is null
				do update set attempt = excluded.attempt,
					expires_at = clock_timestamp() + $4::bigint * interval '1 millisecond'
				where a.expires_at <= clock_timestamp()
			returning attempt
		)
		select attempt, true from claimed
		union all select attempt, false from active
	`, p.repo, p.commit, p.merge, commitCompareLease.Milliseconds()).Scan(&attempt, &claimed)
	return attempt, claimed, err
}

func (p commitHoldPair) compare(ctx context.Context, pool *store.Pool, client *githubapp.Client, attempt int64, now time.Time) (HoldAnswer, error) {
	answer, readErr := readCommitHold(ctx, pool, p.repo, p.commit, p.merge)
	holds := answer == Holds
	err := readErr
	if errors.Is(err, pgx.ErrNoRows) {
		err = context.Cause(ctx)
	}
	if errors.Is(readErr, pgx.ErrNoRows) && err == nil {
		if githubrate.CallerOf(ctx) == githubrate.ResultsCaller {
			ctx = githubrate.WithResultsComparison(ctx)
		}
		owner, repo, token, tokenErr := repositoryRead(ctx, client, p.repo)
		err = tokenErr
		if err == nil {
			holds, err = askCommitHolds(ctx, client, token, owner, repo, p.commit, p.merge)
		}
	}
	if cause := context.Cause(ctx); err != nil && cause != nil && !errors.Is(err, cause) {
		err = &gitHubStoppedError{err: err, cause: cause}
	}
	// Publish even when the GitHub deadline ended the owner's call. Both publication
	// statements check the same attempt and its expiry on the database clock.
	publish, stop := context.WithTimeout(context.WithoutCancel(ctx), commitComparePublish)
	defer stop()
	publishErr := p.publish(publish, pool, attempt, holds, now, err)
	if readErr == nil {
		return answer, nil // The answer was already durable; releasing the lease cannot change it.
	}
	if publishErr != nil {
		if errors.Is(publishErr, errCommitHoldLeaseLost) {
			if answer, readErr := readCommitHold(publish, pool, p.repo, p.commit, p.merge); readErr == nil {
				return answer, nil
			}
		}
		return HoldUnknown, fmt.Errorf("publish the shared commit comparison: %w", publishErr)
	}
	if err != nil {
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: answer whether a commit holds a merge", "repo", p.repo, "commit", p.commit, "merge", p.merge, "error", err)
		}
		return HoldUnknown, err
	}
	// A proof from another write path may have won the immutable insert.
	return readCommitHold(publish, pool, p.repo, p.commit, p.merge)
}

func (p commitHoldPair) publish(ctx context.Context, pool *store.Pool, attempt int64, holds bool, now time.Time, failure error) error {
	var updated int64
	var err error
	if failure == nil {
		tag, execErr := pool.Exec(ctx, `
			with lease as materialized (
				select attempt, expires_at from commit_hold_attempts
				where attempt = $1 and failure is null for update
			), owned as (
				delete from commit_hold_attempts a using lease
				where a.attempt = lease.attempt and lease.expires_at > clock_timestamp()
				returning a.repo, a.commit_sha, a.merge_sha
			), saved as (
				insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
				select repo, commit_sha, merge_sha, $2, $3 from owned
				on conflict (repo, commit_sha, merge_sha) do nothing
			)
			select pg_notify($4, '') from owned
		`, attempt, holds, now, commitHoldChannel(attempt))
		updated, err = tag.RowsAffected(), execErr
	} else {
		body, marshalErr := json.Marshal(recordCommitHoldFailure(failure))
		if marshalErr != nil {
			return marshalErr
		}
		tag, execErr := pool.Exec(ctx, `
			with lease as materialized (
				select attempt, expires_at from commit_hold_attempts
				where attempt = $1 and failure is null for update
			), finished as (
				update commit_hold_attempts a
				set failure = $2, expires_at = clock_timestamp() + $3::bigint * interval '1 millisecond'
				from lease where a.attempt = lease.attempt and lease.expires_at > clock_timestamp()
				returning a.attempt
			)
			select pg_notify($4, '') from finished
		`, attempt, body, commitCompareBound.Milliseconds(), commitHoldChannel(attempt))
		updated, err = tag.RowsAffected(), execErr
	}
	if err != nil {
		return err
	}
	if updated == 0 {
		return errCommitHoldLeaseLost
	}
	return nil
}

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

func (p commitHoldPair) await(ctx context.Context, pool *store.Pool, attempt int64) (HoldAnswer, error) {
	conn, err := pool.Listener(ctx)
	if err != nil {
		return HoldUnknown, err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(ctx, commitComparePublish)
		defer stop()
		_ = conn.Close(cleanup)
	}()
	if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{commitHoldChannel(attempt)}.Sanitize()); err != nil {
		return HoldUnknown, err
	}
	for {
		// Subscribe before reading the specific attempt. Its outcome may already
		// be recorded, including when the old owner finished before LISTEN.
		answer, left, err := p.readAttempt(ctx, conn, attempt)
		if left <= 0 || err != nil {
			return answer, err
		}
		lease, stop := context.WithTimeout(ctx, left)
		_, err = conn.WaitForNotification(lease)
		stop()
		if err != nil {
			// The owner may have departed without notifying. Read the durable
			// state even after a wait timeout or a broken listener.
			answer, left, readErr := p.readAttempt(ctx, pool, attempt)
			if left <= 0 || readErr != nil {
				return answer, readErr
			}
			return HoldUnknown, fmt.Errorf("wait for the shared commit comparison: %w", err)
		}
	}
}

func (p commitHoldPair) readAttempt(ctx context.Context, q commitHoldRows, attempt int64) (HoldAnswer, time.Duration, error) {
	var holds *bool
	var body []byte
	var seconds float64
	err := q.QueryRow(ctx, `
		select h.holds, a.failure, coalesce(extract(epoch from a.expires_at - clock_timestamp()), 0)::float8
		from (select 1) as request
		left join commit_holds h on h.repo = lower($1) and h.commit_sha = $2 and h.merge_sha = $3
		left join commit_hold_attempts a on a.attempt = $4
	`, p.repo, p.commit, p.merge, attempt).Scan(&holds, &body, &seconds)
	if err != nil {
		return HoldUnknown, 0, err
	}
	if body != nil {
		var failure commitHoldFailure
		if err := json.Unmarshal(body, &failure); err != nil {
			return HoldUnknown, 0, fmt.Errorf("read the shared commit comparison failure: %w", err)
		}
		return HoldUnknown, 0, &failure
	}
	if holds != nil {
		return holdAnswerOf(*holds), 0, nil
	}
	if seconds <= 0 {
		return HoldUnknown, 0, pgx.ErrNoRows
	}
	return HoldUnknown, time.Duration(seconds * float64(time.Second)), nil
}

// A failure receipt lives only long enough for readers that joined this attempt.
// Keep the error text and the types that callers use to classify a refusal or retry.
type commitHoldFailure struct {
	Text   string
	Tags   uint16                    `json:",omitempty"`
	Limit  *githubapp.RateLimitError `json:",omitempty"`
	Status *githubapp.StatusError    `json:",omitempty"`
}

// Append new tags rather than reordering: different replicas can read a receipt.
var commitHoldFailureTags = [...]error{
	githubapp.ErrCompareNotFound,
	githubapp.ErrRepositoryUnreadable,
	githubapp.ErrNoInstallation,
	githubapp.ErrInstallationSuspended,
	githubapp.ErrNoAppKey,
	githubapp.ErrComparisonBudgetExhausted,
	githubapp.ErrResultsRepairBudgetExhausted,
	ErrTokenMint,
	context.Canceled,
	context.DeadlineExceeded,
}

func recordCommitHoldFailure(err error) commitHoldFailure {
	failure := commitHoldFailure{Text: err.Error()}
	for i, tag := range commitHoldFailureTags {
		if errors.Is(err, tag) {
			failure.Tags |= 1 << i
		}
	}
	if limited, ok := githubapp.AsRateLimit(err); ok {
		value := *limited
		value.Body = githubapp.ShownBody(value.Body)
		failure.Limit = &value
	}
	var status *githubapp.StatusError
	if errors.As(err, &status) {
		value := *status
		value.Body = githubapp.ShownBody(value.Body)
		failure.Status = &value
	}
	return failure
}

func (f *commitHoldFailure) Error() string { return f.Text }

func (f *commitHoldFailure) Is(target error) bool {
	for i, tag := range commitHoldFailureTags {
		if f.Tags&(1<<i) != 0 && target == tag {
			return true
		}
	}
	return false
}

func (f *commitHoldFailure) As(target any) bool {
	switch out := target.(type) {
	case **githubapp.RateLimitError:
		if f.Limit != nil {
			*out = f.Limit
			return true
		}
	case **githubapp.StatusError:
		if f.Status != nil {
			*out = f.Status
			return true
		}
	}
	return false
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
// good: a pair that already has an answer keeps it. The attribution step uses this when it
// proves the repository does not hold commit (firstHoldingDeploy, from deployCommitAbsent).
// A GitHub comparison instead writes in the same statement that checks its lease (publish).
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
