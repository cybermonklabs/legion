package asof

import "slices"

// commentStateTypes are the events whose payload is the whole comment (model.CommentEventPayload):
// the comment.* events but the delivery receipt, and the suggestion's accept and reject. The
// predicate of the partial index events_comment_state names exactly these types, in this order,
// so that the planner can prove that the index serves the comments shadow's reads of a comment's
// events, each of which names these types or some of them: a change here needs a new index.
var commentStateTypes = []string{
	"comment.created", "comment.answered", "comment.edited", "comment.deleted",
	"comment.resolved", "comment.reopened", "comment.anchor_refreshed",
	"suggestion.accepted", "suggestion.rejected",
}

// CommentStateTypes are the event types the comments shadow reads a comment from, in the order
// of the predicate of events_comment_state.
func CommentStateTypes() []string { return slices.Clone(commentStateTypes) }

// messageStateTypes are the events whose payload is the whole message (model.MessageEventPayload):
// message.answered creates a reply, as message.created creates every other message. The predicate
// of the partial index events_message_state names exactly these types, in this order, for the
// messages shadow's reads, as commentStateTypes do for the comments shadow's.
var messageStateTypes = []string{"message.created", "message.answered", "message.edited", "message.deleted"}

// MessageStateTypes are the event types the messages shadow reads a message from, in the order of
// the predicate of events_message_state.
func MessageStateTypes() []string { return slices.Clone(messageStateTypes) }

var commentReceiptTypes = []string{"comment.delivery"}

// commentRewriteTypes and messageRewriteTypes are the events of a post's edit and of its delete.
// From the time post_body_history began (postHistoryBegan), the transaction of each one writes one
// post_body_history row, which keeps the body that the edit or the delete replaced.
var (
	commentRewriteTypes = []string{"comment.edited", "comment.deleted"}
	messageRewriteTypes = []string{"message.edited", "message.deleted"}
)

// The type lists of the posts' shadows as SQL lists (sqlList), each quoted once.
var (
	commentStateList   = sqlList(CommentStateTypes())
	messageStateList   = sqlList(MessageStateTypes())
	commentRewriteList = sqlList(commentRewriteTypes)
	messageRewriteList = sqlList(messageRewriteTypes)
	commentReceiptList = sqlList(commentReceiptTypes)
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
// its own transaction, and a refresh that changes nothing appends no event. Three writes set the
// flag true with no event that dates the change: an accept or a reject of a suggestion that found
// its mark gone, before such a 409 appended a comment.anchor_refreshed of its own (api's
// recordOrphanedCommentAnchor), the delete of a suggestion that finds its mark gone, whose
// comment.deleted carries the flag as true whether the delete set it or a 409 before it did, and a
// refresh that changes nothing but the flag of a resolved comment whose text is gone. No write sets
// the flag false with no event.
//
// So the flag just before n, the comment's first state event after the cut, is, by the record:
//   - with no n, the present row's flag;
//   - where n is a comment.anchor_refreshed that records the flag it read (orphaned_before), that
//     flag: a refresh of this release can change the anchor's block alone;
//   - where n is a comment.anchor_refreshed of an earlier release, which records no flag, that
//     orphans the anchor, false;
//   - where n is such a comment.anchor_refreshed that leaves the anchor not orphaned with the
//     quote it had at the cut, true: that refresh changed the flag alone, so it found the mark
//     again;
//   - where n is any other event, n's own flag: it carries the comment as its write read the row.
//
// Where that flag is true, the anchor was orphaned at a time between the newest event at the cut
// and n that the records do not give, and the answer leaves the flag out. Only a
// comment.anchor_refreshed dates an orphaning. This costs the deletes that set the flag
// themselves: at each cut before such a delete the flag is left out, though it was false. A rule
// that took the delete to date the orphaning would give false at each cut between an old 409 and
// the delete that followed it, where every read then gave true; a member left out is honest, and
// false would be wrong. A refresh of an earlier release that found the mark again and also moved
// its quote reads as a move of the quote alone, so the flag at a cut between an orphaning with no
// event and such a refresh reads false.
//
// The statement names each table by its schema, so the store's binding at a cut does not read a
// shadow in its place (Bind). It reads each comment's events through events_comment_state.
var CommentAnchorsOrphanedNotGivenStatement = `select c.id::text from public.comments c
	` + anchorsAroundTheCut("c", commentStateEvents) + `
	where c.id = any($1::uuid[])
		and jsonb_typeof(s.anchor) = 'object' and not coalesce((s.anchor->>'orphaned')::boolean, false)
		and case
			when n.type is null then coalesce((c.anchor->>'orphaned')::boolean, false)
			when n.type = 'comment.anchor_refreshed' and n.orphaned_before is not null then n.orphaned_before
			when n.type = 'comment.anchor_refreshed' then not coalesce((n.anchor->>'orphaned')::boolean, false)
				and n.anchor->>'quote' is not distinct from s.anchor->>'quote'
			else coalesce((n.anchor->>'orphaned')::boolean, false)
		end`

// CommentAnchorBlocksNotGivenStatement reads, of the comments whose ids $1 holds (uuid[]), the id
// of each comment whose anchor's block id at the cut $2 (timestamptz) no record gives (reason E).
// A backfill of earlier releases wrote a block id into the row of a comment or an ask whose anchor
// named none: an anchor written before anchors named their block. It appended no event. The shadow
// gives the anchor of the item's newest state event at the cut (s), so where that anchor names no
// block (its block_id missing, null or empty), the anchor may have named one at the cut. The
// backfill wrote a block id only where the anchor named none, so the record decides it by n, the
// item's first state event after the cut, which carries the item as its write read the row, or,
// with no n, by the present row:
//   - where that anchor names a block, the backfill wrote it at a time between s and n that the
//     records do not give, and the answer leaves the block id out;
//   - where it names none, the anchor named none at the cut either, so the answer keeps the
//     unpinned anchor from s, though the backfill may have written the row after n.
//
// An anchor refresh also takes a block id off a row where the rule it follows (docs'
// anchorBlockAfter) leaves the anchor no block, and records the id it took on its own event
// (docs' refreshAnchorsOf, cleared_block_id). That makes s name no block for an orphan whose block
// is gone, so a later event naming a block again - the refresh that found its mark - would read
// as the backfill's undated write. Where a clear is recorded (c), the answer keeps s as it is:
// the backfill took no row that held the key, so no undated write can have pinned the row
// between the clear and that event. And where n is the refresh that cleared the block id, the
// anchor named that block just before n, so n's cleared_block_id is the block id n gives.
//
// A block id that s names is given as s holds it, and no id is read from the row as the anchor's
// at the cut. A delivery receipt and a follow are no state event, and carry no anchor. The
// statement and AskAnchorBlocksNotGivenStatement read the events of the boundary that
// CommentAnchorsOrphanedNotGivenStatement reads (anchorsAroundTheCut), each through the partial
// index of its item's state types, and name each table by its schema (Bind).
var CommentAnchorBlocksNotGivenStatement = anchorBlocksNotGiven("comments", commentStateEvents)

// commentStateEvents is the read of the state events of the comment whose id the expression id
// gives (postEvents), for the anchors of a comment at a cut (anchorsAroundTheCut).
func commentStateEvents(id string) string { return postEvents(id, commentStateList) }

func anchorsAroundTheCut(item string, events func(id string) string) string {
	own := events(item + ".id")
	return `cross join lateral (
		select r.payload->'anchor' as anchor from (` + own + `) r
		where r.created_at <= $2::timestamptz
		order by r.id desc limit 1
	) s
	left join lateral (
		select r.type, r.payload->'anchor' as anchor,
			nullif(r.payload->>'cleared_block_id', '') as cleared,
			(r.payload->>'orphaned_before')::boolean as orphaned_before
		from (` + own + `) r
		where r.created_at > $2::timestamptz
		order by r.id limit 1
	) n on true`
}

// AnchorsAtCut selects, of each comment and ask whose id the SQL expression ids holds (text[]), the
// id, the anchor it had at the cut and whether that anchor was orphaned then. A comment or an ask
// made after the cut has the anchor it was made with, and one of whose anchor no event says
// anything is left out. An event of the cut's own time is at the cut: a write's events carry the
// time of its transaction, as the version that it stores does.
func AnchorsAtCut(ids, cut string) string {
	read := func(events func(id string) string) string {
		own := events("u.id")
		return `select u.id, coalesce(s.anchor, n.anchor),
			coalesce(n.orphaned_before, (coalesce(s.anchor, n.anchor)->>'orphaned')::boolean, false)
		from unnest(` + ids + `) as u(id)
		left join lateral (
			select r.payload->'anchor' as anchor from (` + own + `) r
			where r.created_at <= ` + cut + `
			order by r.id desc limit 1
		) s on true
		left join lateral (
			select r.payload->'anchor' as anchor, (r.payload->>'orphaned_before')::boolean as orphaned_before
			from (` + own + `) r
			where r.created_at > ` + cut + `
			order by r.id limit 1
		) n on true
		where coalesce(s.anchor, n.anchor) is not null`
	}
	return read(commentStateEvents) + `
	union all
	` + read(askEvents)
}

func clearRecordedAtTheCut(item string, events func(id string) string) string {
	return `left join lateral (
		select nullif(r.payload->>'cleared_block_id', '') as cleared from (` + events(item+".id") + `) r
		where r.created_at <= $2::timestamptz
			and (r.payload ? 'cleared_block_id' or nullif(r.payload->'anchor'->>'block_id', '') is not null)
		order by r.id desc limit 1
	) c on true`
}

// anchorBlocksNotGiven is the statement of CommentAnchorBlocksNotGivenStatement over the items of
// table (comments or asks), whose state events events reads (anchorsAroundTheCut).
func anchorBlocksNotGiven(table string, events func(id string) string) string {
	return `select x.id::text from public.` + table + ` x
	` + anchorsAroundTheCut("x", events) + `
	` + clearRecordedAtTheCut("x", events) + `
	where x.id = any($1::uuid[])
		and jsonb_typeof(s.anchor) = 'object' and nullif(s.anchor->>'block_id', '') is null
		and c.cleared is null
		and coalesce(n.cleared, nullif((case when n.type is null then x.anchor else n.anchor end)->>'block_id', '')) is not null`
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

// commentsShadow is decision 2's comments: each comment whose creating event (comment.created, or
// the comment.answered of a delivery callback's reply) began at or before the cut. Its
// created_at is not that clock: the insert takes clock_timestamp(), later than its transaction's
// start. Columns no write changes after the insert are the row's (id, issue_key, author,
// reply_to, created_at, ask_id, artifact_id, turn, written_version, replies_to_block, answers,
// replies_to_quote and replies_to_occurrence, which the reply's insert writes beside
// replies_to_block and no edit changes, 20261125133328, and direct_session_id, broadcast_id and
// broadcast_position, which no code writes yet, 20261230170000).
//   - node_kind and node_address: the row's, the address of the comment's node in graph_nodes
//     (20261109022248). It names the comment, not anything it holds, so it is the same at every
//     time; a writer of an older build left it null, and a later pass fills it.
//   - body: the body at the cut by the one-clock rule (postBodyAtCut).
//   - anchor, resolved, resolved_by, resolved_at, suggestion and edited_at: the newest payload
//     at the cut, by event id (one owner's events commit in id order).
//   - deleted_at and deleted_by: the present values (decision 14). A comment deleted after the
//     cut reads deleted with no body, and with no suggestion, which its delete cleared, as the
//     present read gives it.
//   - search: what the comments_search trigger computes, from the body at the cut.
//
// Each read of the comment's events is a lateral join of one row, by the comment's id in their
// payload, so it reads events_comment_state for that comment; each names the comment's id and its
// types alone inside a subquery of its own, and tests the time outside it (postEvents). PostgreSQL
// keeps no statistics of payload->>'id' (a partial index's expression gives the table none), so
// it takes a comment to have hundreds of events; an EXISTS of the creating event, which it plans
// as a semi-join, it then read as a hash of every comment.created.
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
		c.replies_to_occurrence as replies_to_occurrence,
		c.project_key,
		c.direct_session_id as direct_session_id,
		c.broadcast_id as broadcast_id,
		c.broadcast_position as broadcast_position,
		c.owner, c.parties, c.target_project_keys, c.target_owner_required, c.target_parties,
		c.copied_project_keys, c.copied_owner_required, c.copied_parties,
		c.writer_project, c.writer_person, c.writer_recorded, c.writer_decides, c.writer_project_known, c.writer_origin,
		c.recipient_project, c.recipient_person, c.recipient_decided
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

// messagesShadow is decision 2's messages: each message whose creating event (message.created, or
// message.answered for a reply) began at or before the cut. A message's created_at is the
// creating transaction's now(), read before its insert (api/core/messages.go,
// api/conversations/message_delivery.go) or its column's default (api/conversations/broadcasts.go),
// the very value that transaction's event takes, so the row's created_at is that event's.
//   - body: the body at the cut by the one-clock rule (postBodyAtCut). Only an issue message is
//     edited or deleted (beginMessageCorrection). Its events are read by the message's id in
//     their payload, through events_message_state, as a comment's are through events_comment_state
//     (postEvents).
//   - edited_at: the newest payload at the cut; a payload written before the field existed
//     carries none, as no message was edited then.
//   - deleted_at and deleted_by: the present values (decision 14).
//   - search: what the messages_search trigger computes, from the body at the cut.
//   - Every other column: the row's, which no write changes after the insert. replies_to_quote and
//     replies_to_occurrence (20261125133328) are among them: the reply's insert writes them beside
//     replies_to_block, and no edit changes them. A direct Send's request key is not in messages: a
//     read at a cut reads it from message_send_request_keys. The shadow does not
//     answer the old column of the key that a database which ran the first text of 20261204090404
//     keeps, which nothing reads (20261206082611).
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
		m.replies_to_occurrence as replies_to_occurrence,
		m.project_key, m.owner, m.parties, m.target_project_keys,
		m.target_owner_required, m.target_parties,
		m.copied_project_keys, m.copied_owner_required, m.copied_parties,
		m.writer_project, m.writer_person, m.writer_recorded, m.writer_decides,
		m.writer_project_known, m.writer_origin, m.recipient_project,
		m.recipient_person, m.recipient_decided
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

// commentDeliveriesShadow is decision 2's comment_deliveries: each attempt of a mention whose
// insert began at or before the cut (created_at, its column's now()), or that an event at the cut
// dates. An attempt's state is dated by its newest comment.delivery receipt at the cut
// (model.CommentDeliveryEventPayload: its state, error, duplicate, mode, session and reply), read
// by the comment's id through events_comment_receipts, or by the creating event of the reply that
// answered it at the cut (state sent, as the callback writes it, api/conversations/comment_delivery_reply.go). The
// receipt of a mention kept for a role with no holder names no session, and the reply that answers
// it writes its author's on the row with no receipt, so from the reply on, the session is the
// row's where the receipt names none. The columns its send wrote with that state (envelope_id,
// resolve_error, deferred_by) are the row's, which nothing writes again once the attempt is settled, as is
// requested_by, which the Retry that opened it wrote, save one case: an unanswered attempt whose
// receipt failed with no session, on a row a later forward named, has no envelope_id, as its
// expiry left it. An attempt no event at the cut dates holds a state the records cannot give
// (reason E): its state is the empty string and every column a send or a Retry writes is its
// default (delivery the empty string; session_id, envelope_id, error, resolve_error, reply_id,
// requested_by and deferred_by null; duplicate false). claimed_at is a sender's lease, which no record dates; it
// is null.
func commentDeliveriesShadow(cut string) string {
	return `select d.comment_id as comment_id,
		d.target as target,
		d.attempt as attempt,
		case when r.id is not null then coalesce(r.payload->>'delivery', d.delivery)
			when y.id is not null then d.delivery else '' end as delivery,
		case when y.id is not null then coalesce(r.payload->>'session_id', d.session_id)
			when r.id is not null then r.payload->>'session_id' end as session_id,
		case when y.id is null and r.payload->>'state' = 'failed'
				and nullif(r.payload->>'session_id', '') is null and d.session_id is not null then null
			when r.id is not null or y.id is not null then d.envelope_id end as envelope_id,
		case when y.id is not null then 'sent'
			when r.id is not null then coalesce(r.payload->>'state', '') else '' end as state,
		case when y.id is null and r.id is not null then nullif(r.payload->>'error', '') end as error,
		case when r.id is not null or y.id is not null then d.resolve_error end as resolve_error,
		case when y.id is not null then d.reply_id
			when r.id is not null then (r.payload->>'reply_id')::uuid end as reply_id,
		d.created_at as created_at,
		null::timestamptz as claimed_at,
		case when r.id is not null then coalesce((r.payload->>'duplicate')::boolean, false) else false end as duplicate,
		case when r.id is not null or y.id is not null then d.requested_by end as requested_by,
		d.project_key,
		d.target_project_keys, d.target_owner_required, d.target_parties,
		d.copied_project_keys, d.copied_owner_required, d.copied_parties,
		d.error_author,
		null::text as kept_expiry_envelope_id,
		d.owner, d.parties,
		case when r.id is not null or y.id is not null then d.deferred_by end as deferred_by
	from public.comment_deliveries d
	left join lateral (
		select receipt.id, receipt.payload
		from (` + ownEvents("comment_id", "d.comment_id", commentReceiptList, false) + `) receipt
		where receipt.payload->>'target' = d.target and receipt.payload->>'attempt' = d.attempt::text
			and receipt.created_at <= ` + cut + `
		order by receipt.id desc limit 1
	) r on true
	left join lateral (
		select reply.id from (` + postEvents("d.reply_id", commentCreatedList) + `) reply
		where d.reply_id is not null and reply.created_at <= ` + cut + `
		limit 1
	) y on true
	where d.created_at <= ` + cut + ` or r.id is not null or y.id is not null`
}

// PostsAttemptedTo selects from the attempts of the table deliveries (comment_deliveries or
// message_deliveries), the rows as they are now, the id under post (comment_id or message_id) of
// each post with an attempt to session created from since to an hour after the cut (rowClockMargin),
// once each. A read at a cut of one session's posts looks up the attempts on each of them, and tests
// the session of what it built. It misses none: an attempt whose receipt or reply names a session
// has that session on its row ever after.
func PostsAttemptedTo(deliveries, post, session, since, cut string) string {
	return `select distinct sent.` + post + ` from public.` + deliveries + ` sent
		where sent.session_id = ` + session + ` and sent.created_at >= ` + since + `
			and sent.created_at <= ` + cut + ` + ` + rowClockMargin
}

// messageDeliveriesShadow is decision 2's message_deliveries, by the rule of
// commentDeliveriesShadow: an attempt's state is dated by its newest message.delivery receipt at
// the cut (model.MessageDeliveryEventPayload), read by the message's id through
// events_message_copy, whose predicate the read repeats word for word, or by the reply that
// answered it at the cut, whose created_at is its creating event's (messagesShadow).
//   - requested_by and envelope_id: the row's for a dated attempt, save the envelope_id an expiry
//     cleared, as in commentDeliveriesShadow; null for one no event dates (reason E).
//   - deferred_by: the row's for a dated attempt, as in commentDeliveriesShadow; null for one no
//     event dates.
//   - accepted_at and accepted_as: the row's when the accept is at or before the cut. The accept
//     writes accepted_at as its transaction's now(), the time its message.accepted takes
//     (acceptDelivery, api/conversations/message_delivery.go).
//   - command_outcome and command_outcome_at: the row's, once the transaction that recorded
//     the terminal reply or failed receipt is at or before the cut, including a follow-up.
//   - withdrawn_at: the row's only from the transaction that recorded the withdrawal onward.
//   - urgency and connected_only: the row's, which the attempt's insert writes.
//   - An attempt no event dates: state, delivery and session_id the empty string (the two last
//     are not null, with no default); envelope_id, error, reply_id and requested_by null;
//     duplicate false.
//   - claimed_at: a sender's lease, null.
func messageDeliveriesShadow(cut string) string {
	return `select d.message_id as message_id,
		d.attempt as attempt,
		case when r.id is not null then coalesce(r.payload->>'delivery', d.delivery)
			when y.replied then d.delivery else '' end as delivery,
		case when y.replied then coalesce(nullif(r.payload->>'session_id', ''), d.session_id)
			when r.id is not null then coalesce(r.payload->>'session_id', d.session_id) else '' end as session_id,
		case when not y.replied and r.payload->>'state' = 'failed'
				and nullif(r.payload->>'session_id', '') is null and d.session_id <> '' then null
			when r.id is not null or y.replied then d.envelope_id end as envelope_id,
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
		case when d.command_outcome_at <= ` + cut + ` then d.command_outcome_at end as command_outcome_at,
		d.project_key, d.owner, d.parties,
		d.target_project_keys, d.target_owner_required, d.target_parties,
		d.copied_project_keys, d.copied_owner_required, d.copied_parties,
		d.error_author,
		null::text as kept_expiry_envelope_id,
		case when r.id is not null or y.replied then d.deferred_by end as deferred_by
	from public.message_deliveries d
	left join lateral (
		select receipt.id, receipt.payload
		from (
			select e.id, e.type, e.created_at, e.payload from public.events e
			where coalesce(e.payload->>'message_id', e.payload->>'id') = d.message_id::text and e.type like 'message.%'
			offset 0
		) receipt
		where receipt.type = 'message.delivery' and receipt.payload->>'attempt' = d.attempt::text
			and receipt.created_at <= ` + cut + `
		order by receipt.id desc limit 1
	) r on true
	cross join lateral (
		select exists (
			select from public.messages reply where reply.id = d.reply_id and reply.created_at <= ` + cut + `
		) as replied
	) y
	where d.created_at <= ` + cut + ` or r.id is not null or y.replied`
}
