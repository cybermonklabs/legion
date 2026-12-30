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

func (s *Store) RetireStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int, facts []mergebot.StagingPullFact) (retired bool, err error) {
	numbers := make([]int64, len(facts))
	for i, f := range facts {
		numbers[i] = int64(f.Number)
	}
	err = s.pool.InBackground(ctx, store.BackgroundStep{
		Name: "staging-half-retirement", Subject: repo,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			return lockStagingPullRequests(ctx, tx, repo, numbers)
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if retired, err = retireStagingHalfTx(ctx, tx, repo, id, half, facts); err != nil || retired {
				return err
			}
			return tx.Rollback(ctx)
		},
	})
	return retired && err == nil, err
}

func retireStagingHalfTx(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, half []int, facts []mergebot.StagingPullFact) (bool, error) {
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
	members := mergebot.StagingHalfMembers(membersOf(stored), half)
	if !mergebot.StagingHalfObsolete(members, facts) {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `update merge_bot_stagings set consumed_halves=array_append(consumed_halves,$3) where repo=$1 and id=$2 and not $3=any(consumed_halves)`, repo, id, ordinal)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	if err := insertHalfDropsTx(ctx, tx, repo, id, half, mergebot.RetiredStagingHalfDrops(members, facts)); err != nil {
		return false, err
	}
	return true, nil
}

func lockStagingPullRequests(ctx context.Context, tx pgx.Tx, repo string, numbers []int64) error {
	return refs.LockPullRequestHeads(ctx, tx, repo, numbers)
}
