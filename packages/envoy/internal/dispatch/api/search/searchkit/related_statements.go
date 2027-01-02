package searchkit

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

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
	relatedPageSeen             = 13
)

var (
	relatedKeywordMatchesQuery = relatedMatchesQOpener(relatedMatchesSeen) + relatedTermWeights(3) +
		relatedKeywordMatches(relatedMatchesSeen) + `select kind, id, written_at, r from keyword_matches`
	relatedKeywordQuery          = relatedOpener(9, relatedKeywordSeen) + searchQueryBody(relatedKeywordLegs, relatedFusedSQL, "", relatedKeywordSeen)
	relatedKeywordExcludingQuery = relatedOpener(9, relatedKeywordExcludingSeen) +
		searchQueryBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(13), relatedKeywordExcludingSeen)
	relatedKeywordStatement = RelatedStatement{plain: relatedKeywordQuery, excluding: relatedKeywordExcludingQuery,
		rank: relatedRankOf(relatedKeywordSeen, "legs", func(without string) string {
			return relatedOpener(9, relatedKeywordSeen) + searchQueryBody(relatedKeywordLegs, relatedFusedSQL, without, relatedKeywordSeen)
		}),
		rankExcluding: relatedRankOf(relatedKeywordExcludingSeen, "legs", func(without string) string {
			return relatedOpener(9, relatedKeywordExcludingSeen) +
				searchQueryBody(relatedKeywordLegs, relatedFusedSQL, relatedEither(relatedExcludedOwners(13), without), relatedKeywordExcludingSeen)
		}),
	}
	relatedMeaningBoundStatement = RelatedStatement{
		plain:     relatedMeaningBoundQuery("", relatedMeaningSeen),
		excluding: relatedMeaningBoundQuery(relatedExcludedOwners(16), relatedMeaningExcludingSeen),
		rank: relatedRankOf(relatedMeaningSeen, "legs_unique", func(without string) string {
			return relatedMeaningBoundQuery(without, relatedMeaningSeen)
		}),
		rankExcluding: relatedRankOf(relatedMeaningExcludingSeen, "legs_unique", func(without string) string {
			return relatedMeaningBoundQuery(relatedEither(relatedExcludedOwners(16), without), relatedMeaningExcludingSeen)
		}),
	}
	relatedMeaningScopedStatement = RelatedStatement{
		plain: relatedOpener(12, relatedMeaningSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProject),
		excluding: relatedOpener(12, relatedMeaningExcludingSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningOneProject),
		rank: relatedRankOf(relatedMeaningSeen, "legs_unique", func(without string) string {
			return relatedOpener(12, relatedMeaningSeen) +
				searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, without, relatedMeaningSeen, meaningOneProject)
		}),
		rankExcluding: relatedRankOf(relatedMeaningExcludingSeen, "legs_unique", func(without string) string {
			return relatedOpener(12, relatedMeaningExcludingSeen) +
				searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedEither(relatedExcludedOwners(16), without), relatedMeaningExcludingSeen, meaningOneProject)
		}),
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
	return `keyword_matches as (
  select s.kind, s.id, s.written_at, s.c as r
    from (` + relatedKeywordCoordination() + `) s, q
   where ` + searchBM25OwnerFilter(searchOneProject, searchViewer) + `
     and ` + refs.VisibleEndGated(SearchRowKinds, "s.node_kind", "s.node_id", true, searchParam(seen)) + `
)
`
}

func relatedKeywordCoordination() string {
	return `select s.kind, s.id, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at) as c
      from term_weights w
     cross join lateral (select s.kind, s.id, s.written_at, s.node_kind, s.node_id from search_items s
                          where s.search @@ w.tq and ` + searchOneProject.of("s.project_key") + relatedRawStatusCommentExclusion + `
                         offset 0) s
     group by s.kind, s.id, s.written_at, s.node_kind, s.node_id
    union all
    select s.kind, s.id, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at)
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
     group by s.kind, s.id, s.written_at, s.node_kind, s.node_id
    offset 0`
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
    cross join lateral ` + store.RowByKey("artifacts", "a", "id", store.CastableUUID("s.id")) + `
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
    cross join lateral ` + store.RowByKey("comments", "c", "id", store.CastableUUID("s.id")) + `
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
    cross join lateral ` + store.RowByKey(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor, askrows.CreatedAt), "k", "id", store.CastableUUID("s.id")) + `
    left join issues i on i.key = k.issue_key
    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
    left join artifacts a on a.id = a_key.id
    left join projects p on p.key = a.project_key
   where s.kind = 'ask'`

type RelatedStatement struct {
	plain         string
	excluding     string
	rank          relatedRank
	rankExcluding relatedRank
}

type relatedRank struct {
	query   string
	without int
}

var relatedParameter = regexp.MustCompile(`\$(\d+)`)

func relatedLastParameter(query string) int {
	last := 0
	for _, found := range relatedParameter.FindAllStringSubmatch(query, -1) {
		number, _ := strconv.Atoi(found[1])
		last = max(last, number)
	}
	return last
}

func relatedEither(conditions ...string) string {
	held := make([]string, 0, len(conditions))
	for _, condition := range conditions {
		if condition != "" {
			held = append(held, "("+condition+")")
		}
	}
	return strings.Join(held, " or ")
}

const relatedRankCut = "totals as (\n"

const relatedRankTail = `placed as (
  select l.kind, l.id, f.score::float8 as score, f.own_lead, l.covers,
         row_number() over (order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id) as place
    from %[1]s l join fused f using (kind, id)
)
select k.kind, k.id, p.score, p.own_lead, p.covers, p.place
  from (select distinct kinds.kind, kinds.id from kinds) k
  left join placed p using (kind, id)
 where true or ($3::int8, $5::text, $6::int8, $%[2]d::boolean, $%[3]d::timestamptz) is null
`

func relatedRankOf(seen int, legs string, build func(without string) string) relatedRank {
	last := relatedLastParameter(build(""))
	full := build(fmt.Sprintf(`(arms.kind, arms.id::text) in (select w.kind, w.id from unnest($%d::text[], $%d::text[]) w(kind, id))`, last+1, last+2))
	cut := strings.LastIndex(full, relatedRankCut)
	if cut < 0 {
		panic("searchkit: the related statement has no totals to end its rank at")
	}
	return relatedRank{query: full[:cut] + fmt.Sprintf(relatedRankTail, legs, seen+2, seen+3), without: last + 1}
}

var relatedPageQuery = relatedQOpener(relatedPageSeen) + `keyword_matches as materialized (
  select k.kind, k.id, null::timestamptz as written_at, k.score as r, k.own_lead, k.place, $12::jsonb -> (k.at::int - 1) as covers
    from unnest($7::text[], $8::text[], $9::float8[], $10::boolean[], $11::int8[]) with ordinality k(kind, id, score, own_lead, place, at)
),
kinds as (
  select l.kind, l.issue_key, l.owner_artifact_id, l.artifact_id, l.id, l.block_id,
         case when jsonb_typeof(m.covers) = 'array'
              then array(select c.value from jsonb_array_elements_text(m.covers) with ordinality c(value, n) order by c.n) end as covers,
         l.issue_title, l.issue_status, l.owner_project, l.owner_slug, l.owner_name, m.r as score, m.own_lead, m.place
    from (` + relatedKeywordLegs + `
    ) l
    join keyword_matches m on m.kind = l.kind and m.id = l.id
),
totals as (
  select (select count(*) from kinds) as total,
         (select count(*) from kinds where place is not null) as reachable,
         false as capped
),
page as (
  select l.* from kinds l where l.place is not null order by l.place limit $3 offset $6
)
` + relatedPageTail()

func relatedPageTail() string {
	laterals, origin := searchSnippetLaterals(searchPresentTexts, relatedPageSeen), searchOriginLateral(relatedPageSeen)
	const origins = "origin.text as origin_text, origin.pieces as origin_pieces"
	if !strings.Contains(laterals, origin) || !strings.Contains(searchHeadlineSelectSQL, origins) {
		panic("searchkit: the related page no longer finds the origin of a snippet to leave out")
	}
	return fmt.Sprintf(`select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.artifact_slug, p.artifact_name, p.artifact_is_primary, p.id, p.block_id, p.hit_block_id, p.score::float8,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[3]s, p.capped
  from (
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text as owner_artifact_id, r.owner_name,
       ar.slug as artifact_slug, ar.name as artifact_name, coalesce(ar.is_primary, false) as artifact_is_primary,
       r.id, r.block_id, hit.block_id as hit_block_id, r.score,
       %[1]s, t.capped,
       r.place
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
%[2]s order by r.place
  ) p
 order by p.place
`, strings.Replace(searchHeadlineSelectSQL, origins, "null::text as origin_text, null::text[] as origin_pieces", 1),
		strings.Replace(laterals, origin, "", 1), searchPartsSelectSQL)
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
