package searchkit

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func searchMeaningCandidates(name, selection, distance, depth string) string {
	walk, full := name+"_walk", name+"_walk_full"
	return walk + ` as materialized (` + selection + `
   order by ` + distance + `
   limit ` + depth + `
),
` + full + ` as materialized (
  select case when n = ` + depth + ` then true else n = (
    select count(*) from (` + selection + `
     limit walked.n + 1
    ) exact_scope
  ) end as complete
    from (select count(*) as n from ` + walk + `) walked
),
` + name + `_candidates as (
  select * from ` + walk + ` where (select complete from ` + full + `)
  union all
(select scored.* from (` + selection + `
     and not (select complete from ` + full + `)
     offset 0
  ) scored
   order by scored.distance + 0
   limit ` + depth + `)
),
`
}

func searchMeaningIssueArm(scope meaningProjectScope, window searchWindow, seen int) string {
	if scope.joined() {
		return searchMeaningIssueArmJoined(scope, window, seen)
	}
	unfiltered := searchUnfiltered(window)
	return searchMeaningCandidates("meaning_issue", `
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.candidateProject("e.project_key")+`
     and `+searchLabelReadable("e.project_key", false)+`
     and `+refs.VisibleKind("issue", "e.id", searchParam(seen))+`
     and (select `+unfiltered+` from q)`, "e.embedding <=> $9::vector", "$7") +
		`meaning_issue_unlabelled as materialized (
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id
   where e.kind = 'issue' and e.project_key is null and e.embedding is not null and e.model = $11` + scope.candidateProject("i.project_key") + `
     and ` + searchReadable("i.project_key") + `
     and ` + refs.VisibleKind("issue", "e.id", searchParam(seen)) + `
     and (select ` + unfiltered + ` from q)
     and not (select complete from meaning_issue_walk_full)
   order by (e.embedding <=> $9::vector) + 0
   limit $7
),
meaning_issue_nearest as (
  select issue_key, distance from (
    select issue_key, distance from meaning_issue_candidates
    union all
    select issue_key, distance from meaning_issue_unlabelled
  ) nearest
   order by distance
   limit $7
),
` + searchMeaningCandidates("meaning_issue_filtered", `
  select i.key as issue_key, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.candidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+`
     and `+refs.VisibleKind("issue", "i.key", searchParam(seen))+
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window)+`
     and (select not (`+unfiltered+`) from q)`, "e.embedding <=> $9::vector", "$7") +
		`meaning_issue as (
  select 'issue' as kind, 'meaning' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + searchMeaningSimilarity + ` as r
    from meaning_issue_nearest
    join issues i on i.key = meaning_issue_nearest.issue_key
   where ` + searchMeaningSimilarity + ` >= $10
     and ` + searchReadable("i.project_key") + `
  union all
  select 'issue', 'meaning', issue_key, null::uuid, null::uuid, issue_key, null::text,
         null::text, null::text[],
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, ` + searchMeaningSimilarity + `
    from meaning_issue_filtered_candidates where ` + searchMeaningSimilarity + ` >= $10
),
`
}

func searchUnfiltered(window searchWindow) string {
	test := `q.status_filter = '' and q.author_filter = '' and q.updated_since is null`
	if window == searchUntil {
		test += ` and q.updated_to is null`
	}
	return test
}

func searchMeaningIssueArmJoined(scope meaningProjectScope, window searchWindow, seen int) string {
	return searchMeaningCandidates("meaning_issue", `
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.candidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+`
     and `+refs.VisibleKind("issue", "i.key", searchParam(seen))+
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window),
		"e.embedding <=> $9::vector", "$7") + searchMeaningIssueProjection
}

func searchMeaningAskArm(scope meaningProjectScope, window searchWindow, seen int) string {
	return searchMeaningCandidates("meaning_ask", `
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, `+askBlockNodeSQL+` as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from `+askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor, askrows.Author, askrows.CreatedAt, askrows.EditedAt)+` k where k.id = `+windowItemUUID+` limit 1) k on true
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11`+scope.candidateProject("coalesce(i.project_key, p.key)")+`
     and `+searchJoinedReadableOrNone("coalesce(i.project_key, p.key)")+searchMeaningPostLabel(scope)+`
     and `+refs.VisibleKind("ask", "k.id::text", searchParam(seen))+
		searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window),
		"e.embedding <=> $9::vector", strconv.Itoa(searchWindowCandidates)) + searchMeaningOwnedAskProjection
}

func searchMeaningMessageArm(scope meaningProjectScope, window searchWindow, seen int) string {
	return searchMeaningCandidates("meaning_message", `
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from messages m where m.id = `+windowItemUUID+` limit 1) m on true
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11`+scope.candidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+searchMeaningPostLabel(scope)+`
     and `+refs.VisibleKind("message", "m.id::text", searchParam(seen))+
		searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window),
		"e.embedding <=> $9::vector", strconv.Itoa(searchWindowCandidates)) + searchMeaningMessageProjection
}

func searchMeaningPostLabel(scope meaningProjectScope) string {
	if scope.joined() {
		return ""
	}
	return "\n     and " + searchLabelReadable("e.project_key", true)
}

func searchJoinedReadableOrNone(project string) string {
	return searchPlanNeutral(`(` + project + ` is null or ` +
		access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer") + `)`)
}

var searchMeaningOwnedAskProjection = `meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, ` + store.CastableUUID(`anchor->>'artifact_id'`) + `), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_ask_candidates where ` + searchMeaningSimilarity + ` >= $10` + searchMeaningAskOwnerRule + `
   order by meaning_ask_candidates.id, r desc, window_id
),
`

var searchMeaningAskOwnerRule = `
     and (owner_project is not null or issue_key is not null or ` +
	access.ItemOwnerClause("issue_key", "coalesce(artifact_id, block_artifact_id)", searchViewer) + `)`

var relatedOtherProjectsSQL = `with ` + searchMeaningCandidates("other_project", `
  select k.id, k.issue_key,
         case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
         coalesce(k.artifact_id, k.block_artifact_id, `+store.CastableUUID(`k.anchor->>'artifact_id'`)+`) as artifact_id,
         `+askBlockNodeSQL+` as block_id,
         i.title as issue_title, i.status as issue_status,
         coalesce(i.project_key, a.project_key) as project,
         a.slug as owner_slug, a.name as owner_name,
         e.id as window_id,
         e.embedding <=> $1::vector as distance
    from embeddings e
    join `+askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor, askrows.Kind, askrows.State, askrows.AnswerText)+` k on k.id = `+windowItemUUID+`
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $3
     and k.kind = 'question' and k.state = '`+asks.StateAnswered+`'
     and btrim(coalesce(k.answer_text, '')) <> ''
     and coalesce(i.project_key, a.project_key) is not null
     and coalesce(i.project_key, a.project_key) <> $2
     and `+searchPlanNeutral(access.ProjectClause("coalesce(i.project_key, a.project_key)", "$7"))+`
     and `+searchPlanNeutral(refs.VisibleKind("ask", "(case when e.id is not null then k.id end)::text", "$6"))+``,
	"e.embedding <=> $1::vector", fmt.Sprint(searchWindowCandidates)) + `best as (
  select distinct on (other_project_candidates.id) *, 1 - distance as r from other_project_candidates
   where 1 - distance >= $4
   order by other_project_candidates.id, r desc, window_id
)
select b.issue_key, b.issue_title, b.issue_status, b.owner_artifact_id::text, b.owner_slug, b.owner_name,
       b.project, ar.slug, ar.name, coalesce(ar.is_primary, false), b.id::text, b.block_id,
       b.r
  from best b
  left join artifacts ar on ar.id = b.artifact_id
 order by b.r desc, b.id
 limit $5
`

func relatedOtherProjectsArguments(vector []float32, project, identity string, viewer model.Viewer) []any {
	return []any{embed.Literal(vector), project, identity, searchMeaningFloor, contracts.SearchKindDepth,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)}
}

func searchAsOfMeaningQuery(versions store.TextVersions, ranksFirst bool, kinds SearchKinds) string {
	return searchAsOfMeaningQueryWithin(versions, ranksFirst, meaningEveryProject, kinds)
}

func searchAsOfMeaningScopedQuery(versions store.TextVersions, ranksFirst bool, kinds SearchKinds) string {
	return searchAsOfMeaningQueryWithin(versions, ranksFirst, meaningOneProject, kinds)
}

func searchAsOfMeaningQueryWithin(versions store.TextVersions, ranksFirst bool, scope meaningProjectScope, kinds SearchKinds) string {
	return searchQOpener(12, true) + searchAsOfMeaningTexts(versions, ranksFirst, kinds) +
		searchAsOfMeaningBody(searchAsOfLiteral(versions), ranksFirst, scope, kinds.exclusion(), searchMeaningSeenParam, kinds.candidateKinds())
}

func searchAsOfMeaningBody(cut string, ranksFirst bool, scope meaningProjectScope, exclude string, seen int, kinds SearchKinds) string {
	return searchAsOfMeaningArms(cut, scope, seen, kinds) + searchAsOfMeaningPage(cut, ranksFirst, exclude, seen, kinds)
}

func searchAsOfMeaningPage(cut string, ranksFirst bool, exclude string, seen int, kinds SearchKinds) string {
	counted := "kinds"
	if ranksFirst {
		counted = "(select kind, id from kinds union all select kind, id from text_others"
		if exclude != "" {
			counted += " where not (" + exclude + ")"
		}
		counted += ") counted"
	}
	return searchMeaningRankedPage(searchAsOfKeywordLegs(cut, ranksFirst, kinds), searchFusedSQL, exclude, searchAsOfTexts, searchAsOfShown, seen, kinds|searchMeaningUnindexedKinds, searchRankedLegs, counted)
}

func searchAsOfMeaningArms(cut string, scope meaningProjectScope, seen int, kinds SearchKinds) string {
	project := meaningOneProjectJoined.candidateProject
	issueThen := asof.IssueThen("present_issue", cut, "i", "key", "project_key", "title", "status", "created_by", "updated_at")
	issue := `meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + searchAsOfWindows("issue", cut, `e.id`, scope, searchAsOfVisibleItem("issue", "e.id", seen),
		`jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)`, `
                from (
                  with issue_row as materialized (
                    select i.key, i.title, i.status, i.updated_at, present_issue.title as present_title
                      from public.issues present_issue`+issueThen+`, q
                     where present_issue.key = e.id`+
			project("i.project_key")+" and "+searchReadable("i.project_key")+searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince)+`
                  )
                  select * from issue_row
                ) i
                join `+searchAsOfVersionAt("issue", "i.key", "n.body, n.spec_artifact_id, n.spec_version", cut)+` on v.body = i.present_title
                left join public.artifacts present_spec on present_spec.issue_key = i.key and present_spec.is_primary
               where v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)`, "limit $7") + `
),
` + searchMeaningIssueProjection
	askProject := searchAsOfAsksOfEveryProject
	if scope == meaningOneProject {
		askProject = searchAsOfAsksOfProject
	}
	ask := searchAsOfWalkedIssues("ask", cut, `w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name`,
		searchAsOfPostWindows("ask_part", cut, scope,
			searchAsOfVisibleItem("ask", windowItemUUID+"::text", seen), `
                select jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)
                from `+askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor,
				askrows.Author, askrows.Question, askrows.Options, askrows.RowAnswer, askrows.CreatedAt, askrows.EditedAt))+` k
                join `+searchAsOfVersionThen("ask", "k", cut)+`
                  on v.body = k.question || ' ' || ask_search_suffix(k.options, k.row_answer), q
               where k.id = `+windowItemUUID+` and `+askProject+" and "+searchAsOfOwnedReadable("(k.issue_key is not null or "+searchAsOfAskSessionNow+" is null)", "v.project_key", searchAsOfAskSessionNow)+searchAuthorFilter("k.author")+searchAsOfPostFilters(askrows.Judged(askrows.ID, askrows.EditedAt), "k", cut),
			searchAsOfAskWindowProject(cut, scope), searchWindowLimit)) + `,
` + searchMeaningAskProjection
	message := searchAsOfWalkedIssues("message", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers`,
		searchAsOfPostWindows("message_block", cut, scope,
			searchAsOfVisibleItem("message", windowItemUUID+"::text", seen), `
                select jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)
                from public.messages m, q
               where m.id = `+windowItemUUID+` and m.deleted_at is null and m.created_at <= `+cut+`
                 and (case when coalesce(m.edited_at, m.created_at) <= `+cut+`
                           then exists (select from public.search_text_versions n where n.kind = 'message' and n.id = m.id::text and n.started_at <= `+cut+`)
                           else (select v.body = m.body from `+searchAsOfVersionThen("message", "m", cut)+`) end)
                 `+project(searchAsOfIssueProject("m.issue_key"))+" and "+searchAsOfReadable("(select v.project_key from "+searchAsOfVersionThen("message", "m", cut)+")")+searchAuthorFilter("m.author")+searchAsOfPostFilters("messages", "m", cut),
			searchAsOfEntryIssueAtCut(cut), searchWindowLimit)) + `,
` + searchMeaningMessageProjection
	return joinMeaningSearchArms(kinds|searchMeaningUnindexedKinds, [...]string{issue, "", "", ask, message})
}

const (
	searchCopiedMargin = "0.00137"
	searchCopiedTexts  = "6000"
	searchCopiedIssues = "1500"
)

func searchAsOfWindows(kind, cut, item string, scope meaningProjectScope, visible, kept, check, limit string) string {
	project, first, depth := "null", searchCopiedTexts, strings.TrimPrefix(limit, "limit ")+"::bigint"
	if scope == meaningOneProject {
		project = "$2"
	}
	if kind == "issue" {
		first = searchCopiedIssues
	}
	texts := `('` + kind + `', $11, ` + cut + `, ` + project + `, $9::vector`
	return `(
      with copies as materialized (
        select public.meaning_vectors_kind_filled('` + kind + `') and public.vector_norm($9::vector) between 0.1 and 1000 as ready,
               1 - $10::float8 as floor
      ),
      first as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from public.search_texts_copied` + texts + `, ` + first + `) n
         where (select copies.ready from copies)
      ),
      rest as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from public.search_texts_copied` + texts + `, null) n
         where (select f.distance from first f where f.place = ` + first + `) <= (select copies.floor + ` + searchCopiedMargin + ` from copies)
        offset ` + first + `
      ),
      texts as materialized (
        select t.* from (
          select * from first
          union all
          select * from rest
          union all
          select n.id, n.covers, n.distance, row_number() over ()
            from public.search_texts_nearest` + texts + `) n
           where not (select copies.ready from copies)
        ) t
         where t.distance <= (select copies.floor + ` + searchCopiedMargin + ` from copies)
      ),
      -- One look at each text, in the order of the copies, and no look past the last that is asked for.
      tested as materialized (
        select e.id as window_id, e.covers, ` + item + ` as item, e.distance,
               case when ` + visible + ` then (select ` + kept + check + `
                 limit 1) end as kept
          from texts e
      ),
      border as materialized (
        select coalesce((select t.distance from tested t where t.kept is not null offset ` + depth + ` - 1 limit 1), 'infinity') as distance
      ),
      -- Every text that stands among the nearest by its exact distance is here: a copy is wrong by less than the margin.
      found as materialized (
        select t.* from (
          select * from tested
           limit (select t.place - 1 from texts t where t.distance > (select border.distance + 2 * ` + searchCopiedMargin + ` from border) limit 1)
        ) t
         where t.kept is not null
      ),
      best as materialized (
        select case when count(*) = $7 then max(i.distance) else 'infinity' end as distance
          from (select min(f.distance) as distance from found f group by f.item order by 1 limit $7) i
      )
      -- The exact distance decides which items are the best and in what order, which texts are the last and which pass
      -- the floor. Between these the distance by the copy tells as much.
      select f.window_id, f.covers, f.item, f.kept,
             case when not copies.ready
                    or f.distance > best.distance + 2 * ` + searchCopiedMargin + `
                   and f.distance < least(border.distance - 2 * ` + searchCopiedMargin + `, copies.floor - ` + searchCopiedMargin + `) then f.distance
                  else (select (x.embedding <=> $9::vector) + 0 from public.embeddings x where x.kind = '` + kind + `' and x.id = f.window_id) end as distance
        from found f, copies, border, best
       order by distance, f.window_id
       ` + limit + `
    ) w`
}

func searchAsOfPostWindows(kind, cut string, scope meaningProjectScope, visible, item, held, limit string) string {
	return searchAsOfWindows(kind, cut, windowItemUUID, scope, visible, "entry.kept", `
                  from (select (`+item+`
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else `+held+` end`, limit)
}

func searchAsOfWalkedIssues(arm, cut, columns, walk string) string {
	walked, issues := "meaning_"+arm+"_walk", "meaning_"+arm+"_issues"
	return `meaning_` + arm + `_candidates as (
  with ` + walked + ` as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from ` + walk + `
  ),
  ` + issues + ` as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from ` + walked + ` w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue` +
		asof.IssueThen("present_issue", cut, "i", "key", "title", "status", "updated_at") + `
  )
  select ` + columns + `, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from ` + walked + ` w
    left join ` + issues + ` i on i.key = w.kept->>'issue_key'
)`
}
