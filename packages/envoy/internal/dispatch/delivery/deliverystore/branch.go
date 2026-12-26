package deliverystore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var readBranchCommitStatement = store.NewStatement("delivery.readBranchCommit", `
	select on_branch, checked_at from branch_commits
	where repo = lower($1) and branch = $2 and sha = $3`, store.Read)
var writeBranchCommitStatement = store.NewStatement("delivery.writeBranchCommit", `
	insert into branch_commits (repo, branch, sha, on_branch, checked_at)
	values (lower($1), $2, $3, $4, $5)
	on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
	where not branch_commits.on_branch or excluded.on_branch`, store.Write)
var readCommitHoldsStatement = store.NewStatement("delivery.readCommitHolds", `
	select holds from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3`, store.Read)
var writeCommitHoldsStatement = store.NewStatement("delivery.writeCommitHolds", `
	insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
	values (lower($1), $2, $3, $4, $5)
	on conflict (repo, commit_sha, merge_sha) do nothing`, store.Write)
var recordCommitPullAnsweredStatement = store.NewStatement("delivery.recordCommitPullAnswered", `
	insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $2, $3, true)
	on conflict (repo, sha) do update
		set not_before = case
			when $4 and commit_pull_reads.not_before > $5 then excluded.not_before
			else greatest(commit_pull_reads.not_before, excluded.not_before)
		end, answered = true`, store.Write)
var sweepCommitPullAnswersStatement = store.NewStatement("delivery.sweepCommitPullAnswers", `
	delete from commit_pull_reads where (repo, sha) in (
		select repo, sha from commit_pull_reads where not_before <= $1 for update skip locked
	)`, store.Write)
var heldCommitPullReadsStatement = store.NewStatement("delivery.heldCommitPullReads", `
	select exists (select 1 from commit_pull_reads where sha = $2 and lower(repo) = lower($1))`, store.Read)
var endCommitPullReadsStatement = store.NewStatement("delivery.endCommitPullReads", `
	delete from commit_pull_reads where sha = $2 and lower(repo) = lower($1)`, store.Write)
var answeredCommitPullsStatement = store.NewStatement("delivery.answeredCommitPulls", `
	select repo, sha, not_before from commit_pull_reads where answered and not_before > $1 and sha = any($2::text[])`, store.Read)

// ReadBranchCommit reads a persisted branch-membership answer.
func ReadBranchCommit(ctx context.Context, db any, repoFull, branch, sha string) (deliverydata.BranchCommit, bool, error) {
	type result struct {
		answer deliverydata.BranchCommit
		found  bool
	}
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (result, error) {
		var answer deliverydata.BranchCommit
		err := readBranchCommitStatement.QueryRow(ctx, tx, repoFull, branch, sha).Scan(&answer.OnBranch, &answer.CheckedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return result{}, nil
		}
		return result{answer: answer, found: err == nil}, err
	})
	if err != nil {
		return deliverydata.BranchCommit{}, false, fmt.Errorf("read whether %s@%s is on %s: %w", repoFull, sha, branch, err)
	}
	return read.answer, read.found, nil
}

// WriteBranchCommit preserves an affirmative branch-membership answer permanently.
func WriteBranchCommit(ctx context.Context, db any, repoFull, branch, sha string, onBranch bool, now time.Time) error {
	err := Do(ctx, db, func(tx pgx.Tx) error {
		_, err := writeBranchCommitStatement.Exec(ctx, tx, repoFull, branch, sha, onBranch, now)
		return err
	})
	if err != nil {
		return fmt.Errorf("record whether %s@%s is on %s: %w", repoFull, sha, branch, err)
	}
	return nil
}

// ReadCommitHolds reads a cached immutable commit-containment answer.
func ReadCommitHolds(ctx context.Context, db any, repo, commit, merge string) (bool, bool, error) {
	type result struct{ holds, found bool }
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (result, error) {
		var holds bool
		err := readCommitHoldsStatement.QueryRow(ctx, tx, repo, commit, merge).Scan(&holds)
		if errors.Is(err, pgx.ErrNoRows) {
			return result{}, nil
		}
		return result{holds: holds, found: err == nil}, err
	})
	return read.holds, read.found, err
}

// WriteCommitHolds records an immutable commit-containment answer in a detached transaction.
func WriteCommitHolds(ctx context.Context, pool *store.Pool, repo, commit, merge string, holds bool, now time.Time) error {
	return Do(store.WithoutAttempt(ctx), pool, func(tx pgx.Tx) error {
		_, err := writeCommitHoldsStatement.Exec(ctx, tx, repo, commit, merge, holds, now)
		return err
	})
}

// RecordCommitPullAnswered records discovery separately from the caller's write attempt.
func RecordCommitPullAnswered(ctx context.Context, pool *store.Pool, repo, sha string, notBefore, now time.Time, renamed bool, settledFor time.Duration) error {
	if err := Do(store.WithoutAttempt(ctx), pool, func(tx pgx.Tx) error {
		_, err := recordCommitPullAnsweredStatement.Exec(ctx, tx, repo, sha, notBefore, renamed, now.Add(settledFor))
		return err
	}); err != nil {
		return fmt.Errorf("record the answered read of %s at %s: %w", repo, sha, err)
	}
	if err := Do(store.WithoutAttempt(ctx), pool, func(tx pgx.Tx) error {
		_, err := sweepCommitPullAnswersStatement.Exec(ctx, tx, now)
		return err
	}); err != nil {
		return fmt.Errorf("sweep the expired answered reads: %w", err)
	}
	return nil
}

// EndCommitPullReads ends existing discovery holds before any owner lock is taken.
func EndCommitPullReads(ctx context.Context, tx pgx.Tx, repo, sha string) error {
	var held bool
	if err := heldCommitPullReadsStatement.QueryRow(ctx, tx, repo, sha).Scan(&held); err != nil {
		return fmt.Errorf("read the holds of %s at %s: %w", repo, sha, err)
	}
	if !held {
		return nil
	}
	if _, err := endCommitPullReadsStatement.Exec(ctx, tx, repo, sha); err != nil {
		return fmt.Errorf("end the holds of %s at %s: %w", repo, sha, err)
	}
	return nil
}

// AnsweredCommitPulls returns the earliest unexpired answer across repository spellings.
func AnsweredCommitPulls(ctx context.Context, db any, shas []string, now time.Time, settledFor time.Duration) (map[[2]string]bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (map[[2]string]bool, error) {
		rows, err := answeredCommitPullsStatement.Query(ctx, tx, now, shas)
		if err != nil {
			return nil, fmt.Errorf("read the answered reads of %d commits: %w", len(shas), err)
		}
		type answer struct {
			repo, sha string
			until     time.Time
		}
		answers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (answer, error) {
			var answer answer
			err := row.Scan(&answer.repo, &answer.sha, &answer.until)
			return answer, err
		})
		if err != nil {
			return nil, fmt.Errorf("read the answered reads of %d commits: %w", len(shas), err)
		}
		earliest := map[[2]string]time.Time{}
		for _, answer := range answers {
			pair := [2]string{strings.ToLower(answer.repo), answer.sha}
			if first, found := earliest[pair]; !found || answer.until.Before(first) {
				earliest[pair] = answer.until
			}
		}
		answered := make(map[[2]string]bool, len(earliest))
		for pair, until := range earliest {
			answered[pair] = until.After(now.Add(settledFor))
		}
		return answered, nil
	})
}
