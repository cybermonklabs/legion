package mergebotstore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const excludedHeadsQuery = `with wanted as (select * from unnest($2::int[],$3::text[]) as keys(number,head))
 select l.number,l.head from wanted
 join merge_bot_staging_left l on l.repo=$1 and l.number=wanted.number and l.head=wanted.head
 where l.reason in ('own_failure','conflict') and (l.reason='own_failure' or exists (select 1 from merge_bot_stagings s
  where s.repo=l.repo and s.id=l.staging and s.verdict='conflict'))
 union
 select l.number,l.head from wanted
 join merge_bot_staging_left l on l.repo=$1 and l.number=wanted.number and l.head=wanted.head
 where l.reason='stale_stack'
 union
 select l.number,l.head from wanted
 join merge_bot_staging_left l on l.repo=$1 and l.number=wanted.number and l.head=wanted.head
 where l.reason='check_not_proven'
 union
 select l.number,l.head from wanted
 join merge_bot_staging_left l on l.repo=$1 and l.number=wanted.number and l.head=wanted.head
 where l.reason='failed_alone' and not exists (select 1 from merge_bot_staging_left o
  where o.repo=l.repo and o.staging=l.staging and o.reason='failed_alone'
  and not exists (select 1 from wanted w where w.number=o.number and w.head=o.head)) order by 1,2`

// ExcludedHeads is, by number, each candidate head that a departure keeps out of a staging: its own
// failure, a conflict among a staging's members, a stack layer that lacked its lower head, or a unit
// that failed alone. A conflict that a landing found was one with main as it stood then, and
// readiness reads the conflict with the current main, so that departure keeps no head out.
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

const wantedHeads = `with wanted as (select * from unnest($2::int[],$3::text[]) as keys(number,head)) `

const landedHeadRows = `from wanted w
 join merge_bot_merges a on a.repo=$1 and jsonb_path_query_array(a.layers,'$[*].number') @> jsonb_build_array(w.number)
 cross join lateral jsonb_array_elements(a.layers) l
 where (l->>'number')::integer=w.number and l->>'head'=w.head
 and (l->>'commit'<>'' or coalesce(l->>'direct_reply','')<>'' or coalesce((l->>'observed_merged')::boolean,false))`

const landedHeadsQuery = wantedHeads + `select distinct w.number,w.head ` + landedHeadRows + ` order by 1,2`

const landedMemberQuery = wantedHeads + `select exists (select 1 ` + landedHeadRows + `)`

// LandedHeads is each candidate head that the bot landed: a layer of one of its merges holds the
// head with a merge commit, GitHub's reply to the bot's merge call, or the bot's observation that
// the head merged. GitHub closes a merged pull request for good, so such a head is never a
// candidate again, whatever a read of the window still holds.
func (s *Store) LandedHeads(ctx context.Context, repo string, candidates []mergebot.Member) (map[int][]string, error) {
	out := map[int][]string{}
	if len(candidates) == 0 {
		return out, nil
	}
	numbers, heads := stagingHeadKeys(candidates)
	rows, err := s.pool.Query(ctx, landedHeadsQuery, repo, numbers, heads)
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

func holdsLandedHead(ctx context.Context, q stagingQuerier, staging mergebot.Staging) (bool, error) {
	numbers, heads := stagingHeadKeys(staging.Members)
	rows, err := q.Query(ctx, landedMemberQuery, staging.Repo, numbers, heads)
	if err != nil {
		return false, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowTo[bool])
}
