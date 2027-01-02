package searchkit

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	relatedMatchesSeen          = 5
	relatedKeywordSeen          = 13
	relatedKeywordExcludingSeen = 14
	relatedMeaningSeen          = 16
	relatedMeaningExcludingSeen = 17
)

var (
	relatedKeywordMatchesQuery = relatedMatchesQOpener(relatedMatchesSeen) + relatedTermWeights(3) +
		relatedKeywordMatches(relatedMatchesSeen)
	relatedKeywordQuery          = relatedOpener(9, relatedKeywordSeen) + searchQueryBody(relatedKeywordLegs, relatedFusedSQL, "", relatedKeywordSeen)
	relatedKeywordExcludingQuery = relatedOpener(9, relatedKeywordExcludingSeen) +
		searchQueryBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(13), relatedKeywordExcludingSeen)
	relatedKeywordStatement      = RelatedStatement{plain: relatedKeywordQuery, excluding: relatedKeywordExcludingQuery}
	relatedMeaningBoundStatement = RelatedStatement{
		plain:     relatedMeaningBoundQuery("", relatedMeaningSeen),
		excluding: relatedMeaningBoundQuery(relatedExcludedOwners(16), relatedMeaningExcludingSeen),
	}
	relatedMeaningScopedStatement = RelatedStatement{
		plain: relatedOpener(12, relatedMeaningSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProject),
		excluding: relatedOpener(12, relatedMeaningExcludingSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningOneProject),
	}
)

func relatedMeaningBoundQuery(exclude string, seen int) string {
	vectors := meaningVectorParams{first: seen + 4}
	return relatedOpener(12, seen) + meaningArmsBoundSQL(vectors, vectors.next(), searchMeaningVectorArms) +
		searchMeaningRankedPage(relatedKeywordLegs, relatedFusedSQL, exclude, searchPresentTexts, "", seen, searchMeaningUnindexedKinds, searchOwnWindowLegs(0, seen, 0, SearchKindLists), "kinds")
}

func relatedOpener(matches, seen int) string {
	return relatedQOpener(seen) + fmt.Sprintf(`keyword_matches as materialized (
  select m.kind, m.id, m.written_at, m.r
    from unnest($%d::text[], $%d::text[], $%d::timestamptz[], $%d::float8[]) m(kind, id, written_at, r)
),
`, matches, matches+1, matches+2, matches+3)
}

func relatedMatchesQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $%d::jsonb as viewer),
`, seen+1)
}

func relatedKeywordMatches(seen int) string {
	return `matched as materialized (` + relatedKeywordCoordination() + `),
dated as materialized (
  select i.key, i.updated_at from issues i
   where i.key = any(array(select distinct m.issue_key from matched m where m.issue_key is not null))
)
-- The matches of each kind that the page can take. The tests of a match cost more than finding it, so
-- each kind's matches are put in the page's order first and tested from the top, until enough passed or
-- none are left. Without the offset 0, PostgreSQL tests each match before it sorts them.
select found.kind, found.id, found.written_at, found.c
  from unnest(array[` + relatedIndexedKinds + `]) ranked(kind)
 cross join lateral (
   select s.kind, s.id, s.written_at, s.c
     from (select m.*, ` + relatedMatchDated + ` as updated_at
             from matched m
             left join dated d on d.key = m.issue_key
            where m.kind = ranked.kind
            order by m.c desc, updated_at desc, m.id
           limit 100) s
    where not ` + relatedMatchExcluded(seen+2) + `
      and ` + searchBM25OwnerFilter(searchOneProject, searchViewer) + `
      and (s.kind <> 'document' or exists (select from artifacts a where a.id = ` + store.CastableUUID("s.id") + ` and a.kind = 'doc'))
      and ` + refs.VisibleEndGated(SearchRowKinds, "s.node_kind", "s.node_id", true, searchParam(seen)) + `
    order by s.c desc, s.updated_at desc, s.id
    limit ` + strconv.Itoa(contracts.SearchKindDepth) + `) found
`
}

var relatedIndexedKinds = func() string {
	quoted := make([]string, len(SearchIndexedKinds))
	for index, kind := range SearchIndexedKinds {
		quoted[index] = store.QuoteLiteral(kind)
	}
	return strings.Join(quoted, ", ")
}()

var relatedMatchDated = `case when m.issue_key is not null then d.updated_at
                       when m.kind = 'comment' then (select c.created_at from comments c where c.id = ` + store.CastableUUID("m.id") + `)
                       when m.kind = 'ask' then (select k.created_at from ` + askrows.Judged(askrows.ID, askrows.CreatedAt) + ` k where k.id = ` + store.CastableUUID("m.id") + `)
                       else m.written_at end`

func relatedMatchExcluded(owners int) string {
	named := " = any(" + searchParam(owners) + "::text[])"
	return `(case when s.issue_key is not null then 'issue:' || s.issue_key` + named + `
               when s.kind = 'comment' then exists (select from comments c where c.id = ` + store.CastableUUID("s.id") + ` and 'document:' || c.artifact_id` + named + `)
               when s.kind = 'ask' then exists (select from ` + askrows.Judged(askrows.ID, askrows.ArtifactID, askrows.BlockArtifactID) + ` k
                                                 where k.id = ` + store.CastableUUID("s.id") + ` and 'document:' || coalesce(k.artifact_id, k.block_artifact_id)` + named + `)
               else false end
           or s.kind in ('document', 'ask') and s.kind || ':' || s.id` + named + `)`
}

func relatedKeywordCoordination() string {
	return `select s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at) as c
      from term_weights w
     cross join lateral (select s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id from search_items s
                          where s.search @@ w.tq and ` + searchOneProject.of("s.project_key") + relatedRawStatusCommentExclusion + `
                         offset 0) s
     group by s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id
    union all
    select s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at)
      from (select c.id, c.body from public.comments c
             where ` + refs.ViewerHidesProjectsSQL(searchViewer) + `
               and c.deleted_at is null and ` + refs.StatusCommentAuthorSQL("c.author") + `
            offset 0) c
     cross join lateral (select status_item.* from search_items status_item
                          where status_item.kind = 'comment' and status_item.id = c.id::text
                         offset 0) s
     cross join lateral (select ` + searchStatusCommentVectorSQL(refs.StatusCommentProjectedSQL("c.body", searchViewer)) + ` as search
                         offset 0) projected
      join term_weights w on projected.search @@ w.tq
     where ` + searchOneProject.of("s.project_key") + `
     group by s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id`
}

var relatedRawStatusCommentExclusion = `
       and not (s.kind = 'comment' and ` + searchBM25StatusComment(searchViewer) + `)`

var relatedKeywordLegs = `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, s.r
    from keyword_matches s
    join issues i on i.key = s.id
   where s.kind = 'issue'
  union all
  select 'document', 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, s.written_at),
         false, s.r
    from keyword_matches s
    join artifacts a on a.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where s.kind = 'document' and a.kind = 'doc'
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
  union all
  select 'comment', 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, s.r
    from keyword_matches s
    join comments c on c.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where s.kind = 'comment' and c.deleted_at is null
  union all
  select 'ask', 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, s.r
    from keyword_matches s
    join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor, askrows.CreatedAt) + ` k on k.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key
   where s.kind = 'ask'`

type RelatedStatement struct {
	plain     string
	excluding string
}

func relatedTermWeights(lexemes int) string {
	return fmt.Sprintf(`term_weights as materialized (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf, w.at from unnest($%d::text[], $%d::float8[]) with ordinality w(lexeme, idf, at)
),
`, lexemes, lexemes+1)
}

const relatedFusedSQL = `fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
`
