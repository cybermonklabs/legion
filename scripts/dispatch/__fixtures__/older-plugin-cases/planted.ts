import { readFile } from "node:fs/promises";
import { join } from "node:path";
import type { SQL } from "bun";
import { RECEIPT_TIMEOUT_CAUSE } from "../../../../packages/contracts/src/dispatch-api.ts";
import { READ_TABLES } from "../../older-plugin-cases/dispatch-records.ts";
import type { Outcome } from "../../older-plugin-cases/rule.ts";
import type { List, ListedSession } from "../../older-plugin-cases/session-lists.ts";
import type { PlantedSession } from "../../older-plugin-cases/transcripts.ts";

const MIGRATIONS = join(
  import.meta.dir,
  "../../../../packages/envoy/internal/dispatch/store/migrations"
);
const BASELINE = "20261222175100_baseline.up.sql";
const BEFORE_THE_RELEASE = ["20261222210717_delivery_intents.up.sql"];
const OF_THE_RELEASE = [
  "20261227165958_comments_send_key_form.up.sql",
  "20261227170000_comments_direct_posts.up.sql",
  "20261227170003_comment_deliveries_acts.up.sql",
  "20261227170016_comments_moved.up.sql",
];

/** The release of the planted rows, a Monday. */
export const RELEASE_AT = "2026-12-28T10:00:00.000Z";
/** The window of the planted count after seven days. */
export const SEVEN_DAYS = { from: RELEASE_AT, to: "2027-01-04T10:00:00.000Z" };
/** When the planted count after seven days is made. */
export const COUNTED_AT = "2027-01-04T10:30:00.000Z";
/** The last full working day before the planted release. */
export const DAY_BEFORE = "2026-12-25";

const WORDS = "Please look at this before you go on.";
const SENT = "2026-12-28T11:00:00.000Z";
const minutes = (count: number, from = SENT): string =>
  new Date(Date.parse(from) + count * 60_000).toISOString();

/** The text of a card, as a plugin renders a frame of a comment. */
export function card(fields: {
  readonly comment: string;
  readonly id: string;
  readonly type?: string;
  readonly body?: string;
  readonly re?: string;
  readonly ask?: string;
}): string {
  const body = JSON.stringify(fields.body ?? WORDS);
  const re = fields.ask === undefined ? fields.re : `dispatch://ACME-1/ask/${fields.ask}`;
  return [
    "envoy:",
    "  from: dispatch",
    `  at: "${SENT}"`,
    `  id: ${fields.id}`,
    ...(re === undefined ? [] : [`  re: ${re}`]),
    "  dispatch:",
    "    owner: ACME-1",
    `    type: ${fields.type ?? "comment.created"}`,
    "    actor:",
    "      kind: user",
    "      id: alice@example.com",
    ...(fields.ask === undefined
      ? ["    payload:", `      id: ${fields.comment}`, `      body: ${body}`]
      : [`    reply: ${body}`]),
  ].join("\n");
}

type Row = PlantedSession["rows"][number];
interface PlantedAttempt {
  readonly target: string;
  readonly session: string;
  readonly mode?: "btw" | "aside" | "steer";
  readonly state?: "sent" | "queued" | "failed";
  readonly error?: string;
  readonly retry?: true;
  readonly at?: string;
}
interface PlantedComment {
  readonly name: string;
  readonly session: string;
  readonly outcome: Outcome;
  readonly list: List;
  readonly before?: true;
  readonly at?: string;
  readonly copies?: readonly string[];
  readonly attempts?: readonly PlantedAttempt[];
  readonly editedAt?: string;
  readonly mentionAddedAt?: string;
}

/** What the count has to find for each planted row. */
export const PLANTED: readonly PlantedComment[] = [
  {
    name: "case 1",
    session: "s-lost-list",
    outcome: "case_1",
    list: "attached",
    copies: ["s-lost-list"],
    attempts: [{ target: "session:s-lost-list", session: "s-lost-list" }],
  },
  {
    name: "case 2",
    session: "s-after-72-hours",
    outcome: "case_2",
    list: "attached",
    copies: ["s-after-72-hours"],
  },
  {
    name: "case 3",
    session: "s-fork",
    outcome: "case_3",
    list: "none",
    copies: ["s-parent"],
    attempts: [{ target: "role:reviewer", session: "s-fork", at: minutes(60) }],
  },
  {
    name: "case 4",
    session: "s-copy-after-retry",
    outcome: "case_4",
    list: "attached",
    copies: ["s-copy-after-retry"],
    attempts: [
      {
        target: "session:s-copy-after-retry",
        session: "s-copy-after-retry",
        state: "failed",
        error: RECEIPT_TIMEOUT_CAUSE,
      },
      {
        target: "session:s-copy-after-retry",
        session: "s-copy-after-retry",
        retry: true,
        at: minutes(5),
      },
    ],
  },
  {
    name: "case 5",
    session: "s-role-lane",
    outcome: "case_5",
    list: "attached",
    attempts: [
      { target: "session:s-role-lane", session: "s-role-lane", state: "queued" },
      { target: "session:s-role-lane", session: "s-role-lane", retry: true, at: minutes(5) },
    ],
  },
  {
    name: "case 6",
    session: "s-resumed",
    outcome: "case_6",
    list: "attached",
    copies: ["s-shown-first", "s-resumed"],
  },
  {
    name: "case 7",
    session: "s-role-before",
    outcome: "case_7",
    list: "attached",
    copies: ["s-role-before"],
    attempts: [{ target: "role:implementer", session: "s-role-after" }],
  },
  {
    name: "an edit",
    session: "s-edit",
    outcome: "edit",
    list: "attached",
    copies: ["s-edit"],
    editedAt: minutes(10),
  },
  {
    name: "a person's Retry in another mode",
    session: "s-other-mode",
    outcome: "retry",
    list: "attached",
    attempts: [
      { target: "session:s-other-mode", session: "s-other-mode", mode: "aside" },
      { target: "session:s-other-mode", session: "s-other-mode", retry: true, at: minutes(5) },
    ],
  },
  {
    name: "a lost comment that the session read with dispatch read",
    session: "s-dispatch-read",
    outcome: "loss",
    list: "attached",
    attempts: [{ target: "session:s-dispatch-read", session: "s-dispatch-read" }],
  },
  {
    name: "a lost own copy with no row in comment_deliveries",
    session: "s-lost-copy",
    outcome: "loss",
    list: "attached",
    copies: ["s-lost-copy"],
  },
  {
    name: "a lost first btw",
    session: "s-lost-btw",
    outcome: "loss",
    list: "attached",
    attempts: [{ target: "session:s-lost-btw", session: "s-lost-btw", mode: "btw" }],
  },
  {
    name: "a live session that waits, whose transcript ends before the frame",
    session: "s-waiting",
    outcome: "loss",
    list: "attached",
    attempts: [{ target: "session:s-waiting", session: "s-waiting" }],
  },
  {
    name: "a session with no stored transcript",
    session: "s-not-stored",
    outcome: "no_transcript",
    list: "attached",
    copies: ["s-not-stored"],
  },
  {
    name: "a stopped session on no list",
    session: "s-stopped",
    outcome: "loss",
    list: "none",
    attempts: [{ target: "session:s-stopped", session: "s-stopped" }],
  },
  {
    name: "a comment shown twice before the release",
    session: "s-twice-before",
    outcome: "other_repeat",
    list: "attached",
    before: true,
    at: "2026-12-25T11:00:00.000Z",
    copies: ["s-twice-before"],
    attempts: [
      {
        target: "session:s-twice-before",
        session: "s-twice-before",
        at: "2026-12-25T11:00:00.000Z",
      },
    ],
  },
  {
    name: "an older message to which an edit added a mention",
    session: "s-older-message",
    outcome: "loss",
    list: "attached",
    at: "2026-12-20T11:00:00.000Z",
    editedAt: minutes(10),
    mentionAddedAt: minutes(10),
    attempts: [{ target: "session:s-older-message", session: "s-older-message", at: minutes(10) }],
  },
];

/** The id of the planted comment with this name. */
export function commentId(name: string): string {
  const index = PLANTED.findIndex((planted) => planted.name === name);
  if (index === -1) throw new Error(`no planted comment is named ${name}`);
  return `10000000-0000-4000-8000-${String(index + 1).padStart(12, "0")}`;
}

const eventId = (name: string): number => 1000 + Number(commentId(name).slice(-12));
const envelopeId = (name: string, attempt: number): string => `env-${eventId(name)}-${attempt}`;

const copyCard = (name: string): string =>
  card({ comment: commentId(name), id: `dispatch-${eventId(name)}` });
const mentionCard = (name: string, attempt = 1): string =>
  card({ comment: commentId(name), id: envelopeId(name, attempt) });

const omp = (at: string, text: string): Row => ({
  at,
  kind: "system",
  role: "custom:envoy-message",
  text,
});
const claude = (at: string, text: string): Row => ({
  at,
  kind: "system",
  role: "user:meta",
  text: `<channel source="plugin:claude-envoy:envoy">\n${text}\n</channel>`,
});
const codex = (at: string, text: string): Row => ({ at, kind: "user", role: "user", text });
const says = (at: string, text = "Done."): Row => ({
  at,
  kind: "assistant",
  role: "assistant",
  text,
});
const turn = (at: number): Row[] => [
  { at: minutes(at), kind: "user", role: "user", text: "Go on." },
  says(minutes(at + 1)),
];

const session = (
  id: string,
  rows: readonly Row[],
  fields: Partial<PlantedSession> = {}
): PlantedSession => ({
  id,
  host: "host-a",
  cwd: `/work/${id}`,
  format: "omp",
  parent: null,
  startedAt: minutes(-600),
  endedAt: rows.at(-1)?.at ?? null,
  loadedAt: COUNTED_AT,
  openCallAt: null,
  rows: [...rows],
  ...fields,
});

/** The planted transcripts. The session `s-not-stored` has none. */
export const TRANSCRIPTS: readonly PlantedSession[] = [
  session(
    "s-lost-list",
    [claude(minutes(1), mentionCard("case 1")), claude(minutes(9), copyCard("case 1"))],
    {
      format: "claude",
    }
  ),
  session("s-after-72-hours", [
    omp(minutes(1), copyCard("case 2")),
    omp(minutes(73 * 60), copyCard("case 2")),
  ]),
  session("s-parent", [codex(minutes(1), copyCard("case 3"))], { format: "codex" }),
  session("s-fork", [codex(minutes(61), mentionCard("case 3"))], {
    format: "codex",
    parent: "s-parent",
    startedAt: minutes(30),
  }),
  session("s-copy-after-retry", [
    omp(minutes(6), mentionCard("case 4", 2)),
    says(minutes(7)),
    omp(minutes(9), copyCard("case 4")),
  ]),
  session("s-role-lane", [
    omp(minutes(1), mentionCard("case 5")),
    omp(minutes(6), mentionCard("case 5", 2)),
  ]),
  session("s-shown-first", [omp(minutes(1), copyCard("case 6")), says(minutes(2))], {
    cwd: "/work/one-program",
  }),
  session("s-resumed", [says(minutes(-300)), ...turn(20)], { cwd: "/work/one-program" }),
  session("s-role-before", [says(minutes(-1)), ...turn(20)]),
  session("s-role-after", [omp(minutes(3), mentionCard("case 7"))]),
  session("s-edit", [
    omp(minutes(1), copyCard("an edit")),
    omp(
      minutes(11),
      card({
        comment: commentId("an edit"),
        id: `dispatch-${eventId("an edit") + 1000}`,
        type: "comment.edited",
      })
    ),
  ]),
  session("s-other-mode", [
    omp(minutes(1), mentionCard("a person's Retry in another mode")),
    omp(minutes(6), mentionCard("a person's Retry in another mode", 2)),
  ]),
  session("s-dispatch-read", [
    says(minutes(-1)),
    { at: minutes(20), kind: "user", role: "user", text: "Read the issue." },
    {
      at: minutes(21),
      kind: "tool_result",
      role: "toolResult",
      text: `${commentId("a lost comment that the session read with dispatch read")}: ${WORDS}`,
    },
    says(minutes(22)),
  ]),
  session("s-lost-copy", [says(minutes(-1)), ...turn(20)]),
  session("s-lost-btw", [says(minutes(-1)), ...turn(20)]),
  session("s-waiting", [says(minutes(-30))]),
  session("s-stopped", [says(minutes(-1)), ...turn(20)]),
  session("s-twice-before", [
    omp("2026-12-25T11:01:00.000Z", mentionCard("a comment shown twice before the release")),
    omp("2026-12-25T11:02:00.000Z", copyCard("a comment shown twice before the release")),
  ]),
  session("s-older-message", [says(minutes(-1)), ...turn(20)]),
];

/** The planted hub's sessions without the rules, the same before the release and at the count. */
export const SESSION_LIST: readonly ListedSession[] = PLANTED.filter(
  ({ list }) => list === "attached"
).map(({ session: id }) => ({
  session_id: id,
  plugin: ["s-lost-list", "s-not-stored"].includes(id)
    ? "@sjawhar/claude-envoy"
    : "@sjawhar/pi-envoy",
  state: "live",
  host_rules: [],
}));

function statementAt(text: string, start: number): string {
  const end = text.indexOf(";\n", start);
  if (start === -1 || end === -1) throw new Error("a migration does not define a table it did");
  return text.slice(start, end + 1);
}

/**
 * Makes the tables that the count reads, and no other, each as the store's own migrations define
 * it. A foreign key names a table outside that list, so it is left out.
 */
export async function makeTables(sql: SQL, release: "before" | "after"): Promise<void> {
  const baseline = await readFile(join(MIGRATIONS, BASELINE), "utf8");
  for (const table of READ_TABLES) {
    await sql.unsafe(statementAt(baseline, baseline.indexOf(`CREATE TABLE public.${table} (`)));
  }
  const later = release === "before" ? [] : OF_THE_RELEASE;
  for (const file of [...BEFORE_THE_RELEASE, ...later]) {
    const text = await readFile(join(MIGRATIONS, file), "utf8");
    for (const match of text.matchAll(/^alter table (?:public\.)?(\w+)/gm)) {
      const statement = statementAt(text, match.index);
      if (READ_TABLES.some((table) => table === match[1]) && !/\breferences\b/.test(statement)) {
        await sql.unsafe(statement);
      }
    }
  }
}

/** Plants the rows of Dispatch's records. */
export async function plant(
  sql: SQL,
  rows: readonly PlantedComment[] = PLANTED,
  release: "before" | "after" = "after"
): Promise<void> {
  const insert = (table: string, record: Readonly<Record<string, unknown>>) =>
    sql.unsafe(
      `insert into ${table} (${Object.keys(record).join(", ")})
       select ${Object.keys(record).join(", ")}
       from jsonb_populate_record(null::${table}, $1::text::jsonb)`,
      [JSON.stringify(record)]
    );
  for (const row of rows) {
    const { name, at = SENT, copies = [], attempts = [], editedAt, mentionAddedAt } = row;
    const id = commentId(name);
    const author = { kind: "user", id: "alice@example.com" };
    await insert("comments", {
      id,
      issue_key: "ACME-1",
      author,
      body: WORDS,
      resolved: false,
      created_at: at,
      edited_at: editedAt ?? null,
      ...(mentionAddedAt === undefined || release === "before" ? {} : { moved: true }),
    });
    const event = (type: string, number: number, time: string, to: readonly string[]) =>
      insert("events", {
        id: number,
        issue_key: "ACME-1",
        seq: number,
        type,
        actor: author,
        payload: { id },
        notify: true,
        created_at: time,
        published_at: time,
        attempt_count: 0,
        published_destinations: to.map((session) => `notifications.agent.${session}`),
      });
    await event("comment.created", eventId(name), at, copies);
    if (editedAt !== undefined) {
      await event("comment.edited", eventId(name) + 1000, editedAt, copies);
    }
    for (const target of new Set(attempts.map((attempt) => attempt.target))) {
      const sends = attempts.filter((attempt) => attempt.target === target);
      await insert("comment_mentions", {
        comment_id: id,
        target,
        delivery: sends[0]?.mode ?? "steer",
        added_at: mentionAddedAt ?? null,
      });
      for (const [index, send] of sends.entries()) {
        await insert("comment_deliveries", {
          comment_id: id,
          target,
          attempt: index + 1,
          delivery: send.mode ?? "steer",
          session_id: send.session,
          envelope_id: envelopeId(name, index + 1),
          state: send.state ?? "sent",
          error: send.error ?? null,
          requested_by: send.retry === true ? author : null,
          created_at: send.at ?? at,
          duplicate: false,
          ...(release === "before" ? {} : { queues_unknown_session: false }),
        });
      }
    }
  }
}
