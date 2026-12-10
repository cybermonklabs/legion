package mergebotstore

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const pendingHalvesQuery = `select s.id,h.ordinality::int,h.members,s.members
 from merge_bot_stagings s
 cross join lateral jsonb_array_elements(case when jsonb_typeof(s.halves)='array' then s.halves else '[]'::jsonb end) with ordinality h(members,ordinality)
 where s.repo=$1 and s.ended_at is not null and s.verdict='splits'
 and cardinality(s.consumed_halves)<case when jsonb_typeof(s.halves)='array' then jsonb_array_length(s.halves) else 0 end
 and not h.ordinality::int=any(s.consumed_halves)
 order by s.ended_at,s.id,h.ordinality`

type pendingHalf struct {
	id         uuid.UUID
	ordinal    int
	numbers    []int
	candidates []mergebot.Member
}

func (s *Store) NextHalf(ctx context.Context, repo string) (mergebot.Staging, []int, bool, error) {
	rows, err := s.pool.Query(ctx, pendingHalvesQuery, repo)
	if err != nil {
		return mergebot.Staging{}, nil, false, err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingHalf, error) {
		var p pendingHalf
		var members []memberRow
		if err := row.Scan(&p.id, &p.ordinal, &p.numbers, &members); err != nil {
			return p, err
		}
		all := make([]mergebot.Member, len(members))
		for i, m := range members {
			all[i] = mergebot.Member{Number: m.Number, Head: m.Head, Lower: m.Lower, Rank: m.Rank.rank()}
		}
		p.candidates = mergebot.StagingHalfMembers(all, p.numbers)
		return p, nil
	})
	if err != nil || len(pending) == 0 {
		return mergebot.Staging{}, nil, false, err
	}
	group, found, err := s.LastGroup(ctx, repo)
	if err != nil || !found {
		return mergebot.Staging{}, nil, false, err
	}
	steps := 0
	for _, p := range pending {
		if steps >= mergebot.StagingTransitionsPerStep {
			return mergebot.Staging{}, nil, false, mergebot.ErrStagingHalfSelectionBudget
		}
		selected, err := mergebot.ReadStagingSelection(ctx, s, repo, p.candidates, group)
		if err != nil {
			return mergebot.Staging{}, nil, false, err
		}
		if !selected.Matched {
			continue
		}
		steps++
		if len(selected.Members) == 0 {
			if _, err := s.ConsumeStagingHalf(ctx, repo, p.id, p.numbers); err != nil {
				return mergebot.Staging{}, nil, false, err
			}
			continue
		}
		current, err := s.stagings(ctx, `where s.repo=$1 and s.id=$2`, repo, p.id)
		if err != nil {
			return mergebot.Staging{}, nil, false, err
		}
		if len(current) == 0 || slices.Contains(current[0].staging.ConsumedHalves, p.ordinal) {
			continue
		}
		return current[0].staging, p.numbers, true, nil
	}
	return mergebot.Staging{}, nil, false, nil
}

// ConsumeStagingHalf retires an impossible matching half even when no fallback
// staging can start. The immutable half and unconsumed state are checked in SQL.
func (s *Store) ConsumeStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int) (bool, error) {
	tag, err := s.pool.Exec(ctx, `with chosen as (
 select h.ordinality::int as n from merge_bot_stagings parent
 cross join lateral jsonb_array_elements(case when jsonb_typeof(parent.halves)='array' then parent.halves else '[]'::jsonb end) with ordinality h(members,ordinality)
 where parent.repo=$1 and parent.id=$2 and parent.verdict='splits' and parent.ended_at is not null and h.members=$3::jsonb)
 update merge_bot_stagings s set consumed_halves=array_append(s.consumed_halves,chosen.n) from chosen
 where s.repo=$1 and s.id=$2 and s.verdict='splits' and not chosen.n=any(s.consumed_halves)`, repo, id, half)
	return tag.RowsAffected() == 1, err
}

// Starting a child and consuming its source commit together, so another pod
// cannot start the same half after this child's result ends.
func consumeStartedHalfTx(ctx context.Context, tx pgx.Tx, staging mergebot.Staging) (bool, error) {
	var halves [][]int
	var consumed []int
	var members []memberRow
	err := tx.QueryRow(ctx, `select halves,consumed_halves,members from merge_bot_stagings where repo=$1 and id=$2 and verdict='splits' and ended_at is not null for update`, staging.Repo, staging.HalfOf).Scan(&halves, &consumed, &members)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, m := range staging.Members {
		if !slices.ContainsFunc(members, func(source memberRow) bool { return source.Number == m.Number && source.Head == m.Head }) {
			return false, errors.New("staging heads do not match their source split")
		}
	}
	for i, half := range halves {
		if !slices.ContainsFunc(staging.Members, func(m mergebot.Member) bool { return !slices.Contains(half, m.Number) }) {
			if slices.Contains(consumed, i+1) {
				return false, nil
			}
			tag, err := tx.Exec(ctx, `update merge_bot_stagings set consumed_halves=array_append(consumed_halves,$3) where repo=$1 and id=$2 and not $3=any(consumed_halves)`, staging.Repo, staging.HalfOf, i+1)
			return tag.RowsAffected() == 1, err
		}
	}
	return false, errors.New("staging members do not belong to a source half")
}
