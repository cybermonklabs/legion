package mergebotstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const pendingHalvesQuery = `select s.id,h.ordinality::int,h.members,s.members,s.ended_at
 from merge_bot_stagings s
 cross join lateral jsonb_array_elements(case when jsonb_typeof(s.halves)='array' then s.halves else '[]'::jsonb end) with ordinality h(members,ordinality)
 where s.repo=$1 and s.ended_at is not null and s.verdict='splits'
 and cardinality(s.consumed_halves)<case when jsonb_typeof(s.halves)='array' then jsonb_array_length(s.halves) else 0 end
 and not h.ordinality::int=any(s.consumed_halves)
 and ($2::timestamptz is null or (s.ended_at,s.id,h.ordinality)>($2::timestamptz,$3::uuid,$4::bigint))
 order by s.ended_at,s.id,h.ordinality limit $5`

type pendingHalf struct {
	id         uuid.UUID
	ordinal    int
	numbers    []int
	candidates []mergebot.Member
	at         time.Time
}

func (s *Store) NextHalf(ctx context.Context, repo string, inspect mergebot.StagingPullReader) (mergebot.Staging, []int, bool, error) {
	return s.nextHalfPage(ctx, repo, inspect, mergebot.StagingTransitionsPerStep, false)
}

// stagingEvidenceNumbersQuery is the number of each member of every in-flight staging of $1 and
// of every pending half of its ended splits, through the same pending-halves predicate as
// pendingHalvesQuery.
const stagingEvidenceNumbersQuery = `select distinct n from (
 select (m->>'number')::int as n from merge_bot_stagings s
 cross join lateral jsonb_array_elements(case when jsonb_typeof(s.members)='array' then s.members else '[]'::jsonb end) m
 where s.repo=$1 and s.ended_at is null
 union all
 select x::int from merge_bot_stagings s
 cross join lateral jsonb_array_elements(case when jsonb_typeof(s.halves)='array' then s.halves else '[]'::jsonb end) with ordinality h(members,ordinality)
 cross join lateral jsonb_array_elements_text(h.members) x
 where s.repo=$1 and s.ended_at is not null and s.verdict='splits'
 and cardinality(s.consumed_halves)<case when jsonb_typeof(s.halves)='array' then jsonb_array_length(s.halves) else 0 end
 and not h.ordinality::int=any(s.consumed_halves)
) e order by n`

// StagingEvidenceNumbers is the number of each member of every in-flight staging of repo and of
// every pending (unconsumed) half of its splits, in order: the pull requests whose window evidence
// a group keeps (mergebot.Input.EvidenceFor). A half is part of a staging that was in flight until
// its split, so a half consumed with a group recorded before the split finds its evidence.
func (s *Store) StagingEvidenceNumbers(ctx context.Context, repo string) ([]int, error) {
	rows, err := s.pool.Query(ctx, stagingEvidenceNumbersQuery, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

func (s *Store) nextHalfPage(ctx context.Context, repo string, inspect mergebot.StagingPullReader, remaining int, wrapped bool) (mergebot.Staging, []int, bool, error) {
	if remaining <= 0 {
		return mergebot.Staging{}, nil, false, mergebot.ErrStagingHalfSelectionBudget
	}
	group, found, err := s.LastGroup(ctx, repo)
	if err != nil || !found {
		return mergebot.Staging{}, nil, false, err
	}
	cursor, err := s.readHalfCursor(ctx, repo)
	if err != nil {
		return mergebot.Staging{}, nil, false, err
	}
	initial := cursor
	load := func() ([]pendingHalf, error) {
		rows, err := s.pool.Query(ctx, pendingHalvesQuery, repo, cursor.at, cursor.id, cursor.ordinal, remaining+1)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingHalf, error) {
			var p pendingHalf
			var members []memberRow
			if err := row.Scan(&p.id, &p.ordinal, &p.numbers, &members, &p.at); err != nil {
				return p, err
			}
			p.candidates = mergebot.StagingHalfMembers(membersOf(members), p.numbers)
			return p, nil
		})
	}
	pending, err := load()
	if err != nil {
		return mergebot.Staging{}, nil, false, err
	}
	if len(pending) == 0 && cursor.at != nil && !wrapped {
		if err := s.saveHalfCursor(ctx, repo, initial, halfCursor{}); err != nil {
			return mergebot.Staging{}, nil, false, err
		}
		cursor = halfCursor{}
		initial = cursor
		wrapped = true
		pending, err = load()
		if err != nil {
			return mergebot.Staging{}, nil, false, err
		}
	}
	progress := false
	for i, p := range pending {
		if i >= remaining {
			break
		}
		next := halfCursor{at: &p.at, id: &p.id, ordinal: &p.ordinal}
		// A member whose read fails has no fact: it is unknown, so the half is not obsolete, and the
		// facts read of the other members still stand.
		facts := make([]mergebot.StagingPullFact, 0, len(p.candidates))
		for _, member := range p.candidates {
			var fact mergebot.StagingPullFact
			var readErr error
			if inspect != nil {
				fact, readErr = inspect(ctx, member.Number)
			} else {
				fact, readErr = s.RecordedStagingPull(ctx, repo, member.Number)
			}
			if readErr != nil {
				continue
			}
			facts = append(facts, fact)
		}
		if mergebot.StagingHalfObsolete(p.candidates, facts) {
			changed, err := s.RetireStagingHalf(ctx, repo, p.id, p.numbers, facts)
			if err != nil {
				return mergebot.Staging{}, nil, false, err
			}
			progress = progress || changed
			cursor = next
			continue
		}
		selected, err := mergebot.ReadStagingSelection(ctx, s, repo, p.candidates, group)
		if err != nil {
			return mergebot.Staging{}, nil, false, err
		}
		if !selected.Matched {
			cursor = next
			continue
		}
		if len(selected.Members) == 0 {
			if selected.CoolingDown {
				cursor = next
				continue
			}
			changed, err := s.ConsumeStagingHalf(ctx, repo, p.id, p.numbers, mergebot.OpenStagingDrops(selected.Drops, facts))
			if err != nil {
				return mergebot.Staging{}, nil, false, err
			}
			progress = progress || changed
			cursor = next
			continue
		}
		current, found, err := s.oneStaging(ctx, `where s.repo=$1 and s.id=$2`, repo, p.id)
		if err != nil {
			return mergebot.Staging{}, nil, false, err
		}
		if !found || slices.Contains(current.staging.ConsumedHalves, p.ordinal) {
			cursor = next
			continue
		}
		if err := s.saveHalfCursor(ctx, repo, initial, next); err != nil {
			return mergebot.Staging{}, nil, false, err
		}
		return current.staging, p.numbers, true, nil
	}
	if err := s.saveHalfCursor(ctx, repo, initial, cursor); err != nil {
		return mergebot.Staging{}, nil, false, err
	}
	if len(pending) > remaining && progress {
		return mergebot.Staging{}, nil, false, mergebot.ErrStagingHalfSelectionBudget
	}
	if len(pending) > 0 && len(pending) <= remaining && initial.at != nil && !wrapped {
		if err := s.saveHalfCursor(ctx, repo, cursor, halfCursor{}); err != nil {
			return mergebot.Staging{}, nil, false, err
		}
		return s.nextHalfPage(ctx, repo, inspect, remaining-len(pending), true)
	}
	return mergebot.Staging{}, nil, false, nil
}

// ConsumeStagingHalf retires an impossible matching half even when no fallback
// staging can start. The immutable half and unconsumed state are checked in SQL. In the same
// transaction it records drops, each a member the half's selection or a read of its head left
// out, as departures of the split (insertHalfDropsTx). It holds the parent's row from its
// transaction's start (stagingRowHold).
func (s *Store) ConsumeStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int, drops []mergebot.StagingDrop) (bool, error) {
	return s.runStaging(ctx, stagingRowHold(repo, id), func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `with chosen as (
 select h.ordinality::int as n from merge_bot_stagings parent
 cross join lateral jsonb_array_elements(case when jsonb_typeof(parent.halves)='array' then parent.halves else '[]'::jsonb end) with ordinality h(members,ordinality)
 where parent.repo=$1 and parent.id=$2 and parent.verdict='splits' and parent.ended_at is not null and h.members=$3::jsonb)
 update merge_bot_stagings s set consumed_halves=array_append(s.consumed_halves,chosen.n) from chosen
 where s.repo=$1 and s.id=$2 and s.verdict='splits' and not chosen.n=any(s.consumed_halves)`, repo, id, half)
		if err != nil || tag.RowsAffected() != 1 {
			return false, err
		}
		if err := insertHalfDropsTx(ctx, tx, repo, id, half, drops); err != nil {
			return false, err
		}
		return true, nil
	})
}

// insertHalfDropsTx records, in its caller's transaction, each of drops as a departure of split,
// the staging of repo whose half its member left (mergebot.StagingDrop.Left), so the next staging
// step tells its issue (R8). A drop whose member is not of half is refused. A member that already
// departed from split keeps its first departure. Each insert is a try (store.TryWrite), as
// RecordLandingDeparture's is: a writer of an earlier build inserts a departure without the
// staging key, so one it has not committed is waited for outside the transaction, which the
// caller's RunHolding rolls back and runs again.
func insertHalfDropsTx(ctx context.Context, tx pgx.Tx, repo string, split uuid.UUID, half []int, drops []mergebot.StagingDrop) error {
	for _, d := range drops {
		if !slices.Contains(half, d.Member.Number) {
			return fmt.Errorf("drop of #%d is not of the half %v of split %s", d.Member.Number, half, split)
		}
		l := d.Left(repo, split)
		if _, err := store.TryWrite(ctx, tx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,log) values($1,$2,$3,$4,$5,$6,$7,$8,$9)
			on conflict do nothing`, l.Repo, l.Staging, l.Number, l.Head, l.IssueKey, l.Reason, l.Run, l.Test, l.Log); err != nil {
			return err
		}
	}
	return nil
}

// SettleStageEraHalves consumes, with the reason stage_era, every unconsumed half of each ended
// split of repo that land did not start. Land lands only a staging it started itself, and such a
// half was cut at another mode's group size, so land starts no staging from it: its members go back
// to the group as ordinary candidates. It cancels nothing. It holds the repository's staging key
// and those rows from before its transaction begins, so it waits for no start inside it, and each
// row's update computes the ordinals from the row it holds.
func (s *Store) SettleStageEraHalves(ctx context.Context, repo string) error {
	const stageEra = `s.repo=$1 and s.ended_at is not null and s.verdict='splits' and s.started_mode is distinct from 'land'
 and cardinality(s.consumed_halves)<case when jsonb_typeof(s.halves)='array' then jsonb_array_length(s.halves) else 0 end`
	const rows = `select 1 from merge_bot_stagings s where ` + stageEra + ` for update`
	hold := store.HoldKeys(StagingKey(repo)).AwaitingRows(rows, rows+` nowait`, repo)
	_, err := s.runStaging(ctx, hold, func(tx pgx.Tx) (bool, error) {
		_, err := tx.Exec(ctx, `update merge_bot_stagings s set
 consumed_halves=s.consumed_halves||array(select o from generate_series(1,jsonb_array_length(s.halves)) o where not o=any(s.consumed_halves) order by o),
 consumed_half_reasons=s.consumed_half_reasons||(select jsonb_object_agg(o::text,'stage_era'::text) from generate_series(1,jsonb_array_length(s.halves)) o where not o=any(s.consumed_halves))
 where `+stageEra, repo)
		return err == nil, err
	})
	return err
}

// Starting a child and consuming its source commit together, so another pod
// cannot start the same half after this child's result ends. The half's drops are departures of
// the split, recorded in the same transaction (insertHalfDropsTx).
func consumeStartedHalfTx(ctx context.Context, tx pgx.Tx, staging mergebot.Staging, drops []mergebot.StagingDrop) (bool, error) {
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
			if err != nil || tag.RowsAffected() != 1 {
				return false, err
			}
			return true, insertHalfDropsTx(ctx, tx, staging.Repo, staging.HalfOf, half, drops)
		}
	}
	return false, errors.New("staging members do not belong to a source half")
}
