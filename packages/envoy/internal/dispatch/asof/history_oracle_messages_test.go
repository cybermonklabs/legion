package asof_test

// oldShadowMessages is messagesShadow, and the type lists it reads, as asof/shadows_posts.go held
// them at eb5d2a84 (history_oracle_test.go).

var messageStateTypes = []string{"message.created", "message.answered", "message.edited", "message.deleted"}

var messageRewriteTypes = []string{"message.edited", "message.deleted"}

var (
	messageStateList   = sqlList(messageStateTypes)
	messageRewriteList = sqlList(messageRewriteTypes)
)

func oldShadowMessages(cut string) string {
	return `select m.id as id,
		m.issue_key as issue_key,
		m.author as author,
		b.body as body,
		m.created_at as created_at,
		public.search_vector('', public.search_text(b.body)) as search,
		m.in_reply_to as in_reply_to,
		m.target as target,
		m.broadcast_id as broadcast_id,
		m.broadcast_position as broadcast_position,
		m.replies_to_block as replies_to_block,
		(p.payload->>'edited_at')::timestamptz as edited_at,
		m.deleted_at as deleted_at,
		m.deleted_by as deleted_by,
		m.replies_to_quote as replies_to_quote,
		m.replies_to_occurrence as replies_to_occurrence
	from public.messages m
	left join lateral (
		select r.id, r.payload from (` + postEvents("m.id", messageStateList) + `) r
		where r.created_at <= ` + cut + `
		order by r.id desc limit 1
	) p on true
	left join lateral (` + rewriteAfterCut("m", messageStateList, messageRewriteList, cut) + `) f on true
	cross join lateral (select ` + postBodyAtCut("m", "message_id", "p", "f", messageStateList, messageRewriteList, cut) + ` as body) b
	where m.created_at <= ` + cut
}
