package mergebotstore

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const stagingCooldownUntil = `(s.ended_at+case when s.cooldown_count<=1 then interval '30 minutes' when s.cooldown_count=2 then interval '1 hour' when s.cooldown_count=3 then interval '2 hours' else interval '4 hours' end)`
const stagingCooldownMatch = ` from merge_bot_stagings s where s.repo=$1 and s.ended_at is not null
 and jsonb_path_query_array(s.members,'$[*].number')=to_jsonb($2::int[])
 and jsonb_path_query_array(s.members,'$[*].head')=to_jsonb($3::text[])`
const stagingCooldownSelect = `select s.verdict,` + stagingCooldownUntil + `,` + stagingCooldownUntil + `>now()`
const stagingCooldownOrder = ` order by s.ended_at desc,s.id desc limit 1`
const stagingCooldownQuery = stagingCooldownSelect + stagingCooldownMatch + stagingCooldownOrder
const stagingUnitCooldownQuery = stagingCooldownSelect + stagingCooldownMatch + ` and s.unit_count=1` + stagingCooldownOrder
const stagingMemberCooldownQuery = stagingCooldownSelect + ` from merge_bot_stagings s where s.repo=$1 and s.ended_at is not null and s.verdict=any($4::text[])
 and s.members @> jsonb_build_array(jsonb_build_object('number',$2::int,'head',$3::text)) order by 2 desc limit 1`

func readStagingCooldown(ctx context.Context, q stagingQuerier, query string, args ...any) (mergebot.StagingCooldown, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return mergebot.StagingCooldown{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return mergebot.StagingCooldown{}, rows.Err()
	}
	var verdict mergebot.StagingVerdict
	var cooldown mergebot.StagingCooldown
	if err := rows.Scan(&verdict, &cooldown.Until, &cooldown.Active); err != nil {
		return cooldown, err
	}
	if verdict != mergebot.StagingStalled && verdict != mergebot.StagingCancelledThrice {
		return mergebot.StagingCooldown{}, nil
	}
	return cooldown, nil
}
func (r holdReader) StagingCooldown(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingCooldown, error) {
	numbers, heads := stagingHeadKeys(members)
	return readStagingCooldown(ctx, r.q, stagingCooldownQuery, repo, numbers, heads)
}
func (r holdReader) StagingUnitCooldown(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingCooldown, error) {
	numbers, heads := stagingHeadKeys(members)
	return readStagingCooldown(ctx, r.q, stagingUnitCooldownQuery, repo, numbers, heads)
}

func (r holdReader) StagingMemberCooldown(ctx context.Context, repo string, m mergebot.Member) (mergebot.StagingCooldown, error) {
	return readStagingCooldown(ctx, r.q, stagingMemberCooldownQuery, repo, m.Number, m.Head, []string{string(mergebot.StagingStalled), string(mergebot.StagingCancelledThrice)})
}
func (s *Store) StagingCooldown(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingCooldown, error) {
	return (holdReader{s.pool}).StagingCooldown(ctx, repo, members)
}
func (s *Store) StagingUnitCooldown(ctx context.Context, repo string, members []mergebot.Member) (mergebot.StagingCooldown, error) {
	return (holdReader{s.pool}).StagingUnitCooldown(ctx, repo, members)
}

// StagingMemberCooldown reads the latest retry deadline of the stalled or thrice-cancelled
// stagings that held m at its head, whatever else each of them held.
func (s *Store) StagingMemberCooldown(ctx context.Context, repo string, m mergebot.Member) (mergebot.StagingCooldown, error) {
	return (holdReader{s.pool}).StagingMemberCooldown(ctx, repo, m)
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
	if verdict == mergebot.StagingStalled || verdict == mergebot.StagingCancelledThrice {
		return min(4, count+1), nil
	}
	return 1, nil
}
