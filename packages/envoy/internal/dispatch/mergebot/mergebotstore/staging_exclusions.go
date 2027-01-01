package mergebotstore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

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
 where l.reason='failed_alone' and not exists (select 1 from merge_bot_staging_left o
  where o.repo=l.repo and o.staging=l.staging and o.reason='failed_alone'
  and not exists (select 1 from wanted w where w.number=o.number and w.head=o.head)) order by 1,2`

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

const landedLayer = `(l->>'commit'<>'' or coalesce((l->>'observed_merged')::boolean,false))`

const landedHeadsQuery = `with wanted as (select * from unnest($2::int[],$3::text[]) as keys(number,head))
 select distinct w.number,w.head from wanted w
 join merge_bot_merges a on a.repo=$1 and jsonb_path_query_array(a.layers,'$[*].number') @> jsonb_build_array(w.number)
 cross join lateral jsonb_array_elements(a.layers) l
 where (l->>'number')::integer=w.number and l->>'head'=w.head and ` + landedLayer + ` order by 1,2`

const baseBeforeLandingQuery = `select $2::text<>'' and exists (select 1 from merge_bot_merges a
 cross join lateral jsonb_array_elements(a.layers) l
 where a.repo=$1 and (a.main_before=$2::text or l->>'parent'=$2::text) and ` + landedLayer + `)`

// LandedHeads is each candidate head that the bot landed: a layer of one of its merges holds the
// head and merged, by the bot's merge or as the bot observed. GitHub closes a merged pull request
// for good, so such a head is never a candidate again, whatever a read of the window still holds.
func (s *Store) LandedHeads(ctx context.Context, repo string, candidates []mergebot.Member) (map[int][]string, error) {
	return landedHeads(ctx, s.pool, repo, candidates)
}

// BaseBeforeLanding is whether base is a commit that main held before a merge that the bot landed
// in repo: the main before one of its merges, or the parent of a layer that merged. A group on
// such a base would test the members on main as it stood before the bot's own landing.
func (s *Store) BaseBeforeLanding(ctx context.Context, repo, base string) (bool, error) {
	return baseBeforeLanding(ctx, s.pool, repo, base)
}

func landedHeads(ctx context.Context, q stagingQuerier, repo string, candidates []mergebot.Member) (map[int][]string, error) {
	out := map[int][]string{}
	if len(candidates) == 0 {
		return out, nil
	}
	numbers, heads := stagingHeadKeys(candidates)
	rows, err := q.Query(ctx, landedHeadsQuery, repo, numbers, heads)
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

func baseBeforeLanding(ctx context.Context, q stagingQuerier, repo, base string) (bool, error) {
	rows, err := q.Query(ctx, baseBeforeLandingQuery, repo, base)
	if err != nil {
		return false, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowTo[bool])
}
