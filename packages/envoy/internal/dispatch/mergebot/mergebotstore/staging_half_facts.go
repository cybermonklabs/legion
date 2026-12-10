package mergebotstore

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
func (s *Store) RetireStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int, facts []mergebot.StagingPullFact) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	numbers := make([]int64, len(facts))
	for i, f := range facts {
		numbers[i] = int64(f.Number)
	}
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
	err = tx.QueryRow(ctx, `select halves,consumed_halves,members from merge_bot_stagings where repo=$1 and id=$2 and verdict='splits' and ended_at is not null for update`, repo, id).Scan(&halves, &consumed, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ordinal := 0
	for i, numbers := range halves {
		if slices.Equal(numbers, half) {
			ordinal = i + 1
			break
		}
	}
	if ordinal == 0 || slices.Contains(consumed, ordinal) {
		return false, nil
	}
	members := make([]mergebot.Member, len(stored))
	for i, m := range stored {
		members[i] = mergebot.Member{Number: m.Number, Head: m.Head, Lower: m.Lower, Rank: m.Rank.rank()}
	}
	if !mergebot.StagingHalfObsolete(mergebot.StagingHalfMembers(members, half), facts) {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `update merge_bot_stagings set consumed_halves=array_append(consumed_halves,$3) where repo=$1 and id=$2 and not $3=any(consumed_halves)`, repo, id, ordinal)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
