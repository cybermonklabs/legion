package search

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func SearchAsOfVersions(versions store.TextVersions, ranksFirst bool, seen int, kinds SearchKinds) string {
	columns, posts := "v.kind, v.id, ", searchAsOfPosts
	if ranksFirst {
		columns, posts = "v.kind, v.id, v.project_key, ", searchAsOfBoundedPosts(seen)
	}
	onlyKinds := ""
	if exclude := kinds.exclusionOn("v.kind"); exclude != "" {
		onlyKinds = " and not (" + exclude + ")"
	}
	projection, ordinary, projected := "", "", ""
	if kinds&(1<<SearchCommentKind) == 0 {
		projection = searchAsOfProjectedStatusComments(SearchAsOfLiteral(versions))
		ordinary = " and (v.kind <> 'comment' or v.id not in (select id from status_comment_versions))"
		projected = "\n  union all\n  " + "select " + columns + SearchKeywordRank("v.search") + ` as r
    from status_comment_versions v, q where v.search @@ q.tsq`
	}
	matched := "select " + columns + SearchKeywordRank("v.search") + " as r"
	return "text_versions as not materialized " + versions.SQL() + ",\n" + projection +
		"text_matched as materialized (\n" +
		"  " + matched + "\n" +
		"    from (select " + columns + "v.search from text_versions v, q\n" +
		"           where " + searchAsOfQueryTree + " <> 'T' and v.match_search @@ " + searchAsOfQueryWords + onlyKinds + ordinary + "\n" +
		"          offset 0) v, q\n" +
		"   where v.search @@ q.tsq\n" +
		"  union all\n" +
		"  " + matched + "\n" +
		"    from (select " + columns + "v.search from text_versions v, q\n" +
		"           where " + searchAsOfQueryTree + " = 'T'" + onlyKinds + ordinary + "\n" +
		"          offset 0) v, q\n" +
		"   where v.search @@ q.tsq" + projected + "\n" +
		"),\n" + posts + searchAsOfIssues
}

func searchAsOfProjectedStatusComments(cut string) string {
	return `status_comment_versions as materialized (
  select 'comment'::text as kind, c.id::text as id, v.project_key,
         ` + searchStatusCommentVectorSQL(searchStatusProjectedBodySQL("v.body", searchViewer)) + ` as search
    from public.comments c
   cross join ` + SearchAsOfVersionAt("comment", "c.id::text", "n.body, n.project_key", cut) + `
   where ` + searchStatusProjectFilterSQL(searchViewer) + `
     and c.deleted_at is null and ` + SearchStatusCommentAuthorSQL("c.author") + `
),
`
}

const searchAsOfQueryTree = `(select querytree(q.tsq) from q)`

const searchAsOfQueryWords = `regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery`

var searchAsOfPosts = `text_posts as materialized (
  select 'comment' as kind, c.id, c.issue_key, c.artifact_id, c.author, c.created_at, v.r
    from text_matched v join public.comments c on c.id = ` + store.CanonicalUUID(`v.id`) + `
   where v.kind = 'comment' and c.deleted_at is null
  union all
  select 'ask', k.id, k.issue_key, k.artifact_id, k.author, k.created_at, v.r
    from text_matched v join public.asks k on k.id = ` + store.CanonicalUUID(`v.id`) + `
   where v.kind = 'ask'
  union all
  select 'message', m.id, m.issue_key, null::uuid, m.author, m.created_at, v.r
    from text_matched v join public.messages m on m.id = ` + store.CanonicalUUID(`v.id`) + `
   where v.kind = 'message' and m.deleted_at is null
),
`

func searchAsOfBoundedPosts(seen int) string {
	matched := store.CanonicalUUID(`v.id`)
	standing := func(kind, deleted string) string {
		arm := `  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = '` + kind + `' and ` + SearchOneProject.OfReadable("v.project_key") + `
     and ` + matched + ` is not null`
		if deleted != "" {
			arm += `
     and not exists (select from public.` + deleted + ` d where d.id = ` + matched + ` and d.deleted_at is not null)`
		}
		return arm
	}
	bound := func(kind string) string {
		return `  select '` + kind + `' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = '` + kind + `' order by w.r desc offset 0) s
              where ` + refs.VisibleKind(kind, "s.id", SearchParam(seen)) + `
              order by s.r desc limit $7) top) as r`
	}
	kept := func(kind, columns, table, alias string) string {
		return `  select w.kind, ` + columns + `, w.r
    from text_candidates w
    join public.` + table + ` ` + alias + ` on ` + alias + `.id = w.id
   where w.kind = '` + kind + `'`
	}
	return `text_standing as materialized (
` + standing("comment", "comments") + `
  union all
` + standing("ask", "") + `
  union all
` + standing("message", "messages") + `
),
text_bounds as materialized (
` + bound("comment") + `
  union all
` + bound("ask") + `
  union all
` + bound("message") + `
),
text_candidates as materialized (
  select w.kind, w.id::uuid as id, w.r
    from text_standing w join text_bounds b on b.kind = w.kind and w.r >= b.r
),
text_posts as materialized (
` + kept("comment", "c.id, c.issue_key, c.artifact_id, c.created_at", "comments", "c") + `
  union all
` + kept("ask", "k.id, k.issue_key, k.artifact_id, k.created_at", "asks", "k") + `
  union all
` + kept("message", "m.id, m.issue_key, null::uuid, m.created_at", "messages", "m") + `
),
`
}

const searchAsOfIssues = `text_issues as materialized (
  select i.key, i.project_key, i.title, i.status, i.updated_at
    from issues i
   where i.key in (select p.issue_key from text_posts p)
),
`

func SearchAsOfLiteral(versions store.TextVersions) string {
	return asof.CutAt(versions.Cut).Literal()
}

func SearchAsOfKeywordLegs(cut string, ranksFirst bool, kinds SearchKinds) string {
	posts := searchAsOfPostArms
	if ranksFirst {
		posts = searchAsOfBoundedPostArms
	}
	rank := SearchKeywordRank("v.search")
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, v.r as r
    from text_matched v join issues i on i.key = v.id, q
   where v.kind = 'issue' and not (i.key = any(q.own_keys)) and ` + SearchOneProject.OfReadable("i.project_key") +
		SearchRowFilters("i.status", "i.created_by", "i.updated_at", SearchSince) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank + `
    from q, unnest(q.own_keys) as named(key), issues i, text_versions v
   where i.key = named.key and v.kind = 'issue' and v.id = i.key and ` + SearchOneProject.OfReadable("i.project_key") +
		SearchRowFilters("i.status", "i.created_by", "i.updated_at", SearchSince) + `
     and ` + searchNamedKeyMeets(`v.search @@ q.tsq`)
	legs := JoinKeywordSearchArms(kinds, [...]string{issue, "\n" + searchAsOfDocumentLegs(cut), posts[0], posts[1], posts[2]})
	if ranksFirst && kinds&asOfPostKinds != asOfPostKinds {
		legs = "select * from (" + legs + ") kept\n  union all\n" + searchAsOfBoundedTail
	}
	return legs
}

const (
	searchAsOfCommentArm = `  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, null::uuid, c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, c.r
    from text_posts c
    left join text_issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key`
	searchAsOfAskArm = `  select 'ask' as kind, 'keyword', k.issue_key, null::uuid, null::uuid, k.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, coalesce(i.updated_at, k.created_at),
         false, k.r
    from text_posts k
    left join text_issues i on i.key = k.issue_key`
	searchAsOfMessageArm = `  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, m.r
    from text_posts m join text_issues i on i.key = m.issue_key`
)

var searchAsOfPostArms = [...]string{
	"\n" + searchAsOfCommentArm + `, q
   where c.kind = 'comment' and ` + SearchOneProject.OfOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchAsOfPostRowFilters("i.status", "c", SearchAsOfEditedAt("comments", "c.id")),
	"\n" + searchAsOfAskArm + `, q
   where k.kind = 'ask' and ($2 = '' or ` + searchAsOfAskProject + ` = $2) and ` +
		searchAsOfOwnedReadable("(k.issue_key is not null or "+SearchAsOfAskDocumentProject+" is not null)", searchAsOfAskProject, searchAsOfAskDocumentSession) +
		searchAsOfPostRowFilters("i.status", "k", SearchAsOfEditedAt("asks", "k.id")),
	"\n" + searchAsOfMessageArm + `, q
   where m.kind = 'message' and ` + SearchOneProject.OfReadable("i.project_key") +
		searchAsOfPostRowFilters("i.status", "m", SearchAsOfEditedAt("messages", "m.id")),
}

var searchAsOfBoundedPostArms = [...]string{
	"\n" + searchAsOfCommentArm + ` where c.kind = 'comment'`,
	"\n" + searchAsOfAskArm + ` where k.kind = 'ask'`,
	"\n" + searchAsOfMessageArm + ` where m.kind = 'message'`,
}

const asOfPostKinds SearchKinds = (1 << SearchCommentKind) | (1 << searchAskKind) | (1 << SearchMessageKind)

const searchAsOfBoundedTail = `  select w.kind, 'keyword', null::text, null::uuid, null::uuid, w.id, null::text,
         null::text, null::text[],
         null::text, null::text, null::text, null::text, null::text, null::timestamptz,
         false, w.r
    from text_standing w join text_bounds b on b.kind = w.kind
   where w.r < b.r`

func SearchAsOfEditedAt(table, id string) string {
	return "(select x.edited_at from " + table + " x where x.id = " + id + ")"
}

func searchAsOfWrittenSince(edited, created string) string {
	return `
     and (case when q.updated_since is null or ` + created + ` >= q.updated_since then true
               else coalesce(` + edited + `, ` + created + `) >= q.updated_since end)`
}

func searchAsOfPostRowFilters(status, post, edited string) string {
	return SearchStatusFilter(status) + searchAuthorFilter(post+".author") + searchAsOfWrittenSince(edited, post+".created_at")
}

var searchAsOfAskProject = `coalesce(i.project_key, ` + SearchAsOfAskDocumentProject + `)`

const SearchAsOfAskDocumentProject = `(
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))`

const searchAsOfAskDocumentSession = `(
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))`

func searchAsOfDocumentLegs(cut string) string {
	columns := `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + SearchKeywordRank("v.search")
	return columns + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and v.search @@ q.tsq and ` + SearchOneProject.OfReadable("p.key") + ` and v.created_at <= ` + cut +
		SearchRowFilters("i.status", "a.created_by", "v.created_at", SearchSince) + `
  union all
` + columns + `
    from document_search d
    join artifacts a on a.id = d.artifact_id
    cross join lateral (select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = a.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1) v
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and d.created_at > ` + cut + ` and v.search @@ q.tsq and ` + SearchOneProject.OfReadable("p.key") +
		SearchRowFilters("i.status", "a.created_by", "v.created_at", SearchSince)
}

var SearchAsOfTexts = `  -- At a cut, each hit's text as it stood at the cut: a document's newest version at the cut, an
  -- ask's text from the asks shadow, as the present reads it, and every other kind's version in
  -- the keyword table, which its arm matched.
  left join lateral (
    select case r.kind
      when 'document' then (select ` + versions.TextOf("v") + ` from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1)
      when 'ask' then (select ` + inboxsql.AskSearchTextOf("k") + ` from asks k where k.id = r.id::uuid)
      when 'comment' then (select ` + SearchStatusCommentBodySQL("tv.body", searchStatusStoredAuthorSQL("tv.id"), searchViewer) + `
        from text_versions tv where tv.kind = 'comment' and tv.id = r.id)
      else (select tv.body from text_versions tv where tv.kind = r.kind and tv.id = r.id)
    end as text
  ) txt on true
`

const SearchAsOfRankedPage = "ranked_page"

var SearchAsOfShown = `,
page as (
  select r.kind, r.issue_key,
         case r.kind when 'ask' then shown_ask.owner_artifact_id else r.owner_artifact_id end as owner_artifact_id,
         case r.kind when 'ask' then shown_ask.artifact_id when 'comment' then shown_comment.artifact_id else r.artifact_id end as artifact_id,
         r.id, case r.kind when 'ask' then shown_ask.block_id else r.block_id end as block_id, r.covers,
         r.issue_title, r.issue_status,
         case r.kind when 'ask' then shown_ask.owner_project else r.owner_project end as owner_project,
         case r.kind when 'ask' then shown_ask.owner_slug else r.owner_slug end as owner_slug,
         case r.kind when 'ask' then shown_ask.owner_name else r.owner_name end as owner_name,
         r.updated_at, r.score, r.own_lead
    from ` + SearchAsOfRankedPage + ` r
    left join lateral (
      select case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
             coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `) as artifact_id,
             ` + AskBlockNodeSQL + ` as block_id,
             p.key as owner_project, a.slug as owner_slug, a.name as owner_name
        from asks k
        left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
        left join projects p on p.key = a.project_key
       where r.kind = 'ask' and k.id = ` + store.CanonicalUUID(`r.id`) + `
      offset 0
    ) shown_ask on true
    left join lateral (
      select coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid) as artifact_id
        from comments c
       where r.kind = 'comment' and c.id = ` + store.CanonicalUUID(`r.id`) + `
      offset 0
    ) shown_comment on true
)`

func SearchAsOfQuery(versions store.TextVersions, ranksFirst bool, kinds SearchKinds) string {
	return SearchAsOfKeywordQuery(versions, ranksFirst, kinds, false)
}

func SearchAsOfKeywordQuery(versions store.TextVersions, ranksFirst bool, kinds SearchKinds, inline bool) string {
	return SearchQOpener(9, inline) + SearchAsOfVersions(versions, ranksFirst, SearchSeenParam, kinds) +
		SearchQueryBodyReading(SearchAsOfKeywordLegs(SearchAsOfLiteral(versions), ranksFirst, kinds.CandidateKinds()), SearchFusedSQL, kinds.Exclusion(), SearchAsOfTexts, SearchAsOfShown, SearchSeenParam)
}

func SearchAsOfMeaningScopedQuery(versions store.TextVersions, ranksFirst bool, kinds SearchKinds) string {
	return SearchAsOfMeaningQueryWalking(versions, ranksFirst, MeaningOneProject, kinds)
}

func SearchAsOfMeaningQueryWalking(versions store.TextVersions, ranksFirst bool, scope MeaningProjectScope, kinds SearchKinds) string {
	return SearchQOpener(12, true) + SearchAsOfVersions(versions, ranksFirst, SearchMeaningSeenParam, kinds) +
		searchAsOfMeaningBody(SearchAsOfLiteral(versions), ranksFirst, scope, kinds.Exclusion(), SearchMeaningSeenParam, kinds.CandidateKinds())
}

func searchAsOfMeaningBody(cut string, ranksFirst bool, scope MeaningProjectScope, exclude string, seen int, kinds SearchKinds) string {
	project := MeaningOneProjectJoined.CandidateProject
	issueThen := searchAsOfIssueThen(cut, "key", "project_key", "title", "status", "created_by", "updated_at")
	issue := `meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + searchAsOfWindows("issue", cut, `e.id`, scope, "", SearchAsOfVisibleItem("issue", "e.id", seen),
		`jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)`, `
                from (
                  with issue_row as materialized (
                    select i.key, i.title, i.status, i.updated_at, present_issue.title as present_title
                      from public.issues present_issue`+issueThen+`, q
                     where present_issue.key = e.id`+
			project("i.project_key")+" and "+searchReadable("i.project_key")+SearchRowFilters("i.status", "i.created_by", "i.updated_at", SearchSince)+`
                  )
                  select * from issue_row
                ) i
                join `+SearchAsOfVersionAt("issue", "i.key", "n.body, n.spec_artifact_id, n.spec_version", cut)+` on v.body = i.present_title
                left join public.artifacts present_spec on present_spec.issue_key = i.key and present_spec.is_primary
               where v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)`, "limit $7") + `
),
` + SearchMeaningIssueProjection
	askProject := " and " + SearchAsOfAsksOfEveryProject
	messageProject := project(SearchAsOfIssueProject("m.issue_key"))
	if scope == MeaningOneProject {
		askProject, messageProject = " and "+SearchAsOfAsksOfProject, " and "+SearchAsOfMessagesOfProject
	}
	ask := searchAsOfKeptIssues("ask", cut, `w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name`,
		searchAsOfPostWindows("ask_part", cut, "k.id", scope,
			SearchAsOfVisibleItem("ask", WindowItemUUIDOf("x")+"::text", seen),
			`jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)`, `
                from public.asks k
                join `+SearchAsOfVersionThen("ask", "k", cut)+`
                  on v.body = k.question || ' ' || ask_search_suffix(k.options, k.answer), q
               where `+SearchAsOfVisibleItem("ask", "k.id::text", seen)+askProject+" and "+searchAsOfOwnedReadable("(v.project_key is not null)", "v.project_key", searchAsOfAskSessionNow)+searchAuthorFilter("k.author"),
			searchAsOfAskWindowProject(cut, scope)+SearchAsOfPostFilters("asks", cut), SearchWindowLimit)) + `,
` + SearchMeaningAskProjection
	message := searchAsOfKeptIssues("message", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers`,
		searchAsOfPostWindows("message_block", cut, "m.id", scope,
			SearchAsOfVisibleItem("message", WindowItemUUIDOf("x")+"::text", seen),
			`jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)`, `
                from public.messages m
                join `+SearchAsOfVersionThen("message", "m", cut)+` on v.body = m.body, q
               where m.deleted_at is null and m.created_at <= `+cut+`
                 and `+SearchAsOfVisibleItem("message", "m.id::text", seen)+messageProject+" and "+searchAsOfReadable("v.project_key")+searchAuthorFilter("m.author"),
			SearchAsOfEntryIssueAtCut(cut)+SearchAsOfPostFilters("messages", cut), SearchWindowLimit)) + `,
` + SearchMeaningMessageProjection
	arms := kinds | SearchMeaningUnindexedKinds
	return JoinMeaningSearchArms(arms, [...]string{issue, "", "", ask, message}) +
		SearchMeaningRankedPage(SearchAsOfKeywordLegs(cut, ranksFirst, kinds), SearchFusedSQL, exclude, SearchAsOfTexts, SearchAsOfShown, seen, arms)
}

func searchAsOfWindows(kind, cut, item string, scope MeaningProjectScope, windowFilter, visible, kept, check, limit string) string {
	walk := ""
	if scope == MeaningOneProject {
		walk = " and x.project_key = $2"
	}
	if windowFilter != "" {
		walk += " and " + windowFilter
	}
	windows := `
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = '` + kind + `' and x.embedding is not null and x.model = $11 and x.embedded_at <= ` + cut + walk + `
               order by x.embedding <=> $9::vector
              offset 0`
	return `(
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, ` + item + ` as item, e.distance,
                 case when ` + visible + ` then (select ` + kept + check + `
                   limit 1) end as kept
            from (` + windows + `
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       ` + limit + `
    ) w`
}

func SearchAsOfVisibleItem(kind, id string, seen int) string {
	return id + ` not in (
                   select item_node.id from graph_nodes item_node
                    where ` + searchAsOfHiddenNode(kind, seen) + `)`
}

func searchAsOfHiddenNode(kind string, seen int) string {
	return `item_node.kind = '` + kind + `' and ` + refs.MayBeRefusedRow(kind, "item_node") + `
                      and not ` + refs.VisibleKindRow(kind, "item_node", SearchParam(seen))
}

func searchAsOfPostWindows(kind, cut, key string, scope MeaningProjectScope, windowFilter, kept, check, held, limit string) string {
	return `(
      with item_tests as materialized (
        select jsonb_object_agg(` + key + `::text, ` + kept + `) as kept` + check + `
      )
      select w.window_id, w.covers, w.item, w.distance, w.kept
        from ` + searchAsOfWindows(kind, cut, WindowItemUUID, scope, windowFilter, "true", "entry.kept", `
                  from (select (select t.kept from item_tests t) -> (`+WindowItemUUID+`)::text as kept offset 0) entry, q
                 where case when entry.kept is null then false else `+held+` end`, limit) + `
    ) w`
}

const (
	searchAsOfEntryIssue     = `(entry.kept->>'issue_key')`
	searchAsOfEntryCreatedAt = `(entry.kept->>'created_at')::timestamptz`
)

func SearchAsOfEntryIssueAtCut(cut string) string {
	return asof.IssueAtCut(searchAsOfEntryIssue, cut)
}

func searchAsOfAskWindowProject(cut string, scope MeaningProjectScope) string {
	issueProject := "true"
	if scope != MeaningOneProject {
		issueProject = SearchAsOfIssueProject(searchAsOfEntryIssue) + " = $2"
	}
	return `(case when ` + searchAsOfEntryIssue + ` is null or $2 = '' then true
                       when ` + SearchAsOfEntryIssueAtCut(cut) + ` then ` + issueProject + `
                       else (select ` + SearchAsOfAskDocumentProject + ` = $2 from public.asks k where k.id = ` + WindowItemUUID + `)
                  end)`
}

func SearchAsOfIssueProject(key string) string {
	return "(select present_issue.project_key from public.issues present_issue where present_issue.key = " + key + ")"
}

var searchSeesEveryProject = `(select ` + access.EveryProjectClause(searchViewer) + `)`

func searchAsOfReadable(project string) string {
	return SearchPlanNeutral(`(case when ` + searchSeesEveryProject + ` then true else ` + searchReadable(project) + ` end)`)
}

func searchAsOfOwnedReadable(owned, project, session string) string {
	return SearchPlanNeutral(`(case when ` + owned + ` then ` + searchAsOfReadable(project) +
		` else ` + access.OwnedRowClause("null::text", session, searchViewer) + ` end)`)
}

const searchAsOfAskSessionNow = `(select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))`

const searchAsOfProjectIssues = `(select present_issue.key from public.issues present_issue where present_issue.project_key = $2)`

const (
	SearchAsOfAsksOfProject = `($2 = '' or k.issue_key in ` + searchAsOfProjectIssues + `
                   or case when k.issue_key is null then ` + SearchAsOfAskDocumentProject + ` = $2 end)`
	SearchAsOfMessagesOfProject = `($2 = '' or m.issue_key in ` + searchAsOfProjectIssues + `)`
)

var SearchAsOfAsksOfEveryProject = `($2 = '' or coalesce(` + SearchAsOfIssueProject("k.issue_key") + `, ` + SearchAsOfAskDocumentProject + `) = $2
                   or case when k.issue_key is not null then ` + searchAsOfAskBlockProject + ` = $2 end)`

const searchAsOfAskBlockProject = `(select present_block.project_key from public.artifacts present_block where present_block.id = k.block_artifact_id)`

func SearchAsOfIssueStatus(present, cut string) string {
	return `(case when ` + asof.IssueUnchangedAfter(present, cut) + ` then ` + present + `.status
                   else (select x.status from issues x where x.key = ` + present + `.key) end)`
}

func SearchAsOfIssueStatusOf(key, cut string) string {
	return "(select " + SearchAsOfIssueStatus("present_issue", cut) +
		" from public.issues present_issue where present_issue.key = " + key + ")"
}

func SearchAsOfPostFilters(table, cut string) string {
	return SearchStatusFilter(SearchAsOfIssueStatusOf(searchAsOfEntryIssue, cut)) +
		searchAsOfWrittenSince(SearchAsOfEditedAt(table, WindowItemUUID), searchAsOfEntryCreatedAt)
}

func searchAsOfKeptIssues(arm, cut, columns, walk string) string {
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
		searchAsOfIssueThen(cut, "key", "title", "status", "updated_at") + `
  )
  select ` + columns + `, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from ` + walked + ` w
    left join ` + issues + ` i on i.key = w.kept->>'issue_key'
)`
}

func searchAsOfIssueThen(cut string, columns ...string) string {
	now := make([]string, len(columns))
	then := make([]string, len(columns))
	for index, column := range columns {
		now[index] = "present_issue." + column
		then[index] = "x." + column
	}
	return `
                cross join lateral (select ` + asof.IssueUnchangedAfter("present_issue", cut) + ` as unchanged offset 0) i_unchanged
                cross join lateral (
                  select ` + strings.Join(now, ", ") + ` where i_unchanged.unchanged
                  union all
                  select ` + strings.Join(then, ", ") + ` from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i`
}

func SearchAsOfVersionThen(kind, post, cut string) string {
	return SearchAsOfVersionAt(kind, post+".id::text", "n.body, n.project_key", cut)
}

func SearchAsOfVersionAt(kind, id, columns, cut string) string {
	return `lateral (
                  select ` + columns + ` from public.search_text_versions n
                   where n.kind = '` + kind + `' and n.id = ` + id + ` and n.started_at <= ` + cut + `
                   order by n.event_seq desc limit 1
                ) v`
}
