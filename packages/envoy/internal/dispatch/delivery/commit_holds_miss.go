package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrComparisonShareSpent is a results read's missing merge-hold pair that the comparison share
// (ResultsComparisonAllowance) refused. It wraps the share's *AllowanceSpentError: the miss sent
// GitHub nothing and stored nothing.
var ErrComparisonShareSpent = errors.New("the comparison share of 60 GitHub sends an hour across the App is spent")

const (
	commitHoldMissTTL     = 60 * time.Second
	commitHoldMissRenew   = 15 * time.Second
	commitHoldMissMargin  = 5 * time.Second
	commitHoldMissWait    = 200 * time.Millisecond
	commitHoldAttemptKeep = 10 * time.Minute
)

const (
	attemptReadFailed           = "read_failed"
	attemptRepositoryUnreadable = "repository_unreadable"
	attemptPairNotFound         = "pair_not_found"
	attemptPairUnreadable       = "pair_unreadable"
)

const recordAttemptFailure = `
	with expired as (
		delete from commit_hold_attempts where ended_at < clock_timestamp() - make_interval(secs => $7)
	)
	insert into commit_hold_attempts (attempt, repo, commit_sha, merge_sha, kind, cause, ended_at)
	values ($1, lower($2), $3, $4, $5, $6, clock_timestamp())`

// CommitHoldMisses answers the merge-hold pairs a results read finds missing from commit_holds:
// the one read of GitHub a results read may start. The requests that miss one pair at once, in
// one process or in several, make one read of it between them (Answer). Each send of that read
// takes a Permit of the comparison share every process counts against
// (ResultsComparisonAllowance), and its answer is stored for good. Clock is the clock of the
// requests' waits and of the pair's hold, the real one where nil.
type CommitHoldMisses struct {
	Pool   *store.Pool
	GitHub *githubapp.Client
	Permit func(context.Context) error
	Clock  clock.Clock

	outcomeFromToken bool
}

// Answer answers whether commit's history holds merge in repo: the answer commit_holds stores, or
// else GitHub's. Each attempt at GitHub's answer takes the pair's hold in duty_holds under an id of
// its own, and the token pending:<id>. A request that finds no stored answer looks again until the
// GitHub deadline ctx carries (WithGitHubDeadline) or ctx's end:
//
//   - the failure of the attempt it waited on, kept in commit_hold_attempts: it answers that
//     failure, so the requests that waited on one attempt made one send between them, even where
//     another caller has taken the hold over since;
//   - a live hold of a pending attempt: it waits on that attempt, and looks again 200 ms later;
//   - no hold, a lapsed one, or the failure of an attempt it never waited on: it takes the hold
//     with an attempt of its own and reads commit_holds again. Under that hold it reads
//     commit_holds_unread again too: a refusal of the pair stored there and not stale
//     (StoredHoldsUnread), which another read stored after its caller looked, answers as a
//     *HeldRefusalError, sends nothing and releases the hold. Else it asks GitHub
//     (ReadCommitHolds: the compare, and after a compare's 404 one read of the repository).
//
// The attempt's read carries ctx's values, among them its caller kind, its GitHub deadline and its
// access-log line, where each send of the compare also counts as a comparison call
// (accesslog.WithComparisonCalls) and each send of the repository's read as a repository probe
// (accesslog.WithRepositoryProbes). It runs on past its own caller's end, to that deadline, so the
// requests that wait on it still get its answer. An answer is inserted into commit_holds, and the
// hold released. A refused permit, of the compare or of the repository's read, answers
// ErrComparisonShareSpent, stores nothing and releases the hold. GitHub's refusal of the pair (a
// 403, no installation, or the compare's 404 or 422 "No commit found", named as RefusalOf names
// it) is stored in commit_holds_unread as a writer's refusal of the pair is (FactReads.Resolve),
// under ctx's read id or else its access-log line, so a later read names it and sends nothing until
// it is stale (StoredHoldsUnread). Every failure, a refusal included, stores nothing in
// commit_holds: the attempt writes its failure into commit_hold_attempts, deleting there each
// outcome older than ten minutes in the same statement, records failed:<id>:<kind> as the hold's
// token, and lapses the hold.
func (m *CommitHoldMisses) Answer(ctx context.Context, repo, commit, merge string) (HoldAnswer, error) {
	call, done := GitHubCall(ctx)
	answer, err := m.answer(ctx, call, repo, commit, merge)
	return answer, done(err)
}

func (m *CommitHoldMisses) answer(ctx, call context.Context, repo, commit, merge string) (HoldAnswer, error) {
	name := "results-pair:" + strings.ToLower(repo) + ":" + commit + ":" + merge
	var waited uuid.UUID
	for {
		answer, found, err := StoredCommitHolds(call, m.Pool, repo, commit, merge)
		if err != nil || found {
			return answer, err
		}
		token, remaining, err := duty.HoldToken(call, m.Pool, name)
		if err != nil {
			return HoldUnknown, err
		}
		if waited != uuid.Nil {
			failure, err := m.failureOf(call, waited, token)
			if err != nil {
				return HoldUnknown, err
			}
			if failure != nil {
				return HoldUnknown, failure
			}
		}
		if attempt, pending := pendingAttempt(token); pending && remaining > 0 {
			waited = attempt
		} else if owned, answer, err := m.attempt(ctx, call, name, repo, commit, merge); owned || err != nil {
			return answer, err
		}
		if err := m.waits().Sleep(call, commitHoldMissWait); err != nil {
			return HoldUnknown, err
		}
	}
}

func (m *CommitHoldMisses) attempt(ctx, call context.Context, name, repo, commit, merge string) (bool, HoldAnswer, error) {
	attempt := uuid.New()
	hold, err := duty.TryHold(call, m.Pool, name, attempt, duty.HoldOptions{
		TTL: commitHoldMissTTL, Renew: commitHoldMissRenew, Margin: commitHoldMissMargin,
		Token: "pending:" + attempt.String(), Clock: m.waits(),
	})
	if err != nil || hold == nil {
		return false, HoldUnknown, err
	}
	read := make(chan missAnswer, 1)
	go func() { read <- m.read(context.WithoutCancel(ctx), hold, attempt, repo, commit, merge) }()
	select {
	case got := <-read:
		return true, got.answer, got.err
	case <-call.Done():
		return true, HoldUnknown, context.Cause(call)
	}
}

type missAnswer struct {
	answer HoldAnswer
	err    error
}

func (m *CommitHoldMisses) read(ctx context.Context, hold *duty.Hold, attempt uuid.UUID, repo, commit, merge string) missAnswer {
	if refused, err := storedPairRefusal(ctx, m.Pool, MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}); err != nil || refused.Refusal != "" && hold == nil {
		m.ended(ctx, attempt, repo, commit, merge, hold.Release(ctx))
		if err != nil {
			return missAnswer{answer: HoldUnknown, err: err}
		}
		return missAnswer{answer: HoldUnknown, err: &HeldRefusalError{Read: refused}}
	}
	asked := githubapp.WithRESTRequestPermit(accesslog.WithComparisonCalls(ctx), m.Permit)
	answer, err := ReadCommitHolds(asked, m.Pool, m.GitHub, repo, commit, merge, m.waits().Now())
	var spent *AllowanceSpentError
	switch {
	case err == nil:
		m.ended(ctx, attempt, repo, commit, merge, hold.Release(ctx))
	case errors.As(err, &spent):
		m.ended(ctx, attempt, repo, commit, merge, hold.Release(ctx))
		err = fmt.Errorf("%w: %w", ErrComparisonShareSpent, err)
	default:
		kind := attemptKind(err)
		if _, refused := RefusalOf(err); refused {
			refused := WithReadID(ctx, cmp.Or(ReadIDOf(ctx), accesslog.LogID(ctx)))
			fact := MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}
			m.ended(ctx, attempt, repo, commit, merge, errors.Join(storeRefusedFact(refused, m.Pool, fact, err), recordRepositoryRefusal(refused, m.Pool, repo, err)))
		}
		_, recorded := m.Pool.Exec(ctx, recordAttemptFailure, attempt, repo, commit, merge, kind, err.Error(), commitHoldAttemptKeep.Seconds())
		m.ended(ctx, attempt, repo, commit, merge, recorded)
		m.ended(ctx, attempt, repo, commit, merge, hold.SetToken(ctx, "failed:"+attempt.String()+":"+kind))
		m.ended(ctx, attempt, repo, commit, merge, hold.Lapse(ctx))
	}
	return missAnswer{answer: answer, err: err}
}

func (m *CommitHoldMisses) ended(ctx context.Context, attempt uuid.UUID, repo, commit, merge string, err error) {
	if err != nil {
		slog.WarnContext(ctx, "dispatch: end a results read's attempt at a missing comparison",
			"repo", repo, "commit", commit, "merge", merge, "attempt", attempt, "error", err)
	}
}

func (m *CommitHoldMisses) failureOf(ctx context.Context, attempt uuid.UUID, token string) (*attemptFailure, error) {
	if m.outcomeFromToken {
		failed, kind, ok := failedAttempt(token)
		if !ok || failed != attempt {
			return nil, nil
		}
		return &attemptFailure{attempt: attempt, kind: kind, cause: "its hold's token records it failed"}, nil
	}
	failure := &attemptFailure{attempt: attempt}
	err := m.Pool.QueryRow(ctx, `select kind, cause from commit_hold_attempts where attempt = $1`, attempt).Scan(&failure.kind, &failure.cause)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the outcome of the comparison attempt %s: %w", attempt, err)
	}
	return failure, nil
}

func (m *CommitHoldMisses) waits() clock.Clock {
	if m.Clock == nil {
		return clock.Real()
	}
	return m.Clock
}

func pendingAttempt(token string) (uuid.UUID, bool) {
	id, pending := strings.CutPrefix(token, "pending:")
	attempt, err := uuid.Parse(id)
	return attempt, pending && err == nil
}

func failedAttempt(token string) (uuid.UUID, string, bool) {
	id, kind, failed := strings.Cut(strings.TrimPrefix(token, "failed:"), ":")
	attempt, err := uuid.Parse(id)
	return attempt, kind, failed && strings.HasPrefix(token, "failed:") && err == nil
}

func attemptKind(err error) string {
	switch pair, unreadable := pairFailure(err), RepositoryUnreadable(err); {
	case pair && unreadable:
		return attemptPairUnreadable
	case pair:
		return attemptPairNotFound
	case unreadable:
		return attemptRepositoryUnreadable
	}
	return attemptReadFailed
}

// HeldRefusalError is a missing merge-hold pair Answer read no GitHub answer for: under the pair's
// hold it found GitHub's refusal of the pair stored in commit_holds_unread and not stale
// (StoredHoldsUnread), which another read stored after its caller looked, so it answers Read, that
// refusal, and sends nothing.
type HeldRefusalError struct {
	Read EarlierRead
}

func (e *HeldRefusalError) Error() string {
	return fmt.Sprintf("GitHub refused the pair before (%s, by %s): %s", e.Read.Refusal, e.Read.By, e.Read.Cause)
}

type attemptFailure struct {
	attempt     uuid.UUID
	kind, cause string
}

func (e *attemptFailure) Error() string {
	return fmt.Sprintf("the comparison attempt %s this read waited on failed: %s", e.attempt, e.cause)
}

func (e *attemptFailure) Unwrap() []error {
	var causes []error
	if e.kind == attemptPairNotFound || e.kind == attemptPairUnreadable {
		causes = append(causes, githubapp.ErrCompareNotFound)
	}
	if e.kind == attemptRepositoryUnreadable || e.kind == attemptPairUnreadable {
		causes = append(causes, githubapp.ErrRepositoryUnreadable)
	}
	return causes
}
