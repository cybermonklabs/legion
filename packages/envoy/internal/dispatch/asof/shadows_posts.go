package asof

import "slices"

// commentStateTypes are the events whose payload is the whole comment (model.CommentEventPayload):
// the comment.* events but the delivery receipt, and the suggestion's accept and reject. The
// partial index events_comment_state and dispatch_comment_state_event_keys, the function that
// searches it for the comments shadow, name exactly these types, in this order: a change here
// needs both of them anew.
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
// comments shadow's reads of a moved post's message events (commentStates).
var messageStateTypes = []string{"message.created", "message.answered", "message.edited", "message.deleted"}

var commentReceiptTypes = []string{"comment.delivery"}

// commentRewriteTypes and messageRewriteTypes are the events of a post's edit and of its delete.
// From the time post_body_history began (postHistoryBegan), the transaction of each one writes one
// post_body_history row, which keeps the body that the edit or the delete replaced.
var (
	commentRewriteTypes = []string{"comment.edited", "comment.deleted"}
	messageRewriteTypes = []string{"message.edited", "message.deleted"}
)

var (
	commentStateList   = sqlList(CommentStateTypes())
	postStateList      = sqlList(slices.Concat(commentStateTypes, messageStateTypes))
	commentRewriteList = sqlList(commentRewriteTypes)
	movedRewriteList   = sqlList(slices.Concat(commentRewriteTypes, messageRewriteTypes))
	commentReceiptList = sqlList(commentReceiptTypes)
)

const commentStateKeys = "dispatch_comment_state_event_keys"

// postKeys is an array of the ids of the state events of the comment post, and of its message's where it is a moved post.
func postKeys(post string) string {
	return `array(select found.id from public.` + commentStateKeys + `(array[` + post + `.id::text]) found
			union all
			select found.id from public.dispatch_message_state_event_keys(array[` + post + `.id::text]) found where ` + post + `.moved)`
}

// commentStates is the read of the state events whose ids keys gives (postKeys).
func commentStates(keys string) string { return ownEvents(keys, postStateList) }

func commentReceipts(post string) string {
	return `select sent.id, sent.created_at, sent.payload, sent.payload->>'target' as target
		from (` + ownEvents(ownKeys("dispatch_comment_receipt_event_keys", post+".id"), commentReceiptList) + `) sent
		union all
		select sent.id, sent.created_at, sent.payload, coalesce(nullif(sent.payload->>'target', ''), (
			select min(own.target) from public.comment_mentions own where own.comment_id = ` + post + `.id and own.added_at is null),
			` + post + `.answer_target)
		from (` + ownEvents(ownKeys("dispatch_message_copy_event_keys", post+".id"), `('message.delivery')`) + `) sent
		where ` + post + `.moved`
}

// CommentBodiesNotGivenStatement reads, of the comments whose ids $1 holds (uuid[]), the id of each
// comment that its author did not delete and whose body at the cut $2 (timestamptz) no record
// holds (reason T). The first edit of such a comment after the cut was made before
// post_body_history began, so no history row keeps the body that the edit replaced, and the newest
// event of the comment at the cut holds only the first part of the body (body_truncated). The
// comments shadow gives such a body as the empty text (postBodyAtCut), so a past-time answer
// leaves the body out. A deleted comment is not such a comment: its body is empty at all times
// (decision 14). The statement names each table by its schema, so the store's binding at a cut
// does not read a shadow in its place (Bind). It reads the events as they are now, under its own
// bound $2, each comment's by its id (keysOnce).
//
// No message is such a post. post_body_history began with the edit and the delete of a message
// (migration 20261110224508), so each edit of a message after the cut has its history row.
var CommentBodiesNotGivenStatement = `select c.id::text from public.comments c
	` + keysOnce(ownKeys(commentStateKeys, "c.id")) + `
	where c.id = any($1::uuid[]) and c.deleted_at is null
		and coalesce((
			select (r.payload->>'body_truncated')::boolean from (` + ownEvents("own.ids", commentStateList) + `) r
			where r.created_at <= $2::timestamptz
			order by r.id desc limit 1), false)
		and (
			select f.created_at from (` + rewriteAfterCut(ownEvents("own.ids", commentStateList), commentRewriteList, "$2::timestamptz") + `) f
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
// shadow in its place (Bind). It reads each comment's events by its id (anchorsAroundTheCut).
var CommentAnchorsOrphanedNotGivenStatement = `select c.id::text from public.comments c
	` + anchorsAroundTheCut("c", commentStateKeys, commentStateList) + `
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
// CommentAnchorsOrphanedNotGivenStatement reads (anchorsAroundTheCut), each item's by its id,
// and name each table by its schema (Bind).
var CommentAnchorBlocksNotGivenStatement = anchorBlocksNotGiven("comments", commentStateKeys, commentStateList)

// anchorsAroundTheCut joins to the comment or the ask item its anchor at the cut $2 as s, and its first state event after
// the cut as n. keys is the key function of its state events and types their types.
func anchorsAroundTheCut(item, keys, types string) string {
	own := ownEvents("own.ids", types)
	return keysOnce(ownKeys(keys, item+".id")) + `
	cross join lateral (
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
	read := func(keys, types string) string {
		own := ownEvents("own.ids", types)
		return `select u.id, coalesce(s.anchor, n.anchor),
			coalesce(n.orphaned_before, (coalesce(s.anchor, n.anchor)->>'orphaned')::boolean, false)
		from unnest(` + ids + `) as u(id)
		` + keysOnce(ownKeys(keys, "u.id")) + `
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
	return read(commentStateKeys, commentStateList) + `
	union all
	` + read(askStateKeys, askStateList)
}

func clearRecordedAtTheCut(types string) string {
	return `left join lateral (
		select nullif(r.payload->>'cleared_block_id', '') as cleared from (` + ownEvents("own.ids", types) + `) r
		where r.created_at <= $2::timestamptz
			and (r.payload ? 'cleared_block_id' or nullif(r.payload->'anchor'->>'block_id', '') is not null)
		order by r.id desc limit 1
	) c on true`
}

// anchorBlocksNotGiven is the statement of CommentAnchorBlocksNotGivenStatement over the items of
// table (comments or asks), whose state events the key function keys finds and have types (anchorsAroundTheCut).
func anchorBlocksNotGiven(table, keys, types string) string {
	return `select x.id::text from public.` + table + ` x
	` + anchorsAroundTheCut("x", keys, types) + `
	` + clearRecordedAtTheCut(types) + `
	where x.id = any($1::uuid[])
		and jsonb_typeof(s.anchor) = 'object' and nullif(s.anchor->>'block_id', '') is null
		and c.cleared is null
		and coalesce(n.cleared, nullif((case when n.type is null then x.anchor else n.anchor end)->>'block_id', '')) is not null`
}

// CommentHistoryRowsAtCut is an SQL expression for the history read of one post at the cut cut (a
// timestamptz literal or parameter; decision 17): the number of post_body_history rows that the
// post had at the cut, for the post whose row the alias p names: one row for each edit or delete
// event of the post that began at or after the time post_body_history began and at or before the
// cut (historyEventsCount). So the history at the cut is the first rows, as many as this number.
// An edit made before the history began wrote no row, and it does not count. A moved post's edits
// and deletes are its comment's and its message's (commentStates), and the bridge writes the
// comment's history row of each of its message's. The expression names public.events, the log as it is now, so the
// binding at the cut reads no events shadow in its place (Bind), and it tests the cut itself.
func CommentHistoryRowsAtCut(cut string) string {
	return historyEventsCount(commentStates(postKeys("p")), movedRewriteList, cut)
}

// commentsShadow is decision 2's comments: each comment whose creating event (comment.created, or
// the comment.answered of a delivery callback's reply) began at or before the cut, and each moved
// post (comments.moved) whose message's creating event did: its created_at is the message's, which
// is that event's time, the creating transaction's now() read before the message's insert, so a
// moved post is read from its row's created_at. A
// comment's own created_at is not that clock: the insert takes clock_timestamp(), later than its
// transaction's start. Columns no write changes after the insert are the row's (id, issue_key,
// author, reply_to, created_at, ask_id, artifact_id, turn, written_version, replies_to_block, answers,
// replies_to_quote and replies_to_occurrence, which the reply's insert writes beside
// replies_to_block and no edit changes, 20261125133328, and direct_session_id, broadcast_id,
// broadcast_position, moved, answer_target and note).
//   - node_kind and node_address: the row's, the address of the comment's node in graph_nodes
//     (20261109022248). It names the comment, not anything it holds, so it is the same at every
//     time; a writer of an older build left it null, and a later pass fills it.
//   - body: the body at the cut by the one-clock rule (postBodyAtCut).
//   - anchor, resolved, resolved_by, resolved_at, suggestion and edited_at: the newest payload
//     at the cut, by event id (one owner's events commit in id order), a moved post's message.*
//     events among them (commentStates); a message's payload holds no anchor, resolution or
//     suggestion, as its comment holds none.
//   - deleted_at and deleted_by: the present values (decision 14). A comment deleted after the
//     cut reads deleted with no body, and with no suggestion, which its delete cleared, as the
//     present read gives it.
//   - search: what the comments_search trigger computes, from the body at the cut, and null for a
//     comment with no issue and no document, for which the trigger computes none (20261230200014).
//
// Each read of the comment's events is a lateral join of one row, of the events whose ids the store's key functions give
// for the comment, and for its message too where it is a moved post (postKeys).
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
		case when c.issue_key is not null or c.artifact_id is not null
			then public.search_vector('', public.search_text(b.body)) end as search,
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
		c.moved as moved,
		c.answer_target as answer_target,
		c.owner, c.parties, c.target_project_keys, c.target_owner_required, c.target_parties,
		c.copied_project_keys, c.copied_owner_required, c.copied_parties,
		c.writer_project, c.writer_person, c.writer_recorded, c.writer_decides, c.writer_project_known, c.writer_origin,
		c.recipient_project, c.recipient_person, c.recipient_decided,
		c.note as note
	from public.comments c
	` + keysOnce(postKeys("c")) + `
	cross join lateral (
		select 1 from (` + ownEvents("own.ids", commentCreatedList) + `) r
		where r.created_at <= ` + cut + `
		union all
		select 1 where c.moved and c.created_at <= ` + cut + `
		limit 1
	) created
	left join lateral (
		select r.id, r.payload from (` + commentStates("own.ids") + `) r
		where r.created_at <= ` + cut + `
		order by r.id desc limit 1
	) p on true
	left join lateral (` + rewriteAfterCut(commentStates("own.ids"), movedRewriteList, cut) + `) f on true
	cross join lateral (select ` + postBodyAtCut("c", "comment_id", "p", "f", commentStates("own.ids"), movedRewriteList, cut) + ` as body) b`
}

// commentDeliveriesShadow is decision 2's comment_deliveries: each attempt of a mention whose
// insert began at or before the cut (created_at, its column's now()), or that an event at the cut
// dates. An attempt's state is dated by its newest comment.delivery receipt at the cut
// (model.CommentDeliveryEventPayload: its state, error, duplicate, mode, session and reply), read
// by the comment's id through events_comment_receipts, or by the creating event of the reply that
// answered it at the cut (state sent, as the callback writes it, api/conversations/comment_delivery_reply.go). The
// receipt of a post kept for a role with no holder names no session, and the reply that answers it
// writes its author's on the row with no receipt, so from the reply on, the session is the row's
// where the receipt names none. The columns its send wrote with that state (envelope_id,
// resolve_error) are the row's, which nothing writes again once the attempt is settled, as is
// requested_by, which the Retry that opened or resumed it wrote. An attempt of a moved post that a
// build before release 1 made is dated by its message.delivery receipt (commentReceipts;
// model.MessageDeliveryEventPayload, which names the post as message_id, holds no reply, and may
// hold an empty target, which is the post's own: the one mention it was written with), and by its
// reply's creating event, its message's, whose time a moved reply's created_at holds: the reply's
// created_at. An attempt no event at the cut dates holds a state the records cannot give (reason
// E): its state is the empty string and every column a send or a Retry writes is its default
// (delivery the empty string; session_id, envelope_id, error, resolve_error, reply_id and
// requested_by null; duplicate false). claimed_at is a sender's lease, which no record dates; it is
// null.
//   - accepted_at and accepted_as: the row's when the take is at or before the cut. The take writes
//     accepted_at as its transaction's now(), the time its comment.accepted takes.
//   - withdrawn_at: the row's from the transaction that recorded the withdrawal onward, whose
//     comment.withdrawn takes the same time.
//   - urgency and connected_only: the row's for an attempt that its receipt or its reply dates at
//     the cut, which the attempt's insert wrote; null for one no event dates.
//   - command_outcome and command_outcome_at: the row's for an attempt so dated, once the
//     transaction that recorded the outcome is at or before the cut.
//   - queues_unknown_session: the immutable delivery rule written when the attempt is inserted.
func commentDeliveriesShadow(cut string) string {
	return `select d.comment_id as comment_id,
		d.target as target,
		d.attempt as attempt,
		case when r.id is not null then coalesce(r.payload->>'delivery', d.delivery)
			when y.id is not null then d.delivery else '' end as delivery,
		case when y.id is not null then coalesce(nullif(r.payload->>'session_id', ''), d.session_id)
			when r.id is not null then nullif(r.payload->>'session_id', '') end as session_id,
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
		case when r.id is not null or y.id is not null then d.requested_by end as requested_by,
		d.project_key,
		d.target_project_keys, d.target_owner_required, d.target_parties,
		d.copied_project_keys, d.copied_owner_required, d.copied_parties,
		d.error_author,
		case when d.accepted_at <= ` + cut + ` then d.accepted_at end as accepted_at,
		case when d.accepted_at <= ` + cut + ` then d.accepted_as end as accepted_as,
		case when r.id is not null or y.id is not null then d.urgency end as urgency,
		case when r.id is not null or y.id is not null then d.connected_only end as connected_only,
		case when d.withdrawn_at <= ` + cut + ` then d.withdrawn_at end as withdrawn_at,
		case when (r.id is not null or y.id is not null) and d.command_outcome_at <= ` + cut + `
			then d.command_outcome end as command_outcome,
		case when (r.id is not null or y.id is not null) and d.command_outcome_at <= ` + cut + `
			then d.command_outcome_at end as command_outcome_at,
		d.queues_unknown_session as queues_unknown_session,
		d.owner, d.parties,
		case when d.send_queued_at <= ` + cut + ` then d.send_event_id end as send_event_id,
		case when d.send_queued_at <= ` + cut + ` then d.send_event_owner end as send_event_owner,
		case when d.send_queued_at <= ` + cut + ` then d.send_event_seq end as send_event_seq,
		case when d.send_queued_at <= ` + cut + ` then d.send_key end as send_key,
		case when d.send_queued_at <= ` + cut + ` then d.send_queued_at end as send_queued_at,
		case when d.send_queued_at <= ` + cut + ` then d.send_tries end as send_tries,
		case when d.send_first_tried_at <= ` + cut + ` then d.send_first_tried_at end as send_first_tried_at,
		null::timestamptz as send_next_try_at,
		case when d.send_ended_at <= ` + cut + ` then d.send_last_error end as send_last_error,
		null::text as send_holder,
		null::bigint as send_holder_epoch,
		case when d.send_ended_at <= ` + cut + ` then d.send_ended_at end as send_ended_at,
		case when d.send_ended_at <= ` + cut + ` then d.send_outcome end as send_outcome,
		case when d.send_ended_at <= ` + cut + ` then d.send_receipt_event_id end as send_receipt_event_id,
		null::jsonb as send_ended_envelopes,
		case when d.write_receipt_at <= ` + cut + ` then d.write_receipt
			when d.write_receipt_promised_at <= ` + cut + ` then 'pending' end as write_receipt,
		case when d.write_receipt_at <= ` + cut + ` then d.write_receipt_at
			when d.write_receipt_promised_at <= ` + cut + ` then d.write_receipt_promised_at end as write_receipt_at,
		case when d.write_receipt_promised_at <= ` + cut + ` then d.write_receipt_promised_at end as write_receipt_promised_at
	from public.comment_deliveries d
	join public.comments c on c.id = d.comment_id
	left join lateral (
		select receipt.id, receipt.payload from (` + commentReceipts("c") + `) receipt
		where receipt.target = d.target and receipt.payload->>'attempt' = d.attempt::text
			and receipt.created_at <= ` + cut + `
		order by receipt.id desc limit 1
	) r on true
	left join lateral (
		select 1 as id from (` + commentEvents("d.reply_id", commentCreatedList) + `) reply
		where d.reply_id is not null and reply.created_at <= ` + cut + `
		union all
		select 1 from public.comments moved_reply
		where moved_reply.id = d.reply_id and moved_reply.moved and moved_reply.created_at <= ` + cut + `
		limit 1
	) y on true
	where d.created_at <= ` + cut + ` or r.id is not null or y.id is not null`
}

// PostsAttemptedTo selects from comment_deliveries, the rows as they are now, the comment_id of
// each post with an attempt to session created from since to an hour after the cut (rowClockMargin),
// once each. A read at a cut of one session's posts looks up the attempts on each of them, and tests
// the session of what it built. It misses none: an attempt whose receipt or reply names a session
// has that session on its row ever after.
func PostsAttemptedTo(session, since, cut string) string {
	return `select distinct sent.comment_id from public.comment_deliveries sent
		where sent.session_id = ` + session + ` and sent.created_at >= ` + since + `
			and sent.created_at <= ` + cut + ` + ` + rowClockMargin
}
