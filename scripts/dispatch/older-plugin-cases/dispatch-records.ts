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

/** One attempt of a comment's mention, as `comment_deliveries` and its `comment_mentions` hold it. */
export type Attempt = z.infer<typeof AttemptRow>;
/** One comment with the events that carry its text and the attempts of its mentions. */
export type CommentRecord = z.infer<typeof CommentRow>;

/** The tables the count reads. */
export const READ_TABLES = [
  "comments",
  "comment_mentions",
  "comment_deliveries",
  "events",
] as const;

const MOVED = "coalesce((to_jsonb(c) ->> 'moved')::boolean, false)";

const WRITTEN = `
  select c.id from comments c
  where c.created_at >= $1::text::timestamptz and c.created_at < $2::text::timestamptz`;

const OLDER_AND_GIVEN_A_MENTION = `
  select c.id from comment_mentions m
  join comments c on c.id = m.comment_id
  where m.added_at >= $1::text::timestamptz and m.added_at < $2::text::timestamptz
    and c.created_at < $1::text::timestamptz and c.issue_key is not null and ${MOVED}`;

const recordsOf = (selected: string, condition: string): string => `
  with selected as (${selected})
  select coalesce(json_agg(json_build_object(
    'id', c.id, 'authorKind', c.author ->> 'kind', 'authorId', coalesce(c.author ->> 'id', ''),
    'createdAt', c.created_at, 'askId', c.ask_id,
    'events', (
      select coalesce(json_agg(json_build_object(
        'id', e.id::text, 'type', e.type, 'createdAt', e.created_at, 'publishedAt', e.published_at,
        'publishedDestinations', e.published_destinations,
        'refusedDestinations', coalesce(e.refused_destinations, '{}'::jsonb)
      ) order by e.id), '[]'::json)
      from events e
      where e.type in ('comment.created', 'comment.edited') and e.payload ->> 'id' = c.id::text
    ),
    'attempts', (
      select coalesce(json_agg(json_build_object(
        'target', d.target, 'attempt', d.attempt, 'delivery', d.delivery,
        'sessionId', d.session_id, 'resolvedSessionId', m.resolved_session_id,
        'envelopeId', d.envelope_id, 'state', d.state, 'error', d.error,
        'resolveError', d.resolve_error, 'replyId', d.reply_id,
        'requestedByKind', d.requested_by ->> 'kind', 'createdAt', d.created_at,
        'withdrawnAt', to_jsonb(d) ->> 'withdrawn_at', 'mentionAddedAt', m.added_at
      ) order by d.target, d.attempt), '[]'::json)
      from comment_deliveries d
      left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
      where d.comment_id = c.id
    )
  ) order by c.created_at, c.id), '[]'::json)::text as records
  from comments c
  where c.id in (select id from selected)
    and (c.issue_key is not null or c.artifact_id is not null)
    and c.author ->> 'kind' in ('user', 'session')
    and ${condition}`;

/**
 * Reads the comments of a window, each on an issue or a document. A window after the release also
 * has each older message to which an edit in the window added a mention. One before it leaves out
 * the messages that the release moved to comments, so it reads the same comments on either side of
 * the release. `moved` and `withdrawn_at` are read through `to_jsonb`, since a database before the
 * release has neither. The one transaction is read only.
 */
export async function readComments(
  sql: SQL,
  window: TimeWindow,
  after: boolean
): Promise<CommentRecord[]> {
  const query = after
    ? recordsOf(`${WRITTEN} union ${OLDER_AND_GIVEN_A_MENTION}`, "true")
    : recordsOf(WRITTEN, `not ${MOVED}`);
  return sql.begin("isolation level repeatable read read only", async (transaction) => {
    await transaction.unsafe("set local statement_timeout = 0");
    const rows: { records: string }[] = await transaction.unsafe(query, [window.from, window.to]);
    return z.array(CommentRow).parse(JSON.parse(rows[0]?.records ?? "[]"));
  });
}
