import type { SQL } from "bun";
import { z } from "zod";
import type { TimeWindow } from "./windows.ts";

const instant = z.string().transform((value) => new Date(value).toISOString());

const AttemptRow = z.object({
  target: z.string(),
  attempt: z.number(),
  delivery: z.enum(["btw", "aside", "steer"]),
  sessionId: z.string().nullable(),
  resolvedSessionId: z.string().nullable(),
  envelopeId: z.string().nullable(),
  state: z.enum(["pending", "sent", "queued", "failed"]),
  error: z.string().nullable(),
  resolveError: z.string().nullable(),
  replyId: z.string().nullable(),
  requestedByKind: z.string().nullable(),
  createdAt: instant,
  withdrawnAt: instant.nullable(),
  mentionAddedAt: instant.nullable(),
});
const CommentRow = z.object({
  id: z.string(),
  authorKind: z.string(),
  authorId: z.string(),
  createdAt: instant,
  askId: z.string().nullable(),
  events: z.array(
    z.object({
      id: z.string(),
      type: z.string(),
      createdAt: instant,
      publishedAt: instant.nullable(),
      publishedDestinations: z.array(z.string()),
      refusedDestinations: z.record(z.string(), z.string()),
    })
  ),
  attempts: z.array(AttemptRow),
});

export type Attempt = z.infer<typeof AttemptRow>;
export type CommentRecord = z.infer<typeof CommentRow>;

const MOVED = "coalesce((to_jsonb(c) ->> 'moved')::boolean, false)";
const WRITTEN_AS_A_MESSAGE = "coalesce((to_jsonb(d) ->> 'queues_unknown_session')::boolean, false)";

const written = (table: string): string =>
  `${table}.created_at >= $1::text::timestamptz and ${table}.created_at < $2::text::timestamptz`;

const COMMENTS = `
  select c.id, c.author, c.created_at, c.ask_id, null as target from comments c
  where (c.issue_key is not null or c.artifact_id is not null)`;

const COMMENTS_BEFORE = `${COMMENTS} and ${written("c")} and not ${MOVED}`;

const COMMENTS_AFTER = `${COMMENTS} and (${written("c")} or c.id in (
    select m.comment_id from comment_mentions m
    where m.added_at >= $1::text::timestamptz and m.added_at < $2::text::timestamptz
  ) and c.created_at < $1::text::timestamptz and c.issue_key is not null and ${MOVED})`;

const MESSAGES = `
  select m.id, m.author, m.created_at, null::uuid as ask_id, m.target from messages m
  where m.issue_key is not null and ${written("m")}`;

const COMMENT_ATTEMPTS = `
  select d.target, d.attempt, d.delivery, d.session_id, m.resolved_session_id, d.envelope_id,
    d.state, d.error, d.resolve_error, d.reply_id, d.created_at, m.added_at,
    to_jsonb(d) ->> 'withdrawn_at' as withdrawn_at,
    case when d.attempt > 1 or not ${WRITTEN_AS_A_MESSAGE} then d.requested_by end as retried_by
  from comment_deliveries d
  left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
  where d.comment_id = p.id`;

const MESSAGE_ATTEMPTS = `
  select p.target, d.attempt, d.delivery, nullif(d.session_id, '') as session_id,
    null as resolved_session_id, d.envelope_id, d.state, d.error, null as resolve_error,
    d.reply_id, d.created_at, null as added_at, d.withdrawn_at,
    case when d.attempt > 1 then d.requested_by end as retried_by
  from message_deliveries d
  where d.message_id = p.id`;

const eventsOf = (type: string, stored: string): string => `
  select id, '${type}' as type, created_at, published_at, published_destinations,
    refused_destinations
  from events
  where type in (${stored}) and payload ->> 'id' = p.id::text`;

const recordsOf = (posts: string, attempts: string): string => `
  select coalesce(json_agg(json_build_object(
    'id', p.id, 'authorKind', p.author ->> 'kind', 'authorId', coalesce(p.author ->> 'id', ''),
    'createdAt', p.created_at, 'askId', p.ask_id,
    'events', (
      select coalesce(json_agg(json_build_object(
        'id', e.id::text, 'type', e.type, 'createdAt', e.created_at, 'publishedAt', e.published_at,
        'publishedDestinations', e.published_destinations,
        'refusedDestinations', coalesce(e.refused_destinations, '{}'::jsonb)
      ) order by e.id), '[]'::json)
      from (
        ${eventsOf("comment.created", "'comment.created'")}
        union all ${eventsOf("comment.edited", "'comment.edited'")}
        union all ${eventsOf("comment.created", "'message.created', 'message.answered'")}
        union all ${eventsOf("comment.edited", "'message.edited'")}
      ) e
    ),
    'attempts', (
      select coalesce(json_agg(json_build_object(
        'target', a.target, 'attempt', a.attempt, 'delivery', a.delivery,
        'sessionId', a.session_id, 'resolvedSessionId', a.resolved_session_id,
        'envelopeId', a.envelope_id, 'state', a.state, 'error', a.error,
        'resolveError', a.resolve_error, 'replyId', a.reply_id,
        'requestedByKind', a.retried_by ->> 'kind', 'createdAt', a.created_at,
        'withdrawnAt', a.withdrawn_at, 'mentionAddedAt', a.added_at
      ) order by a.target, a.attempt), '[]'::json)
      from (${attempts}) a
    )
  ) order by p.created_at, p.id), '[]'::json)::text as records
  from (${posts}) p
  where p.author ->> 'kind' in ('user', 'session')`;

export async function readComments(
  sql: SQL,
  window: TimeWindow,
  after: boolean
): Promise<CommentRecord[]> {
  const queries = after
    ? [recordsOf(COMMENTS_AFTER, COMMENT_ATTEMPTS)]
    : [recordsOf(COMMENTS_BEFORE, COMMENT_ATTEMPTS), recordsOf(MESSAGES, MESSAGE_ATTEMPTS)];
  return sql.begin("isolation level repeatable read read only", async (transaction) => {
    await transaction.unsafe("set local statement_timeout = 0");
    const comments: CommentRecord[] = [];
    for (const query of queries) {
      const rows: { records: string }[] = await transaction.unsafe(query, [window.from, window.to]);
      comments.push(...z.array(CommentRow).parse(JSON.parse(rows[0]?.records ?? "[]")));
    }
    return comments;
  });
}
