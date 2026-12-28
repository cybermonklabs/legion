package inboxsql

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// CommentColumns is the comments select list scanComment reads, in scan order.
const CommentColumns = `id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text, turn, resolved, resolved_by, resolved_at, edited_at, suggestion, created_at, replies_to_block, answers::text, deleted_at, deleted_by`

// CommentThreadColumns is CommentColumns without the ::text casts, qualified to the comments
// alias `c`. A recursive walk joins c.reply_to to the visited row's id, so those columns have
// to stay uuid inside the CTE; and a recursive union cannot take c.* because comments.search
// is a tsvector, which has no hash operator.
const CommentThreadColumns = `c.id, c.issue_key, c.artifact_id, c.author, c.body, c.anchor, c.reply_to,
		c.ask_id, c.turn, c.resolved, c.resolved_by, c.resolved_at, c.edited_at, c.suggestion, c.created_at, c.replies_to_block,
		c.answers, c.deleted_at, c.deleted_by`

const askReplyChainsSeed = `
		with recursive replies as (
			select c.ask_id as thread_id, ` + CommentThreadColumns + `
			from comments c
			where c.ask_id = any($1::uuid[])
			union
			select r.thread_id, ` + CommentThreadColumns + `
			from `

const askReplyChainsAnswer = `
		)
		select ` + CommentColumns + `, thread_id::text
		from replies
		order by thread_id, created_at, id`

// AskReplyChains hydrates every Inbox card's thread in one walk: the same recursion
// as replyChainQuery, seeded from a set of asks and carrying the ask each row belongs to, so a
// comment under two asks yields one row per ask. Planned by query_plan_test.go too.
const AskReplyChains = askReplyChainsSeed + `comments c join replies r on c.reply_to = r.id` + askReplyChainsAnswer

// AskReplyChainsAtCut is AskReplyChains for a read at a cut: it finds the replies to each comment by that comment's id.
// PostgreSQL does not see what the past of a comment costs to read, so it can plan the join of AskReplyChains to read
// the past of every reply there is.
const AskReplyChainsAtCut = askReplyChainsSeed +
	`replies r cross join lateral (select c.* from comments c where c.reply_to = r.id offset 0) c` + askReplyChainsAnswer

// ProjectAsks is the SQL array of the ids (text[]) of the asks that the project named by the SQL expression project
// owns, or of every ask that the reader may see where project is empty: the asks whose state at a cut decides whether
// the Inbox lists them (InboxListedAsks), for asof.ListAsks.
func ProjectAsks(project string) string {
	return `array(select k.id::text from public.asks k where ` + project + ` = ''
		or k.issue_key = any(array(select i.key from public.issues i where i.project_key = ` + project + `))
		or k.artifact_id = any(array(select d.id from public.artifacts d where d.project_key = ` + project + `)))`
}

// OpenAsks is the SQL array of the ids (uuid[]) of the asks that are open.
const OpenAsks = `array(select a.id from asks a where a.state = 'open')`

// AskReplies is the SQL array of the ids (text[]) of the comments that LastReplyJoin reads of the asks whose ids the SQL
// array asks (uuid[]) holds, for asof.ListComments.
func AskReplies(asks string) string {
	return `array(select c.id::text from public.comments c where c.ask_id = any(` + asks + `))`
}

// AskThreadComments is AskReplies with the replies to those comments, which AskReplyChains reads.
func AskThreadComments(asks string) string {
	return `array(with recursive threaded as (
			select c.id from public.comments c where c.ask_id = any(` + asks + `)
			union
			select c.id from public.comments c join threaded t on c.reply_to = t.id
		) select t.id::text from threaded t)`
}

// CommentDeliveryColumns is the comment_deliveries select list scanCommentDelivery reads, in
// scan order. Keep CommentMentionColumns and the scope arm in scopedCommentSideTablesQuery
// aligned with it.
const CommentDeliveryColumns = `comment_id::text, target, attempt, delivery, session_id, envelope_id, duplicate, state, error, resolve_error, reply_id::text, created_at`

// CommentMentionColumns is the comment_mentions select list that CommentSideTables unions
// with CommentDeliveryColumns. It must list the same columns in the same order and types as
// CommentDeliveryColumns, a typed null where a mention has no value: a column it lacks fails the
// union, and a column out of place is read as another. scanCommentSideTables reads a mention's
// comment id, target, delivery and resolved session id by their places in this list.
const CommentMentionColumns = `comment_id::text, target, null::integer, delivery, resolved_session_id, null::text, null::boolean, null::text, null::text, null::text, null::text, null::timestamptz`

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
// in a materialized step of their own by the event ids that dispatch_ask_event_keys gives for the
// whole page, which searches events_ask_payload_id once: a policy keeps a request's own test of
// payload->>'id' out of that index.
var AskRewrites = `
	with edits as materialized (
		select e.id, e.created_at, e.payload
		from events e
		where e.type = 'ask.edited'
		  and e.id = any(array(select found.id from public.dispatch_ask_event_keys($1::uuid[]::text[]) found))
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
// and the test of the event ids that dispatch_ask_event_keys finds for all of those asks through
// events_ask_payload_id. At the cut that ctx carries it is asof.AskEventsAtCut, which holds those
// asks' events alone, and true. Only a read at a cut may take events_ask_state (migration
// 20261120004316, TestPresentAskReadsDoNotUseEventsAskState).
func AskEventsSource(ctx context.Context) (from, filter string) {
	if cut, atCut := asof.CutFrom(ctx); atCut {
		return asof.AskEventsAtCut("$1::text[]", cut.Literal()), `true`
	}
	return `events e`, `e.id = any(array(select found.id from public.dispatch_ask_event_keys($1::text[]) found))`
}
