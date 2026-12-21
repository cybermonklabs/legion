package mergebotstore

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// This is a deadline derived only from the database ending and a capped level.
const stagingCooldownUntil = `(s.ended_at+case when s.cooldown_count<=1 then interval '30 minutes' when s.cooldown_count=2 then interval '1 hour' when s.cooldown_count=3 then interval '2 hours' else interval '4 hours' end)`
const stagingCooldownMatch = ` from merge_bot_stagings s where s.repo=$1 and s.ended_at is not null
 and jsonb_path_query_array(s.members,'$[*].number')=to_jsonb($2::int[])
 and jsonb_path_query_array(s.members,'$[*].head')=to_jsonb($3::text[])`
const stagingCooldownSelect = `select s.verdict,s.cooldown_count,` + stagingCooldownUntil + `,` + stagingCooldownUntil + `>now()`
const stagingCooldownOrder = ` order by s.ended_at desc,s.id desc limit 1`
const stagingCooldownQuery = stagingCooldownSelect + stagingCooldownMatch + stagingCooldownOrder
const stagingUnitCooldownQuery = stagingCooldownSelect + stagingCooldownMatch + ` and s.unit_count=1` + stagingCooldownOrder

func readStagingCooldown(ctx context.Context, q stagingQuerier, repo string, members []mergebot.Member, unitOnly bool) (mergebot.StagingCooldown, error) {
	numbers, heads := stagingHeadKeys(members)
	query := stagingCooldownQuery
	if unitOnly {
		query = stagingUnitCooldownQuery
	}
	rows, err := q.Query(ctx, query, repo, numbers, heads)
	if err != nil {
		return mergebot.StagingCooldown{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return mergebot.StagingCooldown{}, rows.Err()
	}
	var verdict mergebot.StagingVerdict
	var count int
	var cooldown mergebot.StagingCooldown
	if err := rows.Scan(&verdict, &count, &cooldown.Until, &cooldown.Active); err != nil {
		return cooldown, err
	}
	// A landing without selection defers only the whole group, not a unit in another group.
	if !hasStagingCooldown(verdict, count) || unitOnly && verdict == mergebot.StagingNotReady {
		return mergebot.StagingCooldown{}, nil
	}
	return cooldown, nil
}

func hasStagingCooldown(verdict mergebot.StagingVerdict, count int) bool {
	return verdict == mergebot.StagingStalled || verdict == mergebot.StagingCancelledThrice ||
		verdict == mergebot.StagingNotReady && count > 0
}

func (r holdReader) StagingCooldown(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingCooldown, error) {
	return readStagingCooldown(ctx, r.q, repo, members, false)
}
func (r holdReader) StagingUnitCooldown(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingCooldown, error) {
	return readStagingCooldown(ctx, r.q, repo, members, true)
}
func (s *Store) StagingCooldown(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingCooldown, error) {
	return (holdReader{s.pool}).StagingCooldown(ctx, repo, members)
}
func (s *Store) StagingUnitCooldown(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingCooldown, error) {
	return (holdReader{s.pool}).StagingUnitCooldown(ctx, repo, members)
}

func nextStagingCooldownCount(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID) (int, error) {
	numbers, heads, err := storedStagingHeadKeys(ctx, tx, repo, id)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `select s.verdict,s.cooldown_count`+stagingCooldownMatch+stagingCooldownOrder, repo, numbers, heads)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 1, rows.Err()
	}
	var verdict mergebot.StagingVerdict
	var count int
	if err := rows.Scan(&verdict, &count); err != nil {
		return 0, err
	}
	if !hasStagingCooldown(verdict, count) {
		return 1, nil
	}
	return min(4, count+1), nil
}
