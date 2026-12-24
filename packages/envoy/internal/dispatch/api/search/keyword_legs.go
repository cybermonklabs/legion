package search

import "github.com/sjawhar/envoy/internal/dispatch/store"

func KeywordLegs(rank func(searchColumn string) string) string {
	return buildSearchKeywordLegs(rank, SearchOneProject, SearchSince, 0)
}

func buildSearchKeywordLegs(rank func(string) string, projects SearchProjectScope, window SearchWindow, kinds SearchKinds) string {
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + rank("i.search") + ` as r
    from issues i, q
   where i.search @@ q.tsq and not (i.key = any(q.own_keys)) and ` + projects.OfReadable("i.project_key") +
		SearchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank("i.search") + `
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + projects.OfReadable("i.project_key") +
		SearchRowFilters("i.status", "i.created_by", "i.updated_at", window)
	document := searchDocumentKeywordLegIn(rank, projects, window)
	commentLeg := func(from, vector, match string) string {
		return `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + rank(vector) + `
    from ` + from + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where ` + match + ` and ` + projects.OfOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
			SearchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window)
	}
	projectStatus := searchStatusProjectFilterSQL(searchViewer) + " and " + SearchStatusCommentAuthorSQL("c.author")
	comment := commentLeg("comments c", "c.search", "c.search @@ q.tsq and not ("+projectStatus+")") +
		"\n  union all" + commentLeg(`(select c.*, `+
		searchStatusCommentVectorSQL(searchStatusProjectedBodySQL("c.body", searchViewer))+` as visible_search
                   from comments c where `+projectStatus+` offset 0) c`,
		"c.visible_search", "c.visible_search @@ q.tsq")
	ask := `
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + AskBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, ` + rank("k.search") + `
    from asks k
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where k.search @@ q.tsq and ` + projects.OfOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		SearchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window)
	message := `
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, ` + rank("m.search") + `
    from messages m join issues i on i.key = m.issue_key, q
   where m.search @@ q.tsq and ` + projects.OfReadable("i.project_key") +
		SearchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window)
	return JoinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message})
}

func searchDocumentKeywordLegIn(rank func(searchColumn string) string, projects SearchProjectScope, window SearchWindow) string {
	return `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + rank("v.search") + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null) and v.search @@ q.tsq and ` + projects.OfReadable("p.key") +
		SearchRowFilters("i.status", "a.created_by", "v.created_at", window)
}
