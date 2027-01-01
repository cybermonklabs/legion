import type { SQL } from "bun";
import { z } from "zod";
import { partsOf, type TimeWindow } from "./windows.ts";

export const DATABASE_VARIABLE = "OLDER_PLUGIN_CASES_DATABASE_URL";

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
  settledAt: instant.nullable(),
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

const DirectRow = CommentRow.extend({
  broadcast: z.boolean(),
  command: z.boolean(),
  words: z.string(),
});

export type Attempt = z.infer<typeof AttemptRow>;
export type CommentRecord = z.infer<typeof CommentRow>;
export type DirectPost = z.infer<typeof DirectRow>;

const AGENT_SUBJECT =
  /^notifications\.(?:agent\.(?:[^.]+\.)?|dispatch\.agent\.[^.]+\.)(?<session>[^.]+)$/;

export const subjectSession = (subject: string): string | undefined =>
  AGENT_SUBJECT.exec(subject)?.groups?.session;

export function attemptSession(attempt: Attempt): string | undefined {
  if (attempt.sessionId) return attempt.sessionId;
  if (attempt.target.startsWith("session:")) return attempt.target.slice("session:".length);
  return attempt.resolvedSessionId ?? undefined;
}

export function sessionsOf(comment: CommentRecord): string[] {
  const sessions = [
    ...comment.attempts.map(attemptSession),
    ...comment.events.flatMap((event) =>
      [...event.publishedDestinations, ...Object.keys(event.refusedDestinations)].map(
        subjectSession
      )
    ),
  ];
  return [...new Set(sessions.filter((id) => id !== undefined))].sort();
}

function sentSince<Post extends CommentRecord>(comment: Post, from: number): Post {
  if (Date.parse(comment.createdAt) >= from) return comment;
  const since = ({ createdAt }: { readonly createdAt: string }): boolean =>
    Date.parse(createdAt) >= from;
  return {
    ...comment,
    events: comment.events.filter(since),
    attempts: comment.attempts.filter(since),
  };
}

const written = (table: string): string =>
  `${table}.created_at >= $1::text::timestamptz and ${table}.created_at < $2::text::timestamptz`;

const COMMENTS = `
  select c.id, c.author, c.created_at, c.ask_id from comments c
  where (c.issue_key is not null or c.artifact_id is not null) and (${written("c")} or c.id in (
    select m.comment_id from comment_mentions m
    where m.added_at >= $1::text::timestamptz and m.added_at < $2::text::timestamptz
  ) and c.created_at < $1::text::timestamptz and c.issue_key is not null and c.moved)`;

const DIRECT_COMMENTS = `
  select c.id, c.author, c.created_at, c.ask_id, c.body, c.broadcast_id from comments c
  where c.issue_key is null and c.artifact_id is null and c.id in (
    select d.comment_id from comment_deliveries d where ${written("d")}
  )`;

const OF_A_DIRECT_POST = `,
    'broadcast', p.broadcast_id is not null, 'command', p.body ~ '^(/|!\\s*\\S)',
    'words', encode(sha256(convert_to(btrim(p.body, E' \\t\\r\\n'), 'UTF8')), 'hex')`;

const ATTEMPTS = `
  select d.target, d.attempt, d.delivery, d.session_id, m.resolved_session_id, d.envelope_id,
    d.state, d.error, d.resolve_error, d.reply_id, d.created_at, m.added_at, d.withdrawn_at,
    case when d.attempt > 1 or not d.queues_unknown_session then d.requested_by end as retried_by
  from comment_deliveries d
  left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
  where d.comment_id = p.id`;

const eventsOf = (types: string): string => `
  select id, case when type like '%.edited' then 'comment.edited' else 'comment.created' end as type,
    created_at, published_at, published_destinations, refused_destinations
  from event_delivery
  where type in (${types}) and payload ->> 'id' = p.id::text`;

const recordsOf = (posts: string, more: string = ""): string => `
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
        ${eventsOf("'comment.created', 'comment.edited'")}
        union all ${eventsOf("'message.created', 'message.answered', 'message.edited'")}
      ) e
    ),
    'attempts', (
      select coalesce(json_agg(json_build_object(
        'target', a.target, 'attempt', a.attempt, 'delivery', a.delivery,
        'sessionId', a.session_id, 'resolvedSessionId', a.resolved_session_id,
        'envelopeId', a.envelope_id, 'state', a.state, 'error', a.error,
        'resolveError', a.resolve_error, 'replyId', a.reply_id,
        'requestedByKind', a.retried_by ->> 'kind', 'createdAt', a.created_at,
        'settledAt', (
          select i.settled_at from delivery_intents i
          where i.post_kind = 'comment' and i.post_id = p.id and i.target = a.target
            and i.attempt = a.attempt
        ),
        'withdrawnAt', a.withdrawn_at, 'mentionAddedAt', a.added_at
      ) order by a.target, a.attempt), '[]'::json)
      from (${ATTEMPTS}) a
    )${more}
  ) order by p.created_at, p.id), '[]'::json)::text as records
  from (${posts}) p
  where p.author ->> 'kind' in ('user', 'session')`;

async function readRecords<Post extends CommentRecord>(
  connect: () => SQL,
  window: TimeWindow,
  query: string,
  row: z.ZodType<Post>
): Promise<Post[]> {
  const comments = new Map<string, Post>();
  for (const { from, to } of partsOf(window)) {
    const sql = connect();
    let rows: { records: string }[] = [];
    try {
      await sql.begin("isolation level repeatable read read only", async (transaction) => {
        rows = await transaction.unsafe(query, [from, to]);
      });
    } finally {
      await sql.close();
    }
    for (const read of z.array(row).parse(JSON.parse(rows[0]?.records ?? "[]"))) {
      const comment = sentSince(read, Date.parse(window.from));
      if (comment.askId !== null || sessionsOf(comment).length > 0) {
        comments.set(comment.id, comment);
      }
    }
  }
  return [...comments.values()];
}

export const readComments = (connect: () => SQL, window: TimeWindow): Promise<CommentRecord[]> =>
  readRecords(connect, window, recordsOf(COMMENTS), CommentRow);

export const readDirectPosts = (connect: () => SQL, window: TimeWindow): Promise<DirectPost[]> =>
  readRecords(connect, window, recordsOf(DIRECT_COMMENTS, OF_A_DIRECT_POST), DirectRow);
