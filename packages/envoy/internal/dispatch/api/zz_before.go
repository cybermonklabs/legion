package api

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"net/http"
	"strconv"
	"strings"
)

func zzBefore_searchAsOfVersions(versions store.TextVersions, ranksFirst bool, seen int, kinds searchKinds) string {
	columns, posts := "v.kind, v.id, ", zzBefore_searchAsOfPosts
	if ranksFirst {
		columns, posts = "v.kind, v.id, v.issue_key, v.project_key, ", zzBefore_searchAsOfBoundedPosts(seen)
	}
	onlyKinds := ""
	if exclude := kinds.exclusionOn("v.kind"); exclude != "" {
		onlyKinds = " and not (" + exclude + ")"
	}
	projection, ordinary, projected := "", "", ""
	if kinds&(1<<searchCommentKind) == 0 {
		projection = zzBefore_searchAsOfProjectedStatusComments(zzBefore_searchAsOfLiteral(versions))
		ordinary = " and (v.kind <> 'comment' or v.id not in (select id from status_comment_versions))"
		projected = "\n  union all\n  " + "select " + columns + searchKeywordRank("v.search") + ` as r
    from status_comment_versions v, q where v.search @@ q.tsq`
	}
	matched := "select " + columns + searchKeywordRank("v.search") + " as r"
	return "text_versions as not materialized " + versions.SQL() + ",\n" + projection +
		"text_matched as materialized (\n" +
		"  " + matched + "\n" +
		"    from (select " + columns + "v.search from text_versions v, q\n" +
		"           where " + zzBefore_searchAsOfQueryTree + " <> 'T' and v.match_search @@ " + zzBefore_searchAsOfQueryWords + onlyKinds + ordinary + "\n" +
		"          offset 0) v, q\n" +
		"   where v.search @@ q.tsq\n" +
		"  union all\n" +
		"  " + matched + "\n" +
		"    from (select " + columns + "v.search from text_versions v, q\n" +
		"           where " + zzBefore_searchAsOfQueryTree + " = 'T'" + onlyKinds + ordinary + "\n" +
		"          offset 0) v, q\n" +
		"   where v.search @@ q.tsq" + projected + "\n" +
		"),\n" + posts + zzBefore_searchAsOfIssues
}

func zzBefore_searchAsOfProjectedStatusComments(cut string) string {
	return `status_comment_versions as materialized (
  select 'comment'::text as kind, c.id::text as id, c.issue_key, v.project_key,
         ` + searchStatusCommentVectorSQL(searchStatusProjectedBodySQL("v.body", searchViewer)) + ` as search
    from public.comments c
   cross join ` + zzBefore_searchAsOfVersionAt("comment", "c.id::text", "n.body, n.project_key", cut) + `
   where ` + searchStatusProjectFilterSQL(searchViewer) + `
     and c.deleted_at is null and ` + searchStatusCommentAuthorSQL("c.author") + `
),
`
}

const zzBefore_searchAsOfQueryTree = `(select querytree(q.tsq) from q)`

const zzBefore_searchAsOfQueryWords = `regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery`

var zzBefore_searchAsOfPosts = `text_posts as materialized (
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

func zzBefore_searchAsOfBoundedPosts(seen int) string {
	matched := store.CanonicalUUID(`v.id`)
	readable := func(kind string) string {
		project := searchOneProject.ofReadable("v.project_key")
		if kind == "message" {
			return project
		}
		table, artifact := "comments", "owned_post.artifact_id"
		if kind == "ask" {
			table, artifact = "asks", "coalesce(owned_post.artifact_id, owned_post.block_artifact_id)"
		}
		return `(case when v.issue_key is not null then ` + project + `
       else exists (
         select from public.` + table + ` owned_post
         left join public.issues owned_issue on owned_issue.key = owned_post.issue_key
         left join public.artifacts owned_file on owned_file.id = ` + artifact + `
          where owned_post.id = ` + matched + `
            and ` + searchOneProject.ofOwnedReadable("coalesce(owned_issue.project_key, owned_file.project_key)", "owned_file.session_id") + `
          offset 0) end)`
	}
	standing := func(kind, deleted string) string {
		arm := `  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = '` + kind + `' and ` + readable(kind) + `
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
              where ` + refs.VisibleKind(kind, "s.id", searchParam(seen)) + `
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

const zzBefore_searchAsOfIssues = `text_issues as materialized (
  select i.key, i.project_key, i.title, i.status, i.updated_at
    from issues i
   where i.key in (select p.issue_key from text_posts p)
),
`

func zzBefore_searchAsOfLiteral(versions store.TextVersions) string {
	return asof.CutAt(versions.Cut).Literal()
}

func zzBefore_searchAsOfKeywordLegs(cut string, ranksFirst bool, kinds searchKinds) string {
	posts := zzBefore_searchAsOfPostArms
	if ranksFirst {
		posts = zzBefore_searchAsOfBoundedPostArms
	}
	rank := searchKeywordRank("v.search")
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, v.r as r
    from text_matched v join issues i on i.key = v.id, q
   where v.kind = 'issue' and not (i.key = any(q.own_keys)) and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank + `
    from q, unnest(q.own_keys) as named(key), issues i, text_versions v
   where i.key = named.key and v.kind = 'issue' and v.id = i.key and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince) + `
     and ` + searchNamedKeyMeets(`v.search @@ q.tsq`)
	legs := joinKeywordSearchArms(kinds, [...]string{issue, "\n" + zzBefore_searchAsOfDocumentLegs(cut), posts[0], posts[1], posts[2]})
	if ranksFirst && kinds&zzBefore_asOfPostKinds != zzBefore_asOfPostKinds {
		legs = "select * from (" + legs + ") kept\n  union all\n" + zzBefore_searchAsOfBoundedTail
	}
	return legs
}

const (
	zzBefore_searchAsOfCommentArm = `  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, null::uuid, c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, c.r
    from text_posts c
    left join text_issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key`
	zzBefore_searchAsOfAskArm = `  select 'ask' as kind, 'keyword', k.issue_key, null::uuid, null::uuid, k.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, coalesce(i.updated_at, k.created_at),
         false, k.r
    from text_posts k
    left join text_issues i on i.key = k.issue_key`
	zzBefore_searchAsOfMessageArm = `  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, m.r
    from text_posts m join text_issues i on i.key = m.issue_key`
)

var zzBefore_searchAsOfPostArms = [...]string{
	"\n" + zzBefore_searchAsOfCommentArm + `, q
   where c.kind = 'comment' and ` + searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		zzBefore_searchAsOfPostRowFilters("i.status", "c", zzBefore_searchAsOfEditedAt("comments", "c.id")),
	"\n" + zzBefore_searchAsOfAskArm + `, q
   where k.kind = 'ask' and ($2 = '' or ` + zzBefore_searchAsOfAskProject + ` = $2) and ` +
		zzBefore_searchAsOfOwnedReadable("(k.issue_key is not null or "+zzBefore_searchAsOfAskDocumentProject+" is not null)", zzBefore_searchAsOfAskProject, zzBefore_searchAsOfAskDocumentSession) +
		zzBefore_searchAsOfPostRowFilters("i.status", "k", zzBefore_searchAsOfEditedAt("asks", "k.id")),
	"\n" + zzBefore_searchAsOfMessageArm + `, q
   where m.kind = 'message' and ` + searchOneProject.ofReadable("i.project_key") +
		zzBefore_searchAsOfPostRowFilters("i.status", "m", zzBefore_searchAsOfEditedAt("messages", "m.id")),
}

var zzBefore_searchAsOfBoundedPostArms = [...]string{
	"\n" + zzBefore_searchAsOfCommentArm + ` where c.kind = 'comment'`,
	"\n" + zzBefore_searchAsOfAskArm + ` where k.kind = 'ask'`,
	"\n" + zzBefore_searchAsOfMessageArm + ` where m.kind = 'message'`,
}

const zzBefore_asOfPostKinds searchKinds = (1 << searchCommentKind) | (1 << searchAskKind) | (1 << searchMessageKind)
const zzBefore_searchAsOfBoundedTail = `  select w.kind, 'keyword', null::text, null::uuid, null::uuid, w.id, null::text,
         null::text, null::text[],
         null::text, null::text, null::text, null::text, null::text, null::timestamptz,
         false, w.r
    from text_standing w join text_bounds b on b.kind = w.kind
   where w.r < b.r`

func zzBefore_searchAsOfEditedAt(table, id string) string {
	return "(select x.edited_at from " + table + " x where x.id = " + id + ")"
}

func zzBefore_searchAsOfPostFilters(table, post, cut string) string {
	return searchStatusFilter(zzBefore_searchAsOfIssueStatusOf(post+".issue_key", cut)) + `
                 and (case when q.updated_since is null or ` + post + `.created_at >= q.updated_since then true
                           when ` + post + `.edited_at >= q.updated_since then ` + zzBefore_searchAsOfEditedAt(table, post+".id") + ` >= q.updated_since
                           else false end)`
}

func zzBefore_searchAsOfPostRowFilters(status, post, edited string) string {
	return searchStatusFilter(status) + searchAuthorFilter(post+".author") + `
     and (case when q.updated_since is null or ` + post + `.created_at >= q.updated_since then true
               else coalesce(` + edited + `, ` + post + `.created_at) >= q.updated_since end)`
}

var zzBefore_searchAsOfAskProject = `coalesce(i.project_key, ` + zzBefore_searchAsOfAskDocumentProject + `)`

const zzBefore_searchAsOfAskDocumentProject = `(
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))`

const zzBefore_searchAsOfAskDocumentSession = `(
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))`

func zzBefore_searchAsOfDocumentLegs(cut string) string {
	columns := `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + searchKeywordRank("v.search")
	return columns + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + ` and v.created_at <= ` + cut +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince) + `
  union all
` + columns + `
    from q cross join document_search d
    join artifacts a on a.id = d.artifact_id
    cross join lateral (select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = a.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1) v
    left join lateral (select x.* from issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0) i on true
    join projects p on p.key = a.project_key
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and d.created_at > ` + cut + ` and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince)
}

var zzBefore_searchAsOfTexts = `  -- At a cut, each hit's text as it stood at the cut: a document's newest version at the cut, an
  -- ask's text from the asks shadow, as the present reads it, and every other kind's version in
  -- the keyword table, which its arm matched. offset 0 keeps the block one plan: without it
  -- Postgres copies the block to each mention of txt.text, and plans each copy and all it reads.
  left join lateral (
    select case r.kind
      when 'document' then (select ` + versions.TextOf("v") + ` from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1)
      when 'ask' then (select ` + askSearchTextOf("k") + ` from asks k where k.id = r.id::uuid)
      when 'comment' then (select ` + searchStatusCommentBodySQL("tv.body", searchStatusStoredAuthorSQL("tv.id"), searchViewer) + `
        from text_versions tv where tv.kind = 'comment' and tv.id = r.id)
      else (select tv.body from text_versions tv where tv.kind = r.kind and tv.id = r.id)
    end as text
    offset 0
  ) txt on true
`

const zzBefore_searchAsOfRankedPage = "ranked_page"

var zzBefore_searchAsOfShown = `,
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
    from ` + zzBefore_searchAsOfRankedPage + ` r
    left join lateral (
      select case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
             coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `) as artifact_id,
             ` + askBlockNodeSQL + ` as block_id,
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

func zzBefore_searchAsOfQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) string {
	return zzBefore_searchAsOfKeywordQuery(versions, ranksFirst, kinds, false)
}

func zzBefore_searchAsOfKeywordQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds, inline bool) string {
	return searchQOpener(9, inline) + zzBefore_searchAsOfVersions(versions, ranksFirst, searchSeenParam, kinds) +
		searchQueryBodyReading(zzBefore_searchAsOfKeywordLegs(zzBefore_searchAsOfLiteral(versions), ranksFirst, kinds.candidateKinds()), searchFusedSQL, kinds.exclusion(), zzBefore_searchAsOfTexts, zzBefore_searchAsOfShown, searchSeenParam)
}

func zzBefore_searchAsOfMeaningQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) string {
	return zzBefore_searchAsOfMeaningQueryComparing(versions, ranksFirst, meaningEveryProject, 0, kinds)
}

func zzBefore_searchAsOfMeaningScopedQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds) string {
	return zzBefore_searchAsOfMeaningQueryComparing(versions, ranksFirst, meaningOneProject, 0, kinds)
}

const (
	zzBefore_searchNearestByIndex = "x.embedding <=> $9::vector"
	zzBefore_searchNearestOfAll   = "(x.embedding <=> $9::vector) + 0"
)

func zzBefore_searchNearest(whole searchKinds, kind int) string {
	if whole&(1<<kind) != 0 {
		return zzBefore_searchNearestOfAll
	}
	return zzBefore_searchNearestByIndex
}

func zzBefore_searchAsOfMeaningQueryComparing(versions store.TextVersions, ranksFirst bool, scope meaningProjectScope, whole, kinds searchKinds) string {
	return searchQOpener(12, true) + zzBefore_searchAsOfVersions(versions, ranksFirst, searchMeaningSeenParam, kinds) +
		zzBefore_searchAsOfMeaningBody(zzBefore_searchAsOfLiteral(versions), ranksFirst, scope, whole, kinds.exclusion(), searchMeaningSeenParam, kinds.candidateKinds())
}

func zzBefore_searchAsOfMeaningBody(cut string, ranksFirst bool, scope meaningProjectScope, whole searchKinds, exclude string, seen int, kinds searchKinds) string {
	project := meaningOneProjectJoined.candidateProject
	issueThen := zzBefore_searchAsOfIssueThen(cut, "key", "project_key", "title", "status", "created_by", "updated_at")
	issue := `meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from ` + zzBefore_searchAsOfWindows("issue", cut, `e.id`, scope, zzBefore_searchNearest(whole, searchIssueKind), "", zzBefore_searchAsOfVisibleItem("issue", "e.id", seen),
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
                join `+zzBefore_searchAsOfVersionAt("issue", "i.key", "n.body, n.spec_artifact_id, n.spec_version", cut)+` on v.body = i.present_title
                left join public.artifacts present_spec on present_spec.issue_key = i.key and present_spec.is_primary
               where v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)`, "limit $7") + `
),
` + searchMeaningIssueProjection
	askProject := zzBefore_searchAsOfAsksOfEveryProject
	if scope == meaningOneProject {
		askProject = zzBefore_searchAsOfAsksOfProject
	}
	ask := zzBefore_searchAsOfKeptIssues("ask", cut, `w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name`,
		zzBefore_searchAsOfPostWindows("ask_part", cut, scope, zzBefore_searchNearest(whole, searchAskKind),
			zzBefore_searchAsOfVisibleItem("ask", windowItemUUIDOf("x")+"::text", seen), `
                select jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)
                from public.asks k
                join `+zzBefore_searchAsOfVersionThen("ask", "k", cut)+`
                  on v.body = k.question || ' ' || ask_search_suffix(k.options, k.answer), q
               where k.id = `+windowItemUUID+` and `+askProject+" and "+zzBefore_searchAsOfOwnedReadable("(k.issue_key is not null or "+zzBefore_searchAsOfAskSessionNow+" is null)", "v.project_key", zzBefore_searchAsOfAskSessionNow)+searchAuthorFilter("k.author")+zzBefore_searchAsOfPostFilters("asks", "k", cut),
			zzBefore_searchAsOfAskWindowProject(cut, scope), searchWindowLimit)) + `,
` + searchMeaningAskProjection
	message := zzBefore_searchAsOfKeptIssues("message", cut, `w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers`,
		zzBefore_searchAsOfPostWindows("message_block", cut, scope, zzBefore_searchNearest(whole, searchMessageKind),
			zzBefore_searchAsOfVisibleItem("message", windowItemUUIDOf("x")+"::text", seen), `
                select jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)
                from public.messages m
                join `+zzBefore_searchAsOfVersionThen("message", "m", cut)+` on v.body = m.body, q
               where m.id = `+windowItemUUID+` and m.deleted_at is null and m.created_at <= `+cut+`
                 `+project(zzBefore_searchAsOfIssueProject("m.issue_key"))+" and "+zzBefore_searchAsOfReadable("v.project_key")+searchAuthorFilter("m.author")+zzBefore_searchAsOfPostFilters("messages", "m", cut),
			zzBefore_searchAsOfEntryIssueAtCut(cut), searchWindowLimit)) + `,
` + searchMeaningMessageProjection
	arms := kinds | searchMeaningUnindexedKinds
	return joinMeaningSearchArms(arms, [...]string{issue, "", "", ask, message}) +
		searchMeaningRankedPage(zzBefore_searchAsOfKeywordLegs(cut, ranksFirst, kinds), searchFusedSQL, exclude, zzBefore_searchAsOfTexts, zzBefore_searchAsOfShown, seen, arms)
}

func zzBefore_searchAsOfWindows(kind, cut, item string, scope meaningProjectScope, nearest, windowFilter, visible, kept, check, limit string) string {
	walk := ""
	if scope == meaningOneProject {
		walk = " and x.project_key = $2"
	}
	if windowFilter != "" {
		walk += " and " + windowFilter
	}
	windows := `
              select x.id, x.covers, ` + nearest + ` as distance
                from embeddings x
               where x.kind = '` + kind + `' and x.embedding is not null and x.model = $11 and x.embedded_at <= ` + cut + walk + `
               order by ` + nearest + `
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

const zzBefore_searchWholeTexts = 32_000

func zzBefore_searchAsOfFewTexts(cut string, kinds searchKinds) string {
	few := func(kind int, texts string) string {
		if kinds&(1<<kind) != 0 {
			return "0"
		}
		within := func(then string) string {
			return "(select count(*) from (select from embeddings x where x.kind = '" + texts + "' and x.project_key = $1" + then + " limit $2 + 1) held) <= $2"
		}
		return "case when " + within("") + " or " + within(" and x.embedding is not null and x.model = $3 and x.embedded_at <= "+cut) + " then " + strconv.Itoa(1<<kind) + " else 0 end"
	}
	return "select " + few(searchIssueKind, "issue") + " + " + few(searchAskKind, "ask_part") + " + " + few(searchMessageKind, "message_block")
}

func zzBefore_searchAsOfVisibleItem(kind, id string, seen int) string {
	return id + ` not in (
                   select item_node.id from graph_nodes item_node
                    where ` + zzBefore_searchAsOfHiddenNode(kind, seen) + `)`
}

func zzBefore_searchAsOfHiddenNode(kind string, seen int) string {
	return `item_node.kind = '` + kind + `' and ` + refs.MayBeRefusedRow(kind, "item_node") + `
                      and not ` + refs.VisibleKindRow(kind, "item_node", searchParam(seen))
}

func zzBefore_searchAsOfPostWindows(kind, cut string, scope meaningProjectScope, nearest, windowFilter, item, held, limit string) string {
	return zzBefore_searchAsOfWindows(kind, cut, windowItemUUID, scope, nearest, windowFilter, "true", "entry.kept", `
                  from (select (`+item+`
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else `+held+` end`, limit)
}

const zzBefore_searchAsOfEntryIssue = `(entry.kept->>'issue_key')`

func zzBefore_searchAsOfEntryIssueAtCut(cut string) string {
	return asof.IssueAtCut(zzBefore_searchAsOfEntryIssue, cut)
}

func zzBefore_searchAsOfAskWindowProject(cut string, scope meaningProjectScope) string {
	issueProject := "true"
	if scope != meaningOneProject {
		issueProject = zzBefore_searchAsOfIssueProject(zzBefore_searchAsOfEntryIssue) + " = $2"
	}
	return `(case when ` + zzBefore_searchAsOfEntryIssue + ` is null or $2 = '' then true
                       when ` + zzBefore_searchAsOfEntryIssueAtCut(cut) + ` then ` + issueProject + `
                       else (select ` + zzBefore_searchAsOfAskDocumentProject + ` = $2 from public.asks k where k.id = ` + windowItemUUID + `)
                  end)`
}

func zzBefore_searchAsOfIssueProject(key string) string {
	return "(select present_issue.project_key from public.issues present_issue where present_issue.key = " + key + ")"
}

var zzBefore_searchSeesEveryProject = `(select ` + access.EveryProjectClause(searchViewer) + `)`

func zzBefore_searchAsOfReadable(project string) string {
	return searchPlanNeutral(`(case when ` + zzBefore_searchSeesEveryProject + ` then true else ` + searchReadable(project) + ` end)`)
}

func zzBefore_searchAsOfOwnedReadable(owned, project, session string) string {
	return searchPlanNeutral(`(case when ` + owned + ` then ` + zzBefore_searchAsOfReadable(project) +
		` else ` + access.OwnedRowClause("null::text", session, searchViewer) + ` end)`)
}

const zzBefore_searchAsOfAskSessionNow = `(select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))`

var zzBefore_searchAsOfAsksOfProject = `($2 = '' or ` + zzBefore_searchAsOfIssueProject("k.issue_key") + ` = $2
                   or case when k.issue_key is null then ` + zzBefore_searchAsOfAskDocumentProject + ` = $2 end)`

var zzBefore_searchAsOfAsksOfEveryProject = `($2 = '' or coalesce(` + zzBefore_searchAsOfIssueProject("k.issue_key") + `, ` + zzBefore_searchAsOfAskDocumentProject + `) = $2
                   or case when k.issue_key is not null then ` + zzBefore_searchAsOfAskBlockProject + ` = $2 end)`

const zzBefore_searchAsOfAskBlockProject = `(select present_block.project_key from public.artifacts present_block where present_block.id = k.block_artifact_id)`

func zzBefore_searchAsOfIssueStatus(present, cut string) string {
	return `(case when ` + asof.IssueUnchangedAfter(present, cut) + ` then ` + present + `.status
                   else (select x.status from issues x where x.key = ` + present + `.key) end)`
}

func zzBefore_searchAsOfIssueStatusOf(key, cut string) string {
	return "(select " + zzBefore_searchAsOfIssueStatus("present_issue", cut) +
		" from public.issues present_issue where present_issue.key = " + key + ")"
}

func zzBefore_searchAsOfKeptIssues(arm, cut, columns, walk string) string {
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
		zzBefore_searchAsOfIssueThen(cut, "key", "title", "status", "updated_at") + `
  )
  select ` + columns + `, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from ` + walked + ` w
    left join ` + issues + ` i on i.key = w.kept->>'issue_key'
)`
}

func zzBefore_searchAsOfIssueThen(cut string, columns ...string) string {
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

func zzBefore_searchAsOfVersionThen(kind, post, cut string) string {
	return zzBefore_searchAsOfVersionAt(kind, post+".id::text", "n.body, n.project_key", cut)
}

func zzBefore_searchAsOfVersionAt(kind, id, columns, cut string) string {
	return `lateral (
                  select ` + columns + ` from public.search_text_versions n
                   where n.kind = '` + kind + `' and n.id = ` + id + ` and n.started_at <= ` + cut + `
                   order by n.event_seq desc limit 1
                ) v`
}

const zzBefore_searchAskBlocksMovedStatement = `select k.id::text from asks k
	where k.id = any($1::uuid[]) and k.block_artifact_id is not null and k.block_id is not null
	  and (select max(n.number) from artifact_versions n where n.artifact_id = k.block_artifact_id)
	      is distinct from (select max(p.number) from public.artifact_versions p where p.artifact_id = k.block_artifact_id)`

func zzBefore_writeSearchNotFilled(w http.ResponseWriter, r *http.Request, cut asof.Cut, refusal *store.TextVersionsNotReachedError) {
	if !refusal.Reached {
		writeError(w, r, apicode.AsOfSearchNotFilled,
			"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached no time yet; search again later")
		return
	}
	reach := asof.CutAt(refusal.Reach).String()
	w.Header().Set(contracts.DispatchAsOfFilledThroughHeader, reach)
	writeError(w, r, apicode.AsOfSearchNotFilled,
		"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached "+reach+
			" only; search at "+reach+" or before, or search again later")
}
