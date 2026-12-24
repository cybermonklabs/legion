package inboxsql

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const CommentColumns = `id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text, turn, resolved, resolved_by, resolved_at, edited_at, suggestion, created_at, replies_to_block, answers::text, deleted_at, deleted_by`

const CommentThreadColumns = `c.id, c.issue_key, c.artifact_id, c.author, c.body, c.anchor, c.reply_to,
		c.ask_id, c.turn, c.resolved, c.resolved_by, c.resolved_at, c.edited_at, c.suggestion, c.created_at, c.replies_to_block,
		c.answers, c.deleted_at, c.deleted_by`

const AskReplyChains = `
		with recursive replies as (
			select c.ask_id as thread_id, ` + CommentThreadColumns + `
			from comments c
			where c.ask_id = any($1::uuid[])
			union
			select r.thread_id, ` + CommentThreadColumns + `
			from comments c join replies r on c.reply_to = r.id
		)
		select ` + CommentColumns + `, thread_id::text
		from replies
		order by thread_id, created_at, id`

const CommentDeliveryColumns = `comment_id::text, target, attempt, delivery, session_id, envelope_id, duplicate, state, error, resolve_error, reply_id::text, created_at`

const CommentMentionColumns = `comment_id::text, target, null::integer, delivery, resolved_session_id, null::text, null::boolean, null::text, null::text, null::text, null::text, null::timestamptz`

const CommentMentionAtCut = `($2::timestamptz is null or added_at is null or added_at <= $2)`

const CommentSideTablesAtCut = commentSideTables + ` and ` + CommentMentionAtCut + commentSideTablesOrder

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

const RewriteHeartbeatLapse = 15 * time.Second

func StoppedRewrite(alias, bound string) string {
	return fmt.Sprintf("(%[1]s.finished_at is null and coalesce(case when %[1]s.heartbeat_at >= %[1]s.started_at "+
		"then %[1]s.heartbeat_at < now() - interval '%[2]d seconds' end, %[1]s.started_at <= now() - %[3]s))",
		alias, RewriteHeartbeatLapse/time.Second, bound)
}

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

func AskEventsSource(ctx context.Context) (from, filter string) {
	if cut, atCut := asof.CutFrom(ctx); atCut {
		return asof.AskEventsAtCut("$1::text[]", cut.Literal()), `true`
	}
	return `events e`, `e.payload->>'id' = any($1::text[])`
}
