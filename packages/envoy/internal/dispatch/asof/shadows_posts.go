package asof

import "slices"

var commentStateTypes = []string{
	"comment.created", "comment.answered", "comment.edited", "comment.deleted",
	"comment.resolved", "comment.reopened", "comment.anchor_refreshed",
	"suggestion.accepted", "suggestion.rejected",
}

// CommentStateTypes are the event types the comments shadow reads a comment from, in the order
// of the predicate of events_comment_state.
func CommentStateTypes() []string { return slices.Clone(commentStateTypes) }

var messageStateTypes = []string{"message.created", "message.answered", "message.edited", "message.deleted"}

// MessageStateTypes are the event types the messages shadow reads a message from, in the order of
// the predicate of events_message_state.
func MessageStateTypes() []string { return slices.Clone(messageStateTypes) }

var (
	commentRewriteTypes = []string{"comment.edited", "comment.deleted"}
	messageRewriteTypes = []string{"message.edited", "message.deleted"}
)

var (
	commentStateList   = sqlList(commentStateTypes)
	messageStateList   = sqlList(messageStateTypes)
	commentRewriteList = sqlList(commentRewriteTypes)
	messageRewriteList = sqlList(messageRewriteTypes)
)

// CommentBodiesNotGivenStatement reads, of the comments whose ids $1 holds (uuid[]), the id of each
// comment that its author did not delete and whose body at the cut $2 (timestamptz) no record
// holds (reason T). The first edit of such a comment after the cut was made before
// post_body_history began, so no history row keeps the body that the edit replaced, and the newest
// event of the comment at the cut holds only the first part of the body (body_truncated). The
// comments shadow gives such a body as the empty text (postBodyAtCut), so a past-time answer
// leaves the body out. A deleted comment is not such a comment: its body is empty at all times
// (decision 14). The statement names each table by its schema, so the store's binding at a cut
// does not read a shadow in its place (Bind). It reads the events as they are now, under its own
// bound $2, each comment's through events_comment_state (postEvents).
//
// No message is such a post. post_body_history began with the edit and the delete of a message
// (migration 20261110224508), so each edit of a message after the cut has its history row.
var CommentBodiesNotGivenStatement = `select c.id::text from public.comments c
	where c.id = any($1::uuid[]) and c.deleted_at is null
		and coalesce((
			select (r.payload->>'body_truncated')::boolean from (` + postEvents("c.id", commentStateList) + `) r
			where r.created_at <= $2::timestamptz
			order by r.id desc limit 1), false)
		and (
			select f.created_at from (` + rewriteAfterCut("c", commentStateList, commentRewriteList, "$2::timestamptz") + `) f
		) < ` + postHistoryBegan

// CommentAnchorsOrphanedNotGivenStatement reads, of the comments whose ids $1 holds (uuid[]), the
// id of each comment whose anchor at the cut $2 (timestamptz) the comments shadow gives as not
// orphaned, and whose orphaned flag at the cut no record gives (reason E). The shadow gives the
// anchor of the comment's newest state event at the cut. An anchor refresh that finds the mark
// gone writes orphaned true and appends comment.anchor_refreshed, which carries the comment, in
// its own transaction, and a refresh that changes nothing appends no event. Two writes set the
// flag true with no event that dates the change: an accept or a reject of a suggestion that found
// its mark gone, before such a 409 appended a comment.anchor_refreshed of its own (api's
// recordOrphanedCommentAnchor), and the delete of a suggestion that finds its mark gone, whose
// comment.deleted carries the flag as true whether the delete set it or a 409 before it did. No
// write sets the flag false with no event.
//
// So the flag just before n, the comment's first state event after the cut, is, by the record:
//   - with no n, the present row's flag;
//   - where n is a comment.anchor_refreshed that orphans the anchor, false;
//   - where n is a comment.anchor_refreshed that leaves the anchor not orphaned with the quote it
//     had at the cut, true: that refresh changed the flag alone, so it found the mark again;
//   - where n is any other event, n's own flag: it carries the comment as its write read the row.
//
// Where that flag is true, the anchor was orphaned at a time between the newest event at the cut
// and n that the records do not give, and the answer leaves the flag out. Only a
// comment.anchor_refreshed dates an orphaning. This costs the deletes that set the flag
// themselves: at each cut before such a delete the flag is left out, though it was false. A rule
// that took the delete to date the orphaning would give false at each cut between an old 409 and
// the delete that followed it, where every read then gave true; a member left out is honest, and
// false would be wrong. A refresh that found the mark again and also moved its quote reads as a
// move of the quote alone, so the flag at a cut between an orphaning with no event and such a
// refresh reads false.
//
// The statement names each table by its schema, so the store's binding at a cut does not read a
// shadow in its place (Bind). It reads each comment's events through events_comment_state.
var CommentAnchorsOrphanedNotGivenStatement = `select c.id::text from public.comments c
	` + anchorsAroundTheCut("c", commentStateEvents) + `
	where c.id = any($1::uuid[])
		and jsonb_typeof(s.anchor) = 'object' and not coalesce((s.anchor->>'orphaned')::boolean, false)
		and case
			when n.type is null then coalesce((c.anchor->>'orphaned')::boolean, false)
			when n.type = 'comment.anchor_refreshed' then not coalesce((n.anchor->>'orphaned')::boolean, false)
				and n.anchor->>'quote' is not distinct from s.anchor->>'quote'
			else coalesce((n.anchor->>'orphaned')::boolean, false)
		end`

// CommentAnchorBlocksNotGivenStatement reads, of the comments whose ids $1 holds (uuid[]), the id
// of each comment whose anchor's block id at the cut $2 (timestamptz) no record gives (reason E).
// The backfill of anchor blocks (docs' Service.BackfillAnchorBlocks, the command
// backfill-anchor-blocks) writes a block id into the row of a comment or an ask whose anchor names
// none, an anchor written before anchors named their block, and appends no event. The shadow
// gives the anchor of the item's newest state event at the cut (s), so where that anchor names no
// block (its block_id missing, null or empty), the anchor may have named one at the cut. The
// backfill writes a block id only where the anchor names none, and no write clears one, so the
// record decides it by n, the item's first state event after the cut, which carries the item as
// its write read the row, or, with no n, by the present row:
//   - where that anchor names a block, the backfill wrote it at a time between s and n that the
//     records do not give, and the answer leaves the block id out;
//   - where it names none, the anchor named none at the cut either, so the answer keeps the
//     unpinned anchor from s, though the backfill may have written the row after n.
//
// A block id that s names is given as s holds it, and no id is read from the row as the anchor's
// at the cut. A delivery receipt and a follow are no state event, and carry no anchor. The
// statement and AskAnchorBlocksNotGivenStatement read the events of the boundary that
// CommentAnchorsOrphanedNotGivenStatement reads (anchorsAroundTheCut), each through the partial
// index of its item's state types, and name each table by its schema (Bind).
var CommentAnchorBlocksNotGivenStatement = anchorBlocksNotGiven("comments", commentStateEvents)

func commentStateEvents(id string) string { return postEvents(id, commentStateList) }

func anchorsAroundTheCut(item string, events func(id string) string) string {
	own := events(item + ".id")
	return `cross join lateral (
		select r.payload->'anchor' as anchor from (` + own + `) r
		where r.created_at <= $2::timestamptz
		order by r.id desc limit 1
	) s
	left join lateral (
		select r.type, r.payload->'anchor' as anchor from (` + own + `) r
		where r.created_at > $2::timestamptz
		order by r.id limit 1
	) n on true`
}

func anchorBlocksNotGiven(table string, events func(id string) string) string {
	return `select x.id::text from public.` + table + ` x
	` + anchorsAroundTheCut("x", events) + `
	where x.id = any($1::uuid[])
		and jsonb_typeof(s.anchor) = 'object' and nullif(s.anchor->>'block_id', '') is null
		and nullif((case when n.type is null then x.anchor else n.anchor end)->>'block_id', '') is not null`
}

// CommentHistoryRowsAtCut and MessageHistoryRowsAtCut are SQL expressions for the history read of
// one post at the cut cut (a timestamptz literal or parameter; decision 17). Each is the number of
// post_body_history rows that the post had at the cut, for the post whose row the alias p names:
// one row for each edit or delete event of the post that began at or after the time
// post_body_history began and at or before the cut (historyEventsCount). So the history at the cut
// is the first rows, as many as this number. An edit made before the history began wrote no row,
// and it does not count. The expression reads public.events, the log as it is now, and tests the
// cut itself, so the binding at the cut reads no events shadow in its place (Bind), whose test of
// the cut would sit beside the post's id (postEvents).
func CommentHistoryRowsAtCut(cut string) string {
	return historyEventsCount("p", commentStateList, commentRewriteList, cut)
}

// MessageHistoryRowsAtCut is CommentHistoryRowsAtCut for a message.
func MessageHistoryRowsAtCut(cut string) string {
	return historyEventsCount("p", messageStateList, messageRewriteList, cut)
}

func commentsShadow(cut string) string {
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

func messagesShadow(cut string) string {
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

func commentDeliveriesShadow(cut string) string {
	return `select d.comment_id as comment_id,
		d.target as target,
		d.attempt as attempt,
		case when r.id is not null then coalesce(r.payload->>'delivery', d.delivery)
			when y.id is not null then d.delivery else '' end as delivery,
		case when r.id is not null then r.payload->>'session_id'
			when y.id is not null then d.session_id end as session_id,
		case when r.id is not null or y.id is not null then d.envelope_id end as envelope_id,
		case when y.id is not null then 'sent'
			when r.id is not null then coalesce(r.payload->>'state', '') else '' end as state,
		case when y.id is null and r.id is not null then nullif(r.payload->>'error', '') end as error,
		case when r.id is not null or y.id is not null then d.resolve_error end as resolve_error,
		case when y.id is not null then d.reply_id
			when r.id is not null then (r.payload->>'reply_id')::uuid end as reply_id,
		d.created_at as created_at,
		null::timestamptz as claimed_at,
		case when r.id is not null then coalesce((r.payload->>'duplicate')::boolean, false) else false end as duplicate,
		case when r.id is not null or y.id is not null then d.requested_by end as requested_by
	from public.comment_deliveries d
	join public.comments c on c.id = d.comment_id
	left join lateral (
		select e.id, e.payload from public.events e
		where e.type = 'comment.delivery' and e.payload->>'comment_id' = d.comment_id::text
			and e.payload->>'target' = d.target and e.payload->>'attempt' = d.attempt::text
			and e.created_at <= ` + cut + ` and ` + ownedBy("e", "c") + `
		order by e.id desc limit 1
	) r on true
	left join lateral (
		select reply.id from (` + postEvents("d.reply_id", commentCreatedList) + `) reply
		where d.reply_id is not null and reply.created_at <= ` + cut + `
		limit 1
	) y on true
	where d.created_at <= ` + cut + ` or r.id is not null or y.id is not null`
}

func messageDeliveriesShadow(cut string) string {
	return `select d.message_id as message_id,
		d.attempt as attempt,
		case when r.id is not null then coalesce(r.payload->>'delivery', d.delivery)
			when y.replied then d.delivery else '' end as delivery,
		case when r.id is not null then coalesce(r.payload->>'session_id', d.session_id)
			when y.replied then d.session_id else '' end as session_id,
		case when r.id is not null or y.replied then d.envelope_id end as envelope_id,
		case when y.replied then 'sent'
			when r.id is not null then coalesce(r.payload->>'state', '') else '' end as state,
		case when not y.replied and r.id is not null then nullif(r.payload->>'error', '') end as error,
		case when y.replied then d.reply_id end as reply_id,
		d.created_at as created_at,
		null::timestamptz as claimed_at,
		case when r.id is not null then coalesce((r.payload->>'duplicate')::boolean, false) else false end as duplicate,
		case when r.id is not null or y.replied then d.requested_by end as requested_by,
		case when d.accepted_at <= ` + cut + ` then d.accepted_at end as accepted_at,
		case when d.accepted_at <= ` + cut + ` then d.accepted_as end as accepted_as,
		d.urgency as urgency,
		d.connected_only as connected_only,
		case when d.withdrawn_at <= ` + cut + ` then d.withdrawn_at end as withdrawn_at,
		case when d.command_outcome_at <= ` + cut + ` then d.command_outcome end as command_outcome,
		case when d.command_outcome_at <= ` + cut + ` then d.command_outcome_at end as command_outcome_at
	from public.message_deliveries d
	join public.messages m on m.id = d.message_id
	left join lateral (
		select e.id, e.payload from public.events e
		where e.type = 'message.delivery' and e.payload->>'message_id' = d.message_id::text
			and e.payload->>'attempt' = d.attempt::text and e.created_at <= ` + cut + `
			and (e.issue_key = m.issue_key
				or (m.issue_key is null and e.issue_key is null and e.seq = 0
					and e.artifact_id is null and e.project_key is null))
		order by e.id desc limit 1
	) r on true
	cross join lateral (
		select exists (
			select from public.messages reply where reply.id = d.reply_id and reply.created_at <= ` + cut + `
		) as replied
	) y
	where d.created_at <= ` + cut + ` or r.id is not null or y.replied`
}
