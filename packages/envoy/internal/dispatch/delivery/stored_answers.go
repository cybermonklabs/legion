package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const headStoredAtQuery = `
	select asked.repo, asked.sha, asked.issue_key, held.stored, held.unattributed
	from unnest($1::text[], $2::text[], $3::text[]) as asked (repo, sha, issue_key)
	cross join lateral (
		select count(*) > 0 as stored,
			coalesce(bool_or(not attribution_complete and issue_key is distinct from asked.issue_key), false) as unattributed
		from (select repo, state, attribution_complete, issue_key from pull_request_heads where head_sha = asked.sha offset 0) head
		where lower(repo) = lower(asked.repo) and state in ('open', 'merged')
	) held`

const headStoredAtWriterRead = storedHeadsWith + headStoredAtQuery

var headStoredAtAnsweredRead = "with recursive " + answeredHeadsRelation(4, headStoredAtAnswers) + "\n" + headStoredAtQuery

const headStoredAtAnswers = `(lower(answer.repo), answer.head_sha) in (
		select lower(asked.repo), asked.sha from unnest($1::text[], $2::text[]) as asked (repo, sha))
	or (lower(answer.repo), answer.number) in (` + headsStoredAtCommit + `)`

const headsStoredAtCommit = `select lower(head.repo), head.number from unnest($1::text[], $2::text[]) as asked (repo, sha)
	cross join lateral (select repo, number from public.pull_request_heads where head_sha = asked.sha offset 0) head
	where lower(head.repo) = lower(asked.repo)`

const branchCommitsQuery = `
	select asked.repo, asked.branch, asked.sha, held.on_branch, held.checked_at
	from unnest($1::text[], $2::text[], $3::text[]) as asked (repo, branch, sha)
	cross join lateral (
		select on_branch, checked_at from branch_commits
		where repo = lower(asked.repo) and branch = asked.branch and sha = asked.sha
	) held`

const commitHoldsQuery = `
	select asked.repo, asked.commit, asked.merge, held.holds
	from unnest($1::text[], $2::text[], $3::text[]) as asked (repo, commit, merge)
	cross join lateral (
		select holds from commit_holds where repo = lower(asked.repo) and commit_sha = asked.commit and merge_sha = asked.merge
	) held`

// StoredHeads is what HeadStoredAt answers of one commit.
type StoredHeads struct {
	Stored, Unattributed bool
}

// HeadsStoredAt is HeadStoredAt of each {repository, commit, issue} of asked in one statement.
func HeadsStoredAt(ctx context.Context, q store.Queryer, asked [][3]string, answers HeadAnswers) (map[[3]string]StoredHeads, error) {
	statement, laid := headStoredAtWriterRead, []any(nil)
	if !answers.empty() {
		statement, laid = headStoredAtAnsweredRead, answers.args()
	}
	return readAsked(ctx, q, statement, asked, laid, func(heads *StoredHeads) []any { return []any{&heads.Stored, &heads.Unattributed} })
}

func readBranchCommits(ctx context.Context, q store.Queryer, asked [][3]string) (map[[3]string]BranchCommit, error) {
	return readAsked(ctx, q, branchCommitsQuery, asked, nil, func(held *BranchCommit) []any { return []any{&held.OnBranch, &held.CheckedAt} })
}

// StandingBranchCommit is an answer that ObserveCommitOnBranch gives with no call to GitHub.
type StandingBranchCommit struct {
	Answer BranchAnswer
	Stored StoredBranchObservation
}

// StandingBranchCommits reads, of each {repository, branch, commit} of asked, the stored answer
// that stands at now. It leaves out a commit with none, and one that answers hold the merge of.
func StandingBranchCommits(ctx context.Context, q store.Queryer, asked [][3]string, answers HeadAnswers, now time.Time) (map[[3]string]StandingBranchCommit, error) {
	held, err := readBranchCommits(ctx, q, asked)
	if err != nil {
		return nil, fmt.Errorf("read whether %d commits are on their branches: %w", len(asked), err)
	}
	standing := make(map[[3]string]StandingBranchCommit, len(held))
	for key, row := range held {
		if row.stands(now) && !mergeLearnedOnBranch(answers, key[0], key[1], key[2]) {
			answer := branchAnswerOf(row.OnBranch)
			standing[key] = StandingBranchCommit{Answer: answer, Stored: StoredBranchObservation{branch: key[1], answer: answer, reused: true}}
		}
	}
	return standing, nil
}

// StoredHolds reads the stored answer of CommitHolds for each {repository, commit, merge} of asked.
// A pair with none is left out.
func StoredHolds(ctx context.Context, q store.Queryer, asked [][3]string) (map[[3]string]HoldAnswer, error) {
	held, err := readAsked(ctx, q, commitHoldsQuery, asked, nil, func(holds *bool) []any { return []any{holds} })
	if err != nil {
		return nil, err
	}
	stored := make(map[[3]string]HoldAnswer, len(held))
	for key, holds := range held {
		stored[key] = holdAnswerOf(holds)
	}
	return stored, nil
}

// readAsked runs statement, whose $1, $2 and $3 are the columns of asked and whose first three
// columns name the row of asked that each answer is of.
func readAsked[T any](ctx context.Context, q store.Queryer, statement string, asked [][3]string, more []any, into func(*T) []any) (map[[3]string]T, error) {
	var columns [3][]string
	for _, row := range asked {
		for index, value := range row {
			columns[index] = append(columns[index], value)
		}
	}
	rows, err := q.Query(ctx, statement, append([]any{columns[0], columns[1], columns[2]}, more...)...)
	if err != nil {
		return nil, err
	}
	answered := make(map[[3]string]T, len(asked))
	var key [3]string
	var row T
	_, err = pgx.ForEachRow(rows, append([]any{&key[0], &key[1], &key[2]}, into(&row)...), func() error {
		answered[key] = row
		return nil
	})
	return answered, err
}
