package searchkit

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const searchAsOfVectorsFirst = searchWordsParam + 1

func searchAsOfMeaningBoundQuery(versions store.TextVersions, ranksFirst bool, kinds SearchKinds) (statement string, unread []int) {
	cut := searchAsOfLiteral(versions)
	bound := ""
	for index, arm := range searchMeaningVectorArms {
		bound += arm.name + " as (\n  select * from jsonb_to_recordset(" + searchParam(searchAsOfVectorsFirst+index) + "::jsonb) as a(" + meaningArmColumns + ")\n),\n"
	}
	opener := searchQOpener(12, true) + searchAsOfMeaningTexts(versions, ranksFirst, kinds) + bound
	page := searchMeaningRankedPage(searchAsOfKeywordLegs(cut, ranksFirst, kinds.candidateKinds()), searchFusedSQL, kinds.exclusion(), searchAsOfTexts, searchAsOfShown,
		searchMeaningSeenParam, kinds.candidateKinds()|searchMeaningUnindexedKinds)
	unread = searchParamsUnread(opener+page, searchAsOfVectorsFirst+len(searchMeaningVectorArms)-1)
	if len(unread) == 0 {
		return opener + page, nil
	}
	return opener + strings.TrimSuffix(meaningArmsUnreadSQL(unread), "\n") + ",\n" + page, unread
}

func searchAsOfMeaningItems(cut string, scope meaningProjectScope, kinds SearchKinds) map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement {
	items := map[*meaningVectorArmKind]*[meaningCandidatesItem + 1]meaningItemStatement{}
	for _, cutArm := range searchAsOfCutArms(cut, scope, searchMeaningSeenParam) {
		if !cutArm.present.rankedIn(kinds) {
			continue
		}
		arm := meaningItemArm{arm: cutArm.arm, opener: searchQOpener(12, true), prelude: cutArm.prelude, window: searchSince,
			seen: searchMeaningSeenParam, cut: cut, projected: cutArm.present.name, columns: cutArm.columns}
		var statements [meaningCandidatesItem + 1]meaningItemStatement
		for kind := range statements {
			statements[kind] = arm.statement(core.MeaningItemKind(kind))
		}
		items[cutArm.present] = &statements
	}
	return items
}

var searchAsOfItemRelations = []string{"artifact_versions", "events", "search_text_versions"}

type searchAsOfCutArm struct {
	present *meaningVectorArmKind
	arm     *meaningVectorArmKind
	prelude string
	columns []meaningColumn
}

func searchAsOfCutArms(cut string, scope meaningProjectScope, seen int) [3]searchAsOfCutArm {
	project := meaningOneProjectJoined.candidateProject
	issueThen := asof.IssueThen("present_issue", cut, "i", "key", "project_key", "title", "status", "created_by", "updated_at")
	issue := searchAsOfCutArm{present: meaningVectorIssueArm, prelude: searchAsOfHiddenItems("meaning_issue_hidden", "issue", seen),
		columns: []meaningColumn{{"issue_key", "text"}, {"id", "text"}, {"issue_title", "text"}, {"issue_status", "text"}, {"updated_at", "timestamptz"}}}
	issue.arm = searchAsOfArm(meaningVectorIssueArm, "meaning_issue_cut",
		`t.item as issue_key, t.item as id, t.kept->>'title' as issue_title, t.kept->>'status' as issue_status,
         (t.kept->>'updated_at')::timestamptz as updated_at`,
		searchAsOfWindowTest(`e.id`, `e.id not in (select h.id from meaning_issue_hidden h)`,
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
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)`),
		`meaning_issue_candidates as (
  select * from meaning_issue_cut_candidates order by distance limit $7
),
`+searchMeaningIssueProjection)
	askProject := " and " + searchAsOfAsksOfEveryProject
	messageProject := project(searchAsOfIssueProject("m.issue_key"))
	if scope == meaningOneProject {
		askProject, messageProject = " and "+searchAsOfMappedAsksOfProject, " and "+searchAsOfMappedMessagesOfProject
	}
	const postSelection = `e.id as window_id, e.covers, t.item, t.kept`
	postColumns := []meaningColumn{{"window_id", "text"}, {"covers", "text[]"}, {"item", "uuid"}, {"kept", "jsonb"}}
	ask := searchAsOfCutArm{present: meaningVectorAskArm, columns: postColumns,
		prelude: searchAsOfHiddenItems("meaning_ask_hidden", "ask", seen) + searchAsOfItemMap("meaning_ask_items", "k.id",
			`jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)`, `
    from `+askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor,
				askrows.Author, askrows.Question, askrows.Options, askrows.RowAnswer, askrows.CreatedAt))+` k
    join `+searchAsOfVersionThen("ask", "k", cut)+`
      on v.body = k.question || ' ' || ask_search_suffix(k.options, k.row_answer), q
   where `+searchAsOfVisibleItem("ask", "k.id::text", seen)+askProject+" and "+searchAsOfOwnedReadable("(k.issue_key is not null or "+searchAsOfAskSessionNow+" is null)", "v.project_key", searchAsOfAskSessionNow)+searchAuthorFilter("k.author")),
		arm: searchAsOfArm(meaningVectorAskArm, "meaning_ask_cut", postSelection,
			searchAsOfPostTest("meaning_ask_items", "meaning_ask_hidden", searchAsOfAskWindowProject(cut, scope)+searchAsOfKeptPostFilters(askrows.Judged(askrows.ID, askrows.EditedAt), cut)),
			searchAsOfKeptIssues("ask", cut, `w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name`)+`,
`+searchMeaningAskProjection)}
	message := searchAsOfCutArm{present: meaningVectorMessageArm, columns: postColumns,
		prelude: searchAsOfHiddenItems("meaning_message_hidden", "message", seen) + searchAsOfItemMap("meaning_message_items", "m.id",
			`jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)`, `
    from public.messages m
    join `+searchAsOfVersionThen("message", "m", cut)+` on v.body = m.body, q
   where m.deleted_at is null and m.created_at <= `+cut+`
     and `+searchAsOfVisibleItem("message", "m.id::text", seen)+messageProject+" and "+searchAsOfReadable("v.project_key")+searchAuthorFilter("m.author")),
		arm: searchAsOfArm(meaningVectorMessageArm, "meaning_message_cut", postSelection,
			searchAsOfPostTest("meaning_message_items", "meaning_message_hidden", searchAsOfEntryIssueAtCut(cut)+searchAsOfKeptPostFilters("messages", cut)),
			searchAsOfKeptIssues("message", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers`)+`,
`+searchMeaningMessageProjection)}
	return [...]searchAsOfCutArm{issue, ask, message}
}

const searchAsOfMappedProjectIssues = `(select present_issue.key from public.issues present_issue where present_issue.project_key = $2)`

var searchAsOfMappedAsksOfProject = `($2 = '' or k.issue_key in ` + searchAsOfMappedProjectIssues + `
                   or case when k.issue_key is null then ` + searchAsOfAskDocumentProject + ` = $2 end)`

const searchAsOfMappedMessagesOfProject = `($2 = '' or m.issue_key in ` + searchAsOfMappedProjectIssues + `)`

func searchAsOfKeptPostFilters(posts, cut string) string {
	const created = `(entry.kept->>'created_at')::timestamptz`
	return searchStatusFilter(searchAsOfIssueStatusOf(searchAsOfEntryIssue, cut)) + `
     and (case when q.updated_since is null or ` + created + ` >= q.updated_since then true
               else coalesce(` + searchAsOfEditedAt(posts, windowItemUUID) + `, ` + created + `) >= q.updated_since end)`
}

func searchAsOfArm(present *meaningVectorArmKind, name, selection, cutReads, projection string) *meaningVectorArmKind {
	k := &meaningVectorArmKind{
		name: name, kind: present.kind, search: present.search, graph: present.graph,
		exactWhenUnwalkable: present.exactWhenUnwalkable, exactWhenShort: present.exactWhenShort,
		selection: selection, readable: "true",
		live:     func(string) string { return "true" },
		filters:  func(searchWindow) string { return "" },
		atCut:    func(string, string) string { return "t.kept is not null" },
		cutReads: cutReads, projection: projection,
	}
	return k
}

func searchAsOfHiddenItems(name, kind string, seen int) string {
	return name + ` as materialized (
  select item_node.id from graph_nodes item_node
   where ` + searchAsOfHiddenNode(kind, seen) + `
),
`
}

func searchAsOfWindowTest(item, visible, kept, check string) string {
	return `
    cross join lateral (
      select ` + item + ` as item, case when ` + visible + ` then (select ` + kept + check + `
               limit 1) end as kept
      offset 0
    ) t`
}

func searchAsOfItemMap(name, key, kept, check string) string {
	return name + ` as materialized (
  select jsonb_object_agg(` + key + `::text, ` + kept + `) as kept` + check + `
),
`
}

func searchAsOfPostTest(items, hidden, held string) string {
	return searchAsOfWindowTest(windowItemUUID, windowItemUUID+"::text not in (select h.id from "+hidden+" h)", "entry.kept", `
                from (select (select m.kept from `+items+` m) -> (`+windowItemUUID+`)::text as kept offset 0) entry, q
               where case when entry.kept is null then false else `+held+` end`)
}

func searchAsOfKeptIssues(arm, cut, columns string) string {
	kept, issues := "meaning_"+arm+"_cut_candidates", "meaning_"+arm+"_issues"
	return `meaning_` + arm + `_candidates as (
  with ` + issues + ` as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from ` + kept + ` w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue` +
		asof.IssueThen("present_issue", cut, "i", "key", "title", "status", "updated_at") + `
  )
  select ` + columns + `, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from ` + kept + ` w
    left join ` + issues + ` i on i.key = w.kept->>'issue_key'
)`
}
