import { readFile } from "node:fs/promises";
import { join } from "node:path";
import type { SQL } from "bun";

const MIGRATIONS = join(
  import.meta.dir,
  "../../../../packages/envoy/internal/dispatch/store/migrations"
);
const READ_TABLES = [
  "comments",
  "comment_mentions",
  "comment_deliveries",
  "messages",
  "message_deliveries",
  "delivery_intents",
  "events",
];
const BEFORE_THE_RELEASE = [
  "20261222175100_baseline.up.sql",
  "20261203072649_message_delivery_withdrawal.up.sql",
  "20261222210717_delivery_intents.up.sql",
];
const OF_THE_RELEASE = [
  "20261230165959_delivery_intents_comment_relay_first_tried_at.up.sql",
  "20261230170000_comments_direct_posts.up.sql",
  "20261230170003_comment_deliveries_acts.up.sql",
  "20261230170016_comments_moved.up.sql",
];

export const RELEASE_AT = "2026-12-28T10:00:00.000Z";
export const DAY_AFTER = "2026-12-28";
export const DAY_BEFORE = "2026-12-25";

const SENT = `${DAY_AFTER}T11:00:00.000Z`;
const LATER = `${DAY_AFTER}T14:00:00.000Z`;
const SENT_BEFORE = `${DAY_BEFORE}T11:00:00.000Z`;
const LATER_BEFORE = `${DAY_BEFORE}T14:00:00.000Z`;
const LONG_BEFORE = "2026-12-20T11:00:00.000Z";

const PERSON = { kind: "user", id: "alice@example.com" };
const ASK = "20000000-0000-4000-8000-000000000001";
const DOCUMENT = "30000000-0000-4000-8000-000000000001";

type Row = Readonly<Record<string, unknown>>;

interface PlantedAttempt {
  readonly at?: string;
  readonly settledAt?: string;
  readonly withdrawnAt?: string;
  readonly requested?: true;
}
interface PlantedPost {
  readonly name: string;
  readonly day: "after" | "before" | "never";
  readonly reads?: Row;
  readonly at?: string;
  readonly author?: { readonly kind: string; readonly id: string };
  readonly table?: "comments" | "messages";
  readonly row?: Row;
  readonly created?: "comment.created" | "message.created" | "message.answered";
  readonly copies?: readonly string[];
  readonly refused?: readonly string[];
  readonly edit?: { readonly at: string; readonly copies: readonly string[] };
  readonly target?: string;
  readonly mention?: Row;
  readonly attempts?: readonly PlantedAttempt[];
  readonly writtenAsAMessage?: true;
}

const subject = (session: string): string => `notifications.agent.${session}`;

export const PLANTED: readonly PlantedPost[] = [
  {
    name: "a comment with a copy, a refused copy and an edit",
    day: "after",
    copies: ["s-copy"],
    refused: ["s-refused"],
    edit: { at: LATER, copies: ["s-edit"] },
    reads: {
      authorKind: "user",
      authorId: PERSON.id,
      createdAt: SENT,
      events: [
        {
          type: "comment.created",
          publishedAt: SENT,
          publishedDestinations: [subject("s-copy")],
          refusedDestinations: { [subject("s-refused")]: "another project" },
        },
        {
          type: "comment.edited",
          publishedAt: LATER,
          publishedDestinations: [subject("s-edit")],
          refusedDestinations: {},
        },
      ],
      attempts: [],
    },
  },
  {
    name: "a role's mention that waited, was withdrawn, and got a Retry with no intent",
    day: "after",
    target: "role:worker",
    mention: { resolved_session_id: "s-worker" },
    attempts: [
      { settledAt: LATER, withdrawnAt: LATER },
      { at: LATER, requested: true },
    ],
    reads: {
      attempts: [
        {
          attempt: 1,
          sessionId: null,
          resolvedSessionId: "s-worker",
          settledAt: LATER,
          withdrawnAt: LATER,
          requestedByKind: null,
        },
        { attempt: 2, settledAt: null, withdrawnAt: null, requestedByKind: "user" },
      ],
    },
  },
  {
    name: "a post written as a message, whose author is no Retry's",
    day: "after",
    target: "session:s-post",
    attempts: [{ requested: true }, { at: LATER, requested: true }],
    writtenAsAMessage: true,
    reads: {
      attempts: [
        { attempt: 1, sessionId: "s-post", requestedByKind: null },
        { attempt: 2, sessionId: "s-post", requestedByKind: "user" },
      ],
    },
  },
  {
    name: "a mention whose first attempt a person's Retry took over",
    day: "after",
    target: "session:s-retried",
    attempts: [{ requested: true }],
    reads: { attempts: [{ attempt: 1, requestedByKind: "user" }] },
  },
  {
    name: "an older message to which an edit added a mention",
    day: "after",
    at: LONG_BEFORE,
    row: { issue_key: "ACME-1", moved: true },
    created: "message.created",
    copies: ["s-older"],
    edit: { at: LATER, copies: [] },
    target: "session:s-added",
    mention: { added_at: LATER },
    attempts: [{ at: LATER }],
    reads: {
      events: [{ type: "comment.edited" }],
      attempts: [{ sessionId: "s-added", mentionAddedAt: LATER }],
    },
  },
  {
    name: "an older comment to which an edit added a mention",
    day: "never",
    at: LONG_BEFORE,
    target: "session:s-added",
    mention: { added_at: LATER },
    attempts: [{ at: LATER }],
  },
  {
    name: "a reply to a question on a document, sent to nobody",
    day: "after",
    row: { artifact_id: DOCUMENT, ask_id: ASK },
    reads: { askId: ASK, attempts: [] },
  },
  {
    name: "a post in a session's own conversation",
    day: "never",
    row: { direct_session_id: "s-direct" },
    copies: ["s-direct"],
  },
  {
    name: "a note that Dispatch wrote",
    day: "never",
    author: { kind: "system", id: "dispatch" },
    copies: ["s-noted"],
  },
  {
    name: "a comment of the day before",
    day: "before",
    at: SENT_BEFORE,
    copies: ["s-comment"],
    reads: { events: [{ publishedDestinations: [subject("s-comment")] }], attempts: [] },
  },
  {
    name: "a message of the day before, with a Retry",
    day: "before",
    at: SENT_BEFORE,
    table: "messages",
    row: { issue_key: "ACME-1", target: "session:s-message" },
    created: "message.created",
    target: "session:s-message",
    attempts: [
      { requested: true, settledAt: SENT_BEFORE, withdrawnAt: LATER_BEFORE },
      { at: LATER_BEFORE, requested: true, settledAt: LATER_BEFORE },
    ],
    reads: {
      askId: null,
      attempts: [
        {
          target: "session:s-message",
          sessionId: "s-message",
          settledAt: SENT_BEFORE,
          withdrawnAt: LATER_BEFORE,
          requestedByKind: null,
        },
        { attempt: 2, settledAt: LATER_BEFORE, withdrawnAt: null, requestedByKind: "user" },
      ],
    },
  },
  {
    name: "an answer of the day before by message, and its edit",
    day: "before",
    at: SENT_BEFORE,
    table: "messages",
    row: { issue_key: "ACME-1", target: null },
    created: "message.answered",
    copies: ["s-answered"],
    edit: { at: LATER_BEFORE, copies: ["s-answer-edit"] },
    reads: {
      events: [
        { type: "comment.created", publishedDestinations: [subject("s-answered")] },
        { type: "comment.edited", publishedDestinations: [subject("s-answer-edit")] },
      ],
      attempts: [],
    },
  },
  {
    name: "a message of the day before on no issue",
    day: "never",
    at: SENT_BEFORE,
    table: "messages",
    row: { issue_key: null, target: "session:s-direct" },
    created: "message.created",
    target: "session:s-direct",
    attempts: [{ requested: true, settledAt: SENT_BEFORE }],
  },
];

export function commentId(name: string): string {
  const index = PLANTED.findIndex((planted) => planted.name === name);
  if (index === -1) throw new Error(`no planted post is named ${name}`);
  return `10000000-0000-4000-8000-${String(index + 1).padStart(12, "0")}`;
}

function statementAt(text: string, start: number): string {
  const end = text.indexOf(";\n", start);
  if (end === -1) throw new Error("a statement of a migration has no end");
  return text.slice(start, end + 1);
}

async function migrate(sql: SQL, files: readonly string[]): Promise<void> {
  const statements: string[] = [];
  for (const file of files) {
    const text = await readFile(join(MIGRATIONS, file), "utf8");
    for (const match of text.matchAll(/^(?:create|alter) table (?:only )?(?:public\.)?(\w+)/gim)) {
      const statement = statementAt(text, match.index);
      const ofAnotherTable = /\breferences\b|\bnextval\b/i.test(statement);
      if (READ_TABLES.some((table) => table === match[1]) && !ofAnotherTable) {
        statements.push(statement);
      }
    }
  }
  await sql.unsafe(statements.join("\n"));
}

async function insert(sql: SQL, table: string, row: Row): Promise<void> {
  const columns = Object.keys(row).join(", ");
  await sql.unsafe(
    `insert into ${table} (${columns})
     select ${columns} from jsonb_populate_record(null::${table}, $1::text::jsonb)`,
    [JSON.stringify(row)]
  );
}

async function plantEvents(sql: SQL, post: PlantedPost): Promise<void> {
  const { at = SENT, created = "comment.created", copies = [], refused = [], edit } = post;
  const postId = commentId(post.name);
  const createdId = 1000 + Number(postId.slice(-12));
  const event = (id: number, type: string, time: string, to: readonly string[], row: Row) =>
    insert(sql, "events", {
      id,
      issue_key: "ACME-1",
      seq: id,
      type,
      actor: PERSON,
      payload: { id: postId },
      notify: true,
      created_at: time,
      published_at: time,
      published_destinations: to.map(subject),
      ...row,
    });
  await event(createdId, created, at, copies, {
    refused_destinations: Object.fromEntries(
      refused.map((session) => [subject(session), "another project"])
    ),
  });
  if (edit !== undefined) {
    const type = created === "comment.created" ? "comment.edited" : "message.edited";
    await event(createdId + 1000, type, edit.at, edit.copies, {});
  }
}

function sessionOf(target: string): string | null {
  return target.startsWith("session:") ? target.slice("session:".length) : null;
}

function attemptRows(post: PlantedPost): Row[] {
  const { name, at = SENT, target = "", attempts = [] } = post;
  return attempts.map((attempt, index) => ({
    attempt: index + 1,
    delivery: "steer",
    session_id: sessionOf(target),
    envelope_id: `env-${commentId(name).slice(-12)}-${index + 1}`,
    state: "sent",
    requested_by: attempt.requested === true ? PERSON : null,
    created_at: attempt.at ?? at,
    withdrawn_at: attempt.withdrawnAt ?? null,
  }));
}

async function plantIntents(
  sql: SQL,
  kind: "comment" | "message",
  { name, target = "", attempts = [] }: PlantedPost
): Promise<void> {
  for (const [index, { settledAt }] of attempts.entries()) {
    if (settledAt === undefined) continue;
    await insert(sql, "delivery_intents", {
      post_kind: kind,
      post_id: commentId(name),
      target,
      attempt: index + 1,
      addressee: sessionOf(target) ?? target,
      reason: kind === "comment" ? "mention" : "direct",
      delivery: "steer",
      dedupe_id: `${kind}-${commentId(name)}-${index + 1}`,
      state: "sent",
      settled_at: settledAt,
    });
  }
}

async function plantComment(sql: SQL, post: PlantedPost): Promise<void> {
  const { name, at = SENT, author = PERSON, row = { issue_key: "ACME-1" }, target } = post;
  const id = commentId(name);
  await insert(sql, "comments", { id, author, body: "Words.", created_at: at, ...row });
  if (target === undefined) return;
  await insert(sql, "comment_mentions", {
    comment_id: id,
    target,
    delivery: "steer",
    ...post.mention,
  });
  for (const attempt of attemptRows(post)) {
    await insert(sql, "comment_deliveries", {
      comment_id: id,
      target,
      ...attempt,
      queues_unknown_session: post.writtenAsAMessage === true,
    });
  }
}

async function plantMessage(sql: SQL, post: PlantedPost): Promise<void> {
  const { name, at = SENT, row = {} } = post;
  const id = commentId(name);
  await insert(sql, "messages", { id, author: PERSON, body: "Words.", created_at: at, ...row });
  for (const attempt of attemptRows(post)) {
    await insert(sql, "message_deliveries", { message_id: id, ...attempt });
  }
  await plantIntents(sql, "message", post);
}

function movedComment(post: PlantedPost): PlantedPost {
  const issueKey = post.row?.issue_key ?? null;
  const owner = issueKey === null ? { direct_session_id: "s-direct" } : { issue_key: issueKey };
  return { ...post, row: { ...owner, moved: true }, writtenAsAMessage: true };
}

async function plantPost(sql: SQL, post: PlantedPost): Promise<void> {
  await plantEvents(sql, post);
  if (post.table === "messages") return plantMessage(sql, post);
  await plantComment(sql, post);
  await plantIntents(sql, "comment", post);
}

export async function plantBeforeTheRelease(sql: SQL): Promise<void> {
  await migrate(sql, BEFORE_THE_RELEASE);
  for (const post of PLANTED) if (post.at === SENT_BEFORE) await plantPost(sql, post);
}

export async function release(sql: SQL): Promise<void> {
  await migrate(sql, OF_THE_RELEASE);
  for (const post of PLANTED) {
    if (post.table === "messages") await plantComment(sql, movedComment(post));
    else if (post.at !== SENT_BEFORE) await plantPost(sql, post);
  }
}
