package mergebotstore

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const stagingInfrastructureVerdicts = `('stalled','cancelled_three_times')`
const stagingCooldownMatch = ` from merge_bot_stagings s where s.repo=$1 and s.ended_at is not null
 and jsonb_path_query_array(s.members,'$[*].number')=to_jsonb($2::int[])
 and jsonb_path_query_array(s.members,'$[*].head')=to_jsonb($3::text[])`
const stagingCooldownOrder = ` order by s.ended_at desc,s.id desc limit 1`
const stagingCooldownCountQuery = `select s.verdict,s.cooldown_count` + stagingCooldownMatch + stagingCooldownOrder

func stagingCooldownUntil(endedAt, level string) string {
	return `(` + endedAt + `+case when ` + level + `<=1 then interval '30 minutes' when ` + level + `=2 then interval '1 hour' when ` + level + `=3 then interval '2 hours' else interval '4 hours' end)`
}

func verdictForMember(staging, repo, number, head string) string {
	return `case when exists (select 1 from merge_bot_merges j where j.repo=` + repo + ` and j.staging=` + staging + `.id and j.refused_kind in ('github_refused','stack_merge_failed')
 and j.layers @> jsonb_build_array(jsonb_build_object('number',` + number + `,'head',` + head + `))
 group by jsonb_path_query_array(j.layers,'$[*].head') having count(*)>1) then 'stalled' else ` + staging + `.verdict end`
}

func memberCooldownLevel(repo, number, head, endedAt, id string) string {
	return `(select coalesce(min(e.n) filter (where e.verdict not in ` + stagingInfrastructureVerdicts + ` or not e.same_head)-1,count(*)) from (
 select ` + verdictForMember("x", repo, number, head) + ` verdict,x.members @> jsonb_build_array(jsonb_build_object('number',` + number + `,'head',` + head + `)) same_head,
 row_number() over (order by x.ended_at desc,x.id desc) n from merge_bot_stagings x
 where x.repo=` + repo + ` and x.ended_at is not null and (x.ended_at,x.id)<=(` + endedAt + `,` + id + `)
 and x.members @> jsonb_build_array(jsonb_build_object('number',` + number + `))
 order by x.ended_at desc,x.id desc limit 4) e)`
}

var stagingMemberCooldownsQuery = `select c.number,c.until,c.until>now() from (
 select k.number,` + stagingCooldownUntil("l.ended_at", memberCooldownLevel("$1", "k.number", "k.head", "l.ended_at", "l.id")) + ` as until
 from unnest($2::int[],$3::text[]) k(number,head)
 cross join lateral (select s.ended_at,s.id,` + verdictForMember("s", "$1", "k.number", "k.head") + ` verdict from merge_bot_stagings s where s.repo=$1 and s.ended_at is not null
  and s.members @> jsonb_build_array(jsonb_build_object('number',k.number,'head',k.head)) order by s.ended_at desc,s.id desc limit 1) l
 where l.verdict in ` + stagingInfrastructureVerdicts + `) c`

func (r holdReader) StagingMemberCooldowns(ctx context.Context, repo string, members []mergebot.Member) (map[int]mergebot.StagingCooldown, error) {
	numbers, heads := stagingHeadKeys(members)
	rows, err := r.q.Query(ctx, stagingMemberCooldownsQuery, repo, numbers, heads)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cooldowns := make(map[int]mergebot.StagingCooldown, len(members))
	for rows.Next() {
		var number int
		var cooldown mergebot.StagingCooldown
		if err := rows.Scan(&number, &cooldown.Until, &cooldown.Active); err != nil {
			return nil, err
		}
		cooldowns[number] = cooldown
	}
	return cooldowns, rows.Err()
}

// StagingMemberCooldowns reads each member's retry deadline at its head. It holds while the latest
// staging that held the member at that head ended stalled or thrice cancelled, or GitHub twice refused
// the merge of one unit with the member in that staging, whatever became of the others. Its level is the row
// of such endings of the member at that head, whatever else each of them held; any other ending of
// the member, or a staging of it at another head, ends the row: 30 minutes for one, then 1 hour,
// 2 hours and 4 hours.
func (s *Store) StagingMemberCooldowns(ctx context.Context, repo string, members []mergebot.Member) (map[int]mergebot.StagingCooldown, error) {
	return (holdReader{s.pool}).StagingMemberCooldowns(ctx, repo, members)
}

func nextStagingCooldownCount(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID) (int, error) {
	numbers, heads, err := storedStagingHeadKeys(ctx, tx, repo, id)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, stagingCooldownCountQuery, repo, numbers, heads)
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
