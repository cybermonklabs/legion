package inboxsql

// CommentColumns is the comments select list scanComment reads, in scan order.
const CommentColumns = `id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text, turn, resolved, resolved_by, resolved_at, edited_at, suggestion, created_at, replies_to_block, answers::text, deleted_at, deleted_by, direct_session_id, broadcast_id::text, moved, note, check_in_id::text, check_in_due_at`

// CommentThreadColumns is CommentColumns without the ::text casts, qualified to the comments
// alias `c`. A recursive walk joins c.reply_to to the visited row's id, so those columns have
// to stay uuid inside the CTE; and a recursive union cannot take c.* because comments.search
// is a tsvector, which has no hash operator.
const CommentThreadColumns = `c.id, c.issue_key, c.artifact_id, c.author, c.body, c.anchor, c.reply_to,
		c.ask_id, c.turn, c.resolved, c.resolved_by, c.resolved_at, c.edited_at, c.suggestion, c.created_at, c.replies_to_block,
		c.answers, c.deleted_at, c.deleted_by, c.direct_session_id, c.broadcast_id, c.moved, c.note, c.check_in_id, c.check_in_due_at`

// AskReplyChains hydrates every Inbox card's thread in one walk: the same recursion
// as replyChainQuery, seeded from a set of asks and carrying the ask each row belongs to, so a
// comment under two asks yields one row per ask. Planned by query_plan_test.go too.
const AskReplyChains = `
		with recursive replies as (
			select c.ask_id as thread_id, ` + CommentThreadColumns + `
			from comments c
			where c.ask_id = any($1::uuid[])
			union
			select r.thread_id, ` + CommentThreadColumns + `
			from replies r
			join lateral (
				select ` + CommentThreadColumns + `
				from comments c where c.reply_to = r.id
				offset 0
			) c on true
		)
		select ` + CommentColumns + `, thread_id::text
		from replies
		order by thread_id, created_at, id`

// CommentDeliveryColumns is the comment_deliveries select list scanCommentDelivery reads, in
// scan order. Keep CommentMentionColumns and the scope arm in scopedCommentSideTablesQuery
// aligned with it.
const CommentDeliveryColumns = `comment_id::text, target, attempt, delivery, session_id, envelope_id, duplicate, state, error, ` +
	`resolve_error, reply_id::text, created_at, requested_by, accepted_at, accepted_as, withdrawn_at, urgency, ` +
	`connected_only is not null, command_outcome, queues_unknown_session, write_receipt, write_receipt_at`

// CommentDeliveryColumnsOf is CommentDeliveryColumns over the comment_deliveries row a statement
// names row, for a statement whose other tables share a column name with it.
func CommentDeliveryColumnsOf(row string) string {
	return row + `.comment_id::text, ` + row + `.target, ` + row + `.attempt, ` + row + `.delivery, ` + row + `.session_id, ` +
		row + `.envelope_id, ` + row + `.duplicate, ` + row + `.state, ` + row + `.error, ` + row + `.resolve_error, ` +
		row + `.reply_id::text, ` + row + `.created_at, ` + row + `.requested_by, ` + row + `.accepted_at, ` +
		row + `.accepted_as, ` + row + `.withdrawn_at, ` + row + `.urgency, ` + row + `.connected_only is not null, ` +
		row + `.command_outcome, ` + row + `.queues_unknown_session, ` + row + `.write_receipt, ` + row + `.write_receipt_at`
}

// CommentMentionColumns is the comment_mentions select list that CommentSideTables unions
// with CommentDeliveryColumns. It must list the same columns in the same order and types as
// CommentDeliveryColumns, a typed null where a mention has no value: a column it lacks fails the
// union, and a column out of place is read as another. scanCommentSideTables reads a mention's
// comment id, target, delivery, resolved session id and the time an edit added it by their places in
// this list.
const CommentMentionColumns = `comment_id::text, target, null::integer, delivery, resolved_session_id, null::text, null::boolean, ` +
	`null::text, null::text, null::text, null::text, added_at, null::jsonb, null::timestamptz, null::text, ` +
	`null::timestamptz, null::text, null::boolean, null::text, null::boolean, null::text, null::timestamptz`

// CommentMentionAtCut keeps a mention written with its comment or added by an edit at or
// before the cut ($2). A null cut keeps every mention.
const CommentMentionAtCut = `($2::timestamptz is null or added_at is null or added_at <= $2)`

// CommentSideTablesAtCut reads the same columns as CommentSideTables, filtering the mentions
// by the cut ($2) but leaving the delivery attempts unchanged.
const CommentSideTablesAtCut = commentSideTables + ` and ` + CommentMentionAtCut + commentSideTablesOrder

// CommentSideTables reads the mentions and the delivery attempts of the comments $1 names, in
// one statement. Both tables can have rows without a match in the other. Keep them separate so an
// attempt neither duplicates a mention nor needs one to be returned: an attempt's row selects
// CommentDeliveryColumns and a mention's CommentMentionColumns, and each ends with its kind, the
// column named mention, false for an attempt and true for a mention, which scanCommentSideTables
// finds by that name.
const CommentSideTables = commentSideTables + commentSideTablesOrder

const commentSideTables = `
	select ` + CommentDeliveryColumns + `, false as mention
	from comment_deliveries
	where comment_id = any($1::uuid[])
	union all
	select ` + CommentMentionColumns + `, true
	from comment_mentions
	where comment_id = any($1::uuid[])`

const commentSideTablesOrder = `
	order by comment_id, target, attempt
`
