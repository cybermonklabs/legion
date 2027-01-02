package searchkit

import (
	"fmt"
	"strconv"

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
	return searchMeaningRankedPage(searchAsOfKeywordLegs(cut, ranksFirst, kinds), searchFusedSQL, exclude, searchAsOfTexts, searchAsOfShown, seen, kinds|searchKindsByWordsAlone, searchRankedLegs, counted)
}

func searchAsOfMeaningArms(cut string, scope meaningProjectScope, seen int, kinds SearchKinds) string {
	project := func(column string) string { return " and " + searchOneProject.of(column) }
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
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)`, "$7") + `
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
			searchAsOfAskWindowProject(cut, scope))) + `,
` + searchMeaningAskProjection
	message := searchAsOfWalkedIssues("message", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers`,
		searchAsOfPostWindows("message_block", cut, scope,
			searchAsOfVisibleItem("message", windowItemUUID+"::text", seen), `
                select jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)
                from public.messages m, q
               where m.id = `+windowItemUUID+` and m.deleted_at is null and m.created_at <= `+cut+`
                 and (case when coalesce(m.edited_at, m.created_at) <= `+cut+`
                            and (select max(n.started_at) from public.search_text_versions n where n.kind = 'message' and n.id = m.id::text) <= `+cut+`
                           then true
                           else (select v.body = m.body from `+searchAsOfVersionThen("message", "m", cut)+`) end)
                 `+project(searchAsOfIssueProject("m.issue_key"))+" and "+searchAsOfReadable("(select v.project_key from "+searchAsOfVersionThen("message", "m", cut)+")")+searchAuthorFilter("m.author")+searchAsOfPostFilters("messages", "m", cut),
			searchAsOfEntryIssueAtCut(cut))) + `,
` + searchMeaningMessageProjection
	return joinMeaningSearchArms(kinds|searchKindsByWordsAlone, [...]string{issue, "", "", ask, message})
}

const (
	searchCopiedMargin = "0.00137"
	searchCopiedTexts  = "6000"
	searchCopiedIssues = "1500"
)

func searchAsOfWindows(kind, cut, item string, scope meaningProjectScope, visible, kept, check, depth string) string {
	project, first := "null", searchCopiedTexts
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
        select coalesce((select t.distance from tested t where t.kept is not null offset ` + depth + `::bigint - 1 limit 1), 'infinity') as distance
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
       limit ` + depth + `
    ) w`
}

func searchAsOfPostWindows(kind, cut string, scope meaningProjectScope, visible, item, held string) string {
	return searchAsOfWindows(kind, cut, windowItemUUID, scope, visible, "entry.kept", `
                  from (select (`+item+`
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else `+held+` end`, strconv.Itoa(searchWindowCandidates))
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
