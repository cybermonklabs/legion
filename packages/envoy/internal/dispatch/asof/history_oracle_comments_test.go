package asof_test

// oldShadowComments is commentsShadow, and the type lists it reads, as asof/shadows_posts.go held
// them at eb5d2a84 (history_oracle_test.go).

var commentStateTypes = []string{
	"comment.created", "comment.answered", "comment.edited", "comment.deleted",
	"comment.resolved", "comment.reopened", "comment.anchor_refreshed",
	"suggestion.accepted", "suggestion.rejected",
}

var commentRewriteTypes = []string{"comment.edited", "comment.deleted"}

var (
	commentStateList   = sqlList(commentStateTypes)
	commentRewriteList = sqlList(commentRewriteTypes)
)

func oldShadowComments(cut string) string {
	return `select c.id as id,
		c.issue_key as issue_key,
		c.author as author,
		b.body as body,
		` + jsonValue(`p.payload->'anchor'`) + ` as anchor,
		c.reply_to as reply_to,
		coalesce((p.payload->>'resolved')::boolean, false) as resolved,
		case when c.deleted_at is null then ` + jsonValue(`p.payload->'suggestion'`) + ` end as suggestion,
		c.created_at as created_at,
		c.ask_id as ask_id,
		c.artifact_id as artifact_id,
		public.search_vector('', public.search_text(b.body)) as search,
		` + jsonValue(`p.payload->'resolved_by'`) + ` as resolved_by,
		(p.payload->>'resolved_at')::timestamptz as resolved_at,
		(p.payload->>'edited_at')::timestamptz as edited_at,
		c.turn as turn,
		c.written_version as written_version,
		c.replies_to_block as replies_to_block,
		c.answers as answers,
		c.node_kind as node_kind,
		c.node_address as node_address,
		c.deleted_at as deleted_at,
		c.deleted_by as deleted_by,
		c.replies_to_quote as replies_to_quote,
		c.replies_to_occurrence as replies_to_occurrence
	from public.comments c
	cross join lateral (
		select from (` + postEvents("c.id", commentCreatedList) + `) r
		where r.created_at <= ` + cut + `
		limit 1
	) created
	cross join lateral (
		select r.id, r.payload from (` + postEvents("c.id", commentStateList) + `) r
		where r.created_at <= ` + cut + `
		order by r.id desc limit 1
	) p
	left join lateral (` + rewriteAfterCut("c", commentStateList, commentRewriteList, cut) + `) f on true
	cross join lateral (select ` + postBodyAtCut("c", "comment_id", "p", "f", commentStateList, commentRewriteList, cut) + ` as body) b`
}
