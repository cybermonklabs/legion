package mergebotstore

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecordedStagingPull uses only a head read since the last recorded change.
// Unknown/unread rows preserve their version, but need a fresh bot read.
func (s *Store) RecordedStagingPull(ctx context.Context, repo string, number int) (mergebot.StagingPullFact, error) {
	fact := mergebot.StagingPullFact{Number: number}
	var state string
	var checked bool
	err := s.pool.QueryRow(ctx, `select head_sha,state,checked_at is not null,xmin::text from pull_request_heads where repo=$1 and number=$2`, repo, number).Scan(&fact.State.Head, &state, &checked, &fact.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return fact, nil
	}
	if err != nil {
		return fact, err
	}
	fact.State.Closed = state == "closed" || state == "merged"
	fact.State.Merged = state == "merged"
	fact.Known = checked && (fact.State.Closed || fact.State.Head != "") && (state == "open" || state == "closed" || state == "merged")
	return fact, nil
}

// RetireStagingHalf fences the observation, including a missing head row, with
// the same publication locks as delivery. No network call occurs in this transaction.
// It holds those locks, in their key order, and then the repository's staging key before its
// transaction begins, and waits there for each member's head row and the parent's row, which a
// one-statement head stamp or an earlier build's writer can hold without either key.
func (s *Store) RetireStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int, facts []mergebot.StagingPullFact) (bool, error) {
	numbers := make([]int64, len(facts))
	for i, f := range facts {
		numbers[i] = int64(f.Number)
	}
	rows, err := s.pool.Query(ctx, headLinkReadsInKeyOrder, repo, numbers)
	if err != nil {
		return false, err
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return false, err
	}
	keys := make([]store.AdvisoryKey, len(ordered))
	heads := make([][]any, len(ordered))
	for i, number := range ordered {
		keys[i] = refs.PullRequestHeadKey(repo, number)
		heads[i] = []any{repo, number}
	}
	hold := []store.HoldStep{
		store.HoldKeys(keys...),
		store.HoldKeys(StagingKey(repo)).
			AwaitingEachRow(headRowWait, heads, headRowsTake, repo, numbers).
			AwaitingRows(stagingRowWait, stagingRowTake, repo, id),
	}
	var retired bool
	err = s.pool.RunHolding(ctx, pgx.TxOptions{}, hold, func(tx pgx.Tx) error {
		var err error
		if retired, err = retireStagingHalfIn(ctx, tx, repo, id, half, numbers, facts); err != nil || retired {
			return err
		}
		return tx.Rollback(ctx)
	})
	return retired && err == nil, err
}

// headLinkReadsInKeyOrder is the distinct pull request numbers $2 of the repository $1 in the order
// refs.PullRequestHeadsLock takes their head link read locks.
const headLinkReadsInKeyOrder = `select number from (select distinct number from unnest($2::bigint[]) as pr(number)) n
 order by ` + refs.PullRequestHeadLockKey

// headRowWait waits for one member's head row, and headRowsTake takes every member's NOWAIT.
const (
	headRowWait  = `select 1 from pull_request_heads where repo=$1 and number=$2 for share`
	headRowsTake = `select 1 from pull_request_heads where repo=$1 and number=any($2::bigint[]) for share nowait`
)

// retireStagingHalfIn is RetireStagingHalf's transaction, which holds the members' head link read
// locks and head rows and the parent's row from its start.
func retireStagingHalfIn(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, half []int, numbers []int64, facts []mergebot.StagingPullFact) (bool, error) {
	if _, err := tx.Exec(ctx, refs.PullRequestHeadsLock, repo, numbers); err != nil {
		return false, err
	}
	for _, f := range facts {
		var version string
		err := tx.QueryRow(ctx, `select xmin::text from pull_request_heads where repo=$1 and number=$2 for share`, repo, f.Number).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			version = ""
		} else if err != nil {
			return false, err
		}
		if version != f.Version {
			return false, nil
		}
	}
	var halves [][]int
	var consumed []int
	var stored []memberRow
	err := tx.QueryRow(ctx, `select halves,consumed_halves,members from merge_bot_stagings where repo=$1 and id=$2 and verdict='splits' and ended_at is not null for update`, repo, id).Scan(&halves, &consumed, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ordinal := slices.IndexFunc(halves, func(numbers []int) bool { return slices.Equal(numbers, half) }) + 1
	if ordinal == 0 || slices.Contains(consumed, ordinal) {
		return false, nil
	}
	if !mergebot.StagingHalfObsolete(mergebot.StagingHalfMembers(membersOf(stored), half), facts) {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `update merge_bot_stagings set consumed_halves=array_append(consumed_halves,$3) where repo=$1 and id=$2 and not $3=any(consumed_halves)`, repo, id, ordinal)
	return err == nil && tag.RowsAffected() == 1, err
}
