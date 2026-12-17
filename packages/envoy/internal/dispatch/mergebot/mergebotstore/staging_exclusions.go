package mergebotstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// Exclusions have no age expiry. The current candidates bound the lookup through each reason's
// partial index on the departure table's repository, number and head keys:
// merge_bot_staging_left_excluded, merge_bot_staging_left_stale_stack and
// merge_bot_staging_left_failed_alone.
const excludedHeadsQuery = `with wanted as (select * from unnest($2::int[],$3::text[]) as keys(number,head))
 select l.number,l.head from wanted
 join merge_bot_staging_left l on l.repo=$1 and l.number=wanted.number and l.head=wanted.head
 where l.reason in ('own_failure','conflict')
 union
 select l.number,l.head from wanted
 join merge_bot_staging_left l on l.repo=$1 and l.number=wanted.number and l.head=wanted.head
 where l.reason='stale_stack'
 union
 select l.number,l.head from wanted
 join merge_bot_staging_left l on l.repo=$1 and l.number=wanted.number and l.head=wanted.head
 where l.reason='failed_alone' order by 1,2`

func (s *Store) ExcludedHeads(ctx context.Context, repo string, candidates []mergebot.Member) (map[int][]string, error) {
	out := map[int][]string{}
	if len(candidates) == 0 {
		return out, nil
	}
	numbers, heads := stagingHeadKeys(candidates)
	rows, err := s.pool.Query(ctx, excludedHeadsQuery, repo, numbers, heads)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var head string
		if err := rows.Scan(&number, &head); err != nil {
			return nil, err
		}
		out[number] = append(out[number], head)
	}
	return out, rows.Err()
}
