package inboxsql

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// CommentColumns is the comments select list scanComment reads, in scan order.
const CommentColumns = `id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text, turn, resolved, resolved_by, resolved_at, edited_at, suggestion, created_at, replies_to_block, answers::text, deleted_at, deleted_by, direct_session_id, broadcast_id::text, moved`

// CommentThreadColumns is CommentColumns without the ::text casts, qualified to the comments
// alias `c`. A recursive walk joins c.reply_to to the visited row's id, so those columns have
// to stay uuid inside the CTE; and a recursive union cannot take c.* because comments.search
// is a tsvector, which has no hash operator.
const CommentThreadColumns = `c.id, c.issue_key, c.artifact_id, c.author, c.body, c.anchor, c.reply_to,
		c.ask_id, c.turn, c.resolved, c.resolved_by, c.resolved_at, c.edited_at, c.suggestion, c.created_at, c.replies_to_block,
		c.answers, c.deleted_at, c.deleted_by, c.direct_session_id, c.broadcast_id, c.moved`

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
	`connected_only is not null, command_outcome, write_receipt, write_receipt_at`

// CommentDeliveryColumnsOf is CommentDeliveryColumns over the comment_deliveries row a statement
// names row, for a statement whose other tables share a column name with it.
func CommentDeliveryColumnsOf(row string) string {
	return row + `.comment_id::text, ` + row + `.target, ` + row + `.attempt, ` + row + `.delivery, ` + row + `.session_id, ` +
		row + `.envelope_id, ` + row + `.duplicate, ` + row + `.state, ` + row + `.error, ` + row + `.resolve_error, ` +
		row + `.reply_id::text, ` + row + `.created_at, ` + row + `.requested_by, ` + row + `.accepted_at, ` +
		row + `.accepted_as, ` + row + `.withdrawn_at, ` + row + `.urgency, ` + row + `.connected_only is not null, ` +
		row + `.command_outcome, ` + row + `.write_receipt, ` + row + `.write_receipt_at`
}

// CommentMentionColumns is the comment_mentions select list that CommentSideTables unions
// with CommentDeliveryColumns. It must list the same columns in the same order and types as
// CommentDeliveryColumns, a typed null where a mention has no value: a column it lacks fails the
// union, and a column out of place is read as another. scanCommentSideTables reads a mention's
// comment id, target, delivery, resolved session id and the time an edit added it by their places in
// this list.
const CommentMentionColumns = `comment_id::text, target, null::integer, delivery, resolved_session_id, null::text, null::boolean, ` +
	`null::text, null::text, null::text, null::text, added_at, null::jsonb, null::timestamptz, null::text, ` +
	`null::timestamptz, null::text, null::boolean, null::text, null::text, null::timestamptz`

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

// RewriteHeartbeatLapse is how long a running Rewrite can go without a heartbeat.
const RewriteHeartbeatLapse = 15 * time.Second

// StoppedRewrite reports whether the unfinished run's heartbeat has lapsed. A
// heartbeat older than the run belongs to its predecessor; use the run's bound
// for that row and for a row with no heartbeat. bound is a trusted SQL interval expression.
func StoppedRewrite(alias, bound string) string {
	return fmt.Sprintf("(%[1]s.finished_at is null and coalesce(case when %[1]s.heartbeat_at >= %[1]s.started_at "+
		"then %[1]s.heartbeat_at < now() - interval '%[2]d seconds' end, %[1]s.started_at <= now() - %[3]s))",
		alias, RewriteHeartbeatLapse/time.Second, bound)
}

// AskRewrites reads, $1 the ask ids and $2 askRewriteBound, each ask's newest ask.edited
// and its ask_rewrites row, for the asks that have a rewrite's edit or a row. The edits are read
// by ask id in a materialized step of their own, as the other present ask reads do: its type and
// its payload->>'id' are the predicate and the key of the partial index events_ask_payload_id, so
// the read seeks that index by ask id rather than scanning events in id order for each ask.
var AskRewrites = `
	with edits as materialized (
		select e.id, e.created_at, e.payload
		from events e
		where e.type = 'ask.edited' and e.payload->>'id' = any($1::uuid[]::text[])
	),
	newest as (
		select distinct on (payload->>'id') payload->>'id' as ask_id, created_at, payload
		from edits
		order by payload->>'id', id desc
	)
	select k.id::text, e.created_at, e.payload->'previous', e.payload->'rewrite',
		r.state, r.started_at, r.finished_at, r.heartbeat_at, r.original, coalesce(r.reason, ''), coalesce(r.instructions, ''),
		coalesce(r.state = 'rewriting' and not ` + StoppedRewrite("r", "$2::interval") + `, false)
	from unnest($1::uuid[]) as k(id)
	left join newest e on e.ask_id = k.id::text
	left join ask_rewrites r on r.ask_id = k.id
	where e.payload ? 'rewrite' or r.ask_id is not null`

// AskEventsSource is where a read of the edits or the answers of the asks whose ids $1 holds
// (text[]) reads their events, aliased e: from is the from item, and filter the test of its events
// that it needs, which the read joins to its own tests with `and`. At the present it is `events e`
// and the test of each event's ask id, which a read of one type takes through
// events_ask_payload_id. At the cut that ctx carries it is asof.AskEventsAtCut, which holds those
// asks' events alone, and true. Only a read at a cut may take events_ask_state (migration
// 20261120004316, TestPresentAskReadsDoNotUseEventsAskState).
func AskEventsSource(ctx context.Context) (from, filter string) {
	if cut, atCut := asof.CutFrom(ctx); atCut {
		return asof.AskEventsAtCut("$1::text[]", cut.Literal()), `true`
	}
	return `events e`, `e.payload->>'id' = any($1::text[])`
}
