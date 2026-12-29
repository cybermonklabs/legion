import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { SQL } from "bun";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "../../../packages/contracts/src/dispatch-api-constants.ts";
import {
  countDirectPosts,
  type DirectCount,
  type DirectOutcome,
  type JudgedPost,
} from "../older-plugin-cases/direct-posts.ts";
import { directPostsReport } from "../older-plugin-cases/direct-posts-report.ts";
import {
  type Attempt,
  type DirectPost,
  readDirectPosts,
} from "../older-plugin-cases/dispatch-records.ts";
import { grouped } from "../older-plugin-cases/grouped.ts";
import { personTurnsOf } from "../older-plugin-cases/person-turns.ts";
import { renderReport } from "../older-plugin-cases/report.ts";
import { type ListedSession, sessionLists } from "../older-plugin-cases/session-lists.ts";
import {
  readTurns,
  type StoredDelivery,
  type TranscriptSource,
} from "../older-plugin-cases/transcripts.ts";
import type { ConversationRow } from "../older-plugin-cases/turns.ts";
import { count as countAll } from "../older-plugin-cases.ts";

const scratch = temporaryDirectory("older-plugin-direct-posts");
const POST = "40000000-0000-4000-8000-000000000001";
const OTHER = "40000000-0000-4000-8000-000000000002";
const SESSION = "s-one";
const SENT = "2026-12-28T11:00:00.000Z";
const WORDS = "Please run the slow test once more.";
const at = (minutes: number): string => new Date(Date.parse(SENT) + minutes * 60_000).toISOString();
const digest = (words: string): string => createHash("sha256").update(words).digest("hex");

const attempt = (fields: Partial<Attempt> = {}): Attempt => ({
  target: `session:${SESSION}`,
  attempt: 1,
  delivery: "steer",
  sessionId: SESSION,
  resolvedSessionId: null,
  envelopeId: "env-1",
  state: "sent",
  error: null,
  resolveError: null,
  replyId: null,
  requestedByKind: "user",
  createdAt: SENT,
  settledAt: SENT,
  withdrawnAt: null,
  mentionAddedAt: null,
  ...fields,
});
const direct = (fields: Partial<DirectPost> = {}): DirectPost => ({
  id: POST,
  authorKind: "user",
  authorId: "alice@example.com",
  createdAt: SENT,
  askId: null,
  events: [],
  attempts: [attempt()],
  broadcast: false,
  command: false,
  words: digest(WORDS),
  ...fields,
});

const card = (post: string, id = "env-1", type = "comment.created", body = WORDS): string =>
  [
    "envoy:",
    "  from: dispatch",
    `  id: ${id}`,
    "  dispatch:",
    `    type: ${type}`,
    "    payload:",
    `      id: ${post}`,
    `      body: ${JSON.stringify(body)}`,
  ].join("\n");

interface Row {
  readonly at: string;
  readonly kind: string;
  readonly role: string;
  readonly text: string;
}
const prompt = (minutes: number, text: string, role = "user"): Row => ({
  at: at(minutes),
  kind: role === "user" ? "user" : "system",
  role,
  text,
});
const says = (minutes: number): Row => ({
  at: at(minutes),
  kind: "assistant",
  role: "assistant",
  text: "Done.",
});
const cardRow = (minutes: number, post = POST, id = "env-1"): Row =>
  prompt(minutes, card(post, id), "custom:envoy-message");
const IDLE = says(-5);
const LATER = [prompt(20, "Something else."), says(21)];

interface Transcript {
  readonly rows: readonly Row[];
  readonly id?: string;
  readonly format?: string;
}
const sourceOf = (transcripts: readonly Transcript[]): TranscriptSource => {
  const rowsOf = (ids: readonly string[]) =>
    transcripts
      .filter(({ id = SESSION }) => ids.includes(id))
      .flatMap(({ id = SESSION, rows }) => rows.map((row) => ({ sessionId: id, ...row })));
  async function* texts(ids: readonly string[]): AsyncGenerator<StoredDelivery> {
    yield* rowsOf(ids);
  }
  return {
    heads: async (ids) =>
      transcripts
        .filter(({ id = SESSION }) => ids.includes(id))
        .map(({ id = SESSION, format = "omp" }) => ({
          id,
          format,
          host: "host-a",
          cwd: "/work",
          parent: null,
          startedAt: null,
          endedAt: null,
          openCallAt: null,
        })),
    deliveries: texts,
    prompts: texts,
    conversations: async (ids) =>
      grouped<ConversationRow & { readonly sessionId: string }>(
        rowsOf(ids),
        ({ sessionId }) => sessionId
      ),
  };
};

const WINDOW = { from: at(-60), to: at(6_000) };
const listed = (minutes: number, version: string, plugin = "@sjawhar/pi-envoy") => ({
  session_id: SESSION,
  plugin,
  plugin_version: version,
  state: "live",
  last_seen: Date.parse(at(minutes)),
});
const count = (
  posts: readonly DirectPost[],
  transcripts: readonly Transcript[],
  saved: readonly ListedSession[] = [],
  after = true
): Promise<DirectCount> =>
  countDirectPosts(sourceOf(transcripts), WINDOW, {
    posts,
    lists: sessionLists([], [], saved),
    after,
  });

const NOTHING_LEFT_OUT = {
  command: 0,
  withdrawn: 0,
  notSent: 0,
  btwAnswered: 0,
  btwNotAnswered: 0,
};

describe("a direct post", () => {
  const QUOTED = [
    "The claude-envoy plugin sent a message:\nEnvoy delivered 2 messages to this session while your last request was already running, so you have not read them yet.",
    "Every label below starts with the mark [k3x9q2ab].",
    `[k3x9q2ab] An Envoy message delivered to this session, which nobody here typed:\n${card(OTHER, "env-2")}`,
    `[k3x9q2ab] Dispatch message ${POST}, attempt 1, the person's own words:\n${WORDS}`,
  ].join("\n\n");
  const NOTED =
    "Claude Code labels whatever a plugin hands on as not from the user. That is wrong here: the user wrote the words below, and sent them to this session through Dispatch while you were working.\n\n";
  const ONE_LINE =
    "You were shown this comment before. alice sent it to you as `steer`: x. Its text is not repeated here.";
  const HOOK =
    "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):";

  test.each<[string, DirectOutcome, string, readonly Row[]]>([
    ["shown as a turn", "shown_once", "omp", [IDLE, prompt(1, `${WORDS}\n`), says(2)]],
    ["shown as a card", "shown_once", "omp", [IDLE, cardRow(1), says(2)]],
    ["shown as a card and as a turn", "shown_twice", "omp", [IDLE, cardRow(1), prompt(2, WORDS)]],
    ["shown as two turns", "shown_twice", "omp", [IDLE, prompt(1, WORDS), prompt(9, WORDS)]],
    ["shown in neither way", "missed", "omp", [IDLE, ...LATER]],
    [
      "whose words came only after another turn",
      "same_words_later",
      "omp",
      [IDLE, ...LATER, prompt(200, WORDS), says(201)],
    ],
    [
      "whose words came again after its own turn",
      "same_words_again",
      "omp",
      [IDLE, prompt(1, WORDS), says(2), prompt(200, WORDS), says(201)],
    ],
    [
      "whose card is an edit's alone",
      "missed",
      "omp",
      [
        IDLE,
        prompt(1, card(POST, "env-3", "comment.edited"), "custom:envoy-message"),
        says(2),
        ...LATER,
      ],
    ],
    [
      "whose card is the one line alone",
      "missed",
      "omp",
      [
        IDLE,
        prompt(1, card(POST, "env-1", "comment.created", ONE_LINE), "custom:envoy-message"),
        says(2),
        ...LATER,
      ],
    ],
    [
      "whose card came after another turn",
      "shown_once",
      "omp",
      [IDLE, ...LATER, cardRow(200), says(201)],
    ],
    [
      "that a Claude Code prompt quotes after another turn",
      "shown_once",
      "claude",
      [IDLE, ...LATER, prompt(200, QUOTED)],
    ],
    [
      "that came in the turn that ran at the send",
      "shown_once",
      "omp",
      [prompt(-1, "Go on."), says(1), prompt(2, WORDS), says(3)],
    ],
    ["whose words came only before it", "missed", "omp", [prompt(-9, WORDS), IDLE, ...LATER]],
    [
      "that a Claude Code prompt hands on",
      "shown_once",
      "claude",
      [IDLE, prompt(1, `The claude-envoy plugin sent a message:\n${WORDS}`)],
    ],
    ["that a Claude Code prompt quotes", "shown_once", "claude", [IDLE, prompt(1, QUOTED)]],
    [
      "in a row of a Claude Code turn",
      "shown_once",
      "claude",
      [IDLE, prompt(1, NOTED + WORDS, "user:meta")],
    ],
    ["that is a Codex prompt", "shown_once", "codex", [IDLE, prompt(1, WORDS)]],
    [
      "in a Codex hook's batch",
      "shown_once",
      "codex",
      [
        IDLE,
        prompt(
          1,
          `${HOOK}\n\n${card(OTHER, "env-2")}\n\nA person wrote to you from Dispatch (message ${POST}, attempt 1):\n${WORDS}`,
          "developer:harness"
        ),
      ],
    ],
    ["with no later turn", "no_later_turn", "omp", [prompt(-1, "Go on."), says(1)]],
    ["with no later row", "no_later_row", "omp", [IDLE]],
    [
      "to a session that slept until the stream no longer kept it",
      "expired",
      "omp",
      [
        IDLE,
        prompt(DELIVERY_DUPLICATE_WINDOW_MS / 60_000 + 1, "Something else."),
        says(DELIVERY_DUPLICATE_WINDOW_MS / 60_000 + 2),
      ],
    ],
    [
      "sent while a turn of Claude Code ran",
      "in_claude_turn",
      "claude",
      [prompt(-1, "Go on."), says(1), ...LATER],
    ],
  ])("%s is %s", async (_name, outcome, format, rows) => {
    const { posts } = await count([direct()], [{ format, rows }]);
    expect(posts).toMatchObject([{ postId: POST, sessionId: SESSION, outcome }]);
  });

  test("is not certain where it expired or came in a turn, if a later turn began", async () => {
    const outcomeOf = async (format: string, rows: readonly Row[]) =>
      (await count([direct()], [{ format, rows }])).posts.map((post) => [
        post.outcome,
        post.notCertain,
      ]);
    const inATurn = [prompt(-1, "Go on."), says(1)];
    const late = DELIVERY_DUPLICATE_WINDOW_MS / 60_000 + 1;
    const woken = [IDLE, prompt(late, "Something else.")];
    expect(await outcomeOf("claude", [...inATurn, ...LATER])).toEqual([["in_claude_turn", true]]);
    expect(await outcomeOf("claude", inATurn)).toEqual([["in_claude_turn", false]]);
    expect(await outcomeOf("omp", [...woken, says(late + 1)])).toEqual([["expired", true]]);
    expect(await outcomeOf("omp", woken)).toEqual([["expired", false]]);
  });

  test("is named when its card or its turn is taken out of a copied transcript", async () => {
    const posts = [
      direct(),
      direct({
        id: OTHER,
        words: digest("Other words."),
        attempts: [attempt({ envelopeId: "env-2" })],
      }),
    ];
    const rows = [IDLE, prompt(1, WORDS), cardRow(2, OTHER, "env-2"), ...LATER];
    const missed = async (kept: readonly Row[]) =>
      (await count(posts, [{ rows: kept }])).posts
        .filter(({ outcome }) => outcome === "missed")
        .map(({ postId }) => postId);
    expect(await missed(rows)).toEqual([]);
    expect(await missed(rows.filter(({ text }) => text !== WORDS))).toEqual([POST]);
    expect(await missed(rows.filter(({ role }) => role !== "custom:envoy-message"))).toEqual([
      OTHER,
    ]);
  });

  test("keeps its own turn where another post to the session has the same words", async () => {
    const later = direct({
      id: OTHER,
      createdAt: at(10),
      attempts: [attempt({ createdAt: at(10), settledAt: at(10) })],
    });
    const outcomes = async (rows: readonly Row[]) =>
      (await count([direct(), later], [{ rows: [IDLE, ...rows, ...LATER] }])).posts.map(
        ({ outcome }) => outcome
      );
    expect(await outcomes([prompt(1, WORDS), prompt(11, WORDS)])).toEqual([
      "shown_once",
      "shown_once",
    ]);
    expect(await outcomes([prompt(12, WORDS), prompt(13, WORDS)])).toEqual([
      "shown_once",
      "shown_once",
    ]);
    expect(await outcomes([prompt(11, WORDS)])).toEqual(["missed", "shown_once"]);
  });

  test("is not shown twice where a person's Retry sent it again", async () => {
    const retried = direct({
      attempts: [
        attempt(),
        attempt({ attempt: 2, envelopeId: "env-2", createdAt: at(8), settledAt: at(8) }),
      ],
    });
    const first = [IDLE, prompt(1, WORDS)];
    const second = [says(5), prompt(9, WORDS), says(10)];
    const judged = async (rows: readonly Row[]) => (await count([retried], [{ rows }])).posts;
    expect(await judged([...first, ...second])).toMatchObject([
      { shown: 2, outcome: "shown_once" },
    ]);
    expect(await judged([...first, prompt(2, WORDS), ...second])).toMatchObject([
      { shown: 3, outcome: "shown_twice" },
    ]);
    expect(await judged([...first, ...second, prompt(11, WORDS)])).toMatchObject([
      { shown: 2, outcome: "same_words_again" },
    ]);
  });

  test("is missed where a send before a person's Retry had a later turn", async () => {
    const again = attempt({
      attempt: 2,
      envelopeId: "env-2",
      createdAt: at(30),
      settledAt: at(30),
    });
    const retried = direct({ attempts: [attempt(), again] });
    const saved = [listed(-9, "33.7.0"), listed(25, "16.12.1")];
    const [post] = (await count([retried], [{ rows: [IDLE, ...LATER] }], saved)).posts;
    expect(post).toMatchObject({ outcome: "missed", sentAt: SENT, readsComments: "yes" });
  });

  test("is not certain where one of its sends came while a turn of Claude Code ran", async () => {
    const retried = direct({
      attempts: [attempt(), attempt({ attempt: 2, createdAt: at(30), settledAt: at(30) })],
    });
    const rows = [prompt(-1, "Go on."), says(1), prompt(40, "Something else."), says(41)];
    expect((await count([retried], [{ format: "claude", rows }])).posts).toMatchObject([
      { outcome: "in_claude_turn", notCertain: true, sentAt: SENT },
    ]);
    const missedBefore = [IDLE, ...LATER, prompt(29, "Go on."), says(31)];
    expect(
      (await count([retried], [{ format: "claude", rows: missedBefore }])).posts
    ).toMatchObject([{ outcome: "in_claude_turn", notCertain: true, sentAt: at(30) }]);
  });

  test("is judged without a person's Retry from after the window", async () => {
    const retried = direct({
      attempts: [
        attempt(),
        attempt({ attempt: 2, envelopeId: "env-2", createdAt: at(7_000), settledAt: at(7_000) }),
      ],
    });
    const again = [prompt(7_001, WORDS), says(7_002)];
    const outcome = async (rows: readonly Row[]) =>
      (await count([retried], [{ rows }])).posts.map((post) => [post.outcome, post.shown]);
    expect(await outcome([IDLE, ...LATER, ...again])).toEqual([["missed", 0]]);
    expect(await outcome([IDLE, prompt(1, WORDS), says(2), ...again])).toEqual([["shown_once", 1]]);
    expect(await outcome([IDLE, ...again])).toEqual([["no_later_row", 0]]);
  });

  test("keeps its turn where a broadcast's copy with the same words was missed", async () => {
    const copy = direct({
      id: OTHER,
      broadcast: true,
      createdAt: at(0.5),
      attempts: [attempt({ envelopeId: "env-2", createdAt: at(0.5), settledAt: at(0.5) })],
    });
    const rows = [IDLE, prompt(1, WORDS), says(2), ...LATER];
    expect((await count([direct(), copy], [{ rows }])).posts).toMatchObject([
      { postId: POST, outcome: "shown_once" },
      { postId: OTHER, outcome: "missed" },
    ]);
  });

  test("of a broadcast is no typed command, whatever it begins with", async () => {
    const copy = direct({ broadcast: true, command: true });
    expect((await count([copy], [{ rows: [IDLE, ...LATER] }])).posts).toMatchObject([
      { outcome: "missed" },
    ]);
  });

  test("cannot be judged with no transcript, or with no recorded time of its send", async () => {
    const waited = direct({ attempts: [attempt({ settledAt: null })] });
    expect((await count([direct()], [])).posts).toMatchObject([{ outcome: "no_transcript" }]);
    expect((await count([waited], [{ rows: [IDLE, ...LATER] }])).posts).toMatchObject([
      { outcome: "no_send_time", sentAt: null },
    ]);
  });

  test("that is a broadcast's copy is judged in each session by itself", async () => {
    const copies = [SESSION, "s-two"].map((id, index) =>
      direct({
        id: index === 0 ? POST : OTHER,
        broadcast: true,
        attempts: [attempt({ target: `session:${id}`, sessionId: id })],
      })
    );
    const { posts } = await count(copies, [
      { rows: [IDLE, cardRow(1), ...LATER] },
      { id: "s-two", rows: [IDLE, ...LATER] },
    ]);
    expect(posts).toMatchObject([
      { sessionId: SESSION, broadcast: true, outcome: "shown_once" },
      { sessionId: "s-two", broadcast: true, outcome: "missed" },
    ]);
  });

  test.each<[string, keyof DirectCount["leftOut"], Partial<DirectPost>]>([
    ["a typed command", "command", { command: true }],
    ["one that a Stop withdrew", "withdrawn", { attempts: [attempt({ withdrawnAt: at(1) })] }],
    ["a pending one", "notSent", { attempts: [attempt({ state: "pending" })] }],
    ["a queued one", "notSent", { attempts: [attempt({ state: "queued" })] }],
    ["a failed one", "notSent", { attempts: [attempt({ state: "failed", error: "gone" })] }],
    [
      "a btw with an answer",
      "btwAnswered",
      { attempts: [attempt({ delivery: "btw", replyId: OTHER })] },
    ],
    [
      "a btw whose Retry has no answer",
      "btwNotAnswered",
      { attempts: [attempt({ delivery: "btw", attempt: 2 })] },
    ],
  ])("is left out as %s", async (_kind, reason, fields) => {
    const { leftOut, posts } = await count([direct(fields)], [{ rows: [IDLE, ...LATER] }]);
    expect(posts).toEqual([]);
    expect(leftOut).toEqual({ ...NOTHING_LEFT_OUT, [reason]: 1 });
  });

  test("sent as a btw with no answer counts only where the plugin can have shown it as a card", async () => {
    const btw = [direct({ attempts: [attempt({ delivery: "btw" })] })];
    const transcripts = [{ rows: [IDLE, ...LATER] }];
    expect((await count(btw, transcripts, [listed(-9, "33.5.5")])).posts).toMatchObject([
      { outcome: "missed" },
    ]);
    const leftOut = { ...NOTHING_LEFT_OUT, btwNotAnswered: 1 };
    expect((await count(btw, transcripts, [listed(-9, "33.6.0")])).leftOut).toEqual(leftOut);
    expect((await count(btw, transcripts, [], false)).leftOut).toEqual(leftOut);
  });
});

describe("the plugin of a session at a send", () => {
  const pluginOf = async (saved: readonly ListedSession[]) => {
    const { posts } = await count([direct()], [{ rows: [IDLE, ...LATER] }], saved);
    return [posts[0]?.readsComments, posts[0]?.plugin];
  };

  test.each([
    ["@sjawhar/pi-envoy", "33.5.5", "33.6.0"],
    ["@sjawhar/claude-envoy", "18.5.7", "18.6.0"],
    ["@sjawhar/codex-envoy", "18.5.9", "18.6.0"],
  ])("%s %s is older, and %s reads a direct post as a comment", async (name, older, reads) => {
    expect(await pluginOf([listed(-9, older, name), listed(9, older, name)])).toEqual([
      "no",
      `${name} ${older}`,
    ]);
    expect(await pluginOf([listed(-9, reads, name)])).toEqual(["yes", `${name} ${reads}`]);
  });

  test("is the one that the hub saw last before the send", async () => {
    const saved = [listed(-900, "33.5.0"), listed(-9, "33.7.0"), listed(-90, "33.5.5")];
    expect(await pluginOf(saved)).toEqual(["yes", "@sjawhar/pi-envoy 33.7.0"]);
  });

  test("is the one that reads comments, where a post was missed at two sends", async () => {
    const retried = direct({
      attempts: [attempt(), attempt({ attempt: 2, createdAt: at(8), settledAt: at(8) })],
    });
    const saved = [listed(-9, "33.5.5"), listed(4, "33.5.5"), listed(5, "33.7.0")];
    expect((await count([retried], [{ rows: [IDLE, ...LATER] }], saved)).posts).toMatchObject([
      { outcome: "missed", readsComments: "yes", sentAt: at(8) },
    ]);
  });

  test("gives the program too, where only a saved list holds the session", async () => {
    const { posts } = await count([direct()], [], [listed(-9, "33.7.0")]);
    expect(posts).toMatchObject([{ outcome: "no_transcript", program: "omp" }]);
  });

  test("is taken from the attached and the present list too", () => {
    const lists = sessionLists([listed(-9, "33.5.5")], [listed(9, "33.5.5")]);
    expect(lists.pluginAt(SESSION, SENT)).toEqual({
      plugin: "@sjawhar/pi-envoy 33.5.5",
      readsComments: "no",
    });
  });

  test("is told apart where a list holds the session with no plugin's name", async () => {
    const nameless = { session_id: SESSION, state: "live", last_seen: Date.parse(at(-9)) };
    expect(await pluginOf([nameless])).toEqual(["unknown", ""]);
    expect(await pluginOf([])).toEqual(["unknown", null]);
  });

  test("is not known where the hub saw the session only later, or never again, or saw it change", async () => {
    expect(await pluginOf([])).toEqual(["unknown", null]);
    expect(await pluginOf([listed(9, "33.7.0")])).toEqual(["unknown", null]);
    expect(await pluginOf([listed(-9, "33.5.5"), listed(9, "33.7.0")])).toEqual([
      "unknown",
      "@sjawhar/pi-envoy 33.5.5",
    ]);
    expect(await pluginOf([listed(-9, "33.5.5")])).toEqual(["unknown", "@sjawhar/pi-envoy 33.5.5"]);
    expect((await pluginOf([listed(-9, "33.5.5"), listed(9, "16.12.1")]))[0]).toBe("unknown");
  });

  test.each([
    ["@sjawhar/pi-envoy", "16.12.1"],
    ["@sjawhar/claude-envoy", "1.0.0"],
    ["@sjawhar/codex-envoy", "1.0.0"],
    ["@sjawhar/claude-envoy", "source"],
    ["@sjawhar/pi-envoy", "33.5.5.1"],
    ["another-client", "40.0.0"],
  ])("is not known by %s %s, which names no release", async (name, version) => {
    expect(await pluginOf([listed(-9, version, name)])).toEqual(["unknown", `${name} ${version}`]);
  });
});

describe("the report of direct posts", () => {
  const post: JudgedPost = {
    postId: POST,
    sessionId: SESSION,
    broadcast: false,
    program: "omp",
    plugin: "@sjawhar/pi-envoy 33.7.0",
    readsComments: "yes",
    sentAt: SENT,
    shown: 0,
    notCertain: false,
    outcome: "missed",
  };
  const none = { leftOut: NOTHING_LEFT_OUT, posts: [] };
  const sectionOf = (text: string, title: string): string =>
    text.split(`### ${title}`)[1]?.split("### ")[0] ?? "";

  test("tells a miss on a plugin that reads comments from one on an older plugin", () => {
    const ids = ["2", "3", "4", "5", "6", "7", "8", "9"].map((end) => POST.replace(/1$/, end));
    const [older = "", unknown = "", twice = "", ...notCertain] = ids;
    const [later = "", again = "", inATurn = "", expired = "", resting = ""] = notCertain;
    const text = directPostsReport({
      after: {
        leftOut: { ...none.leftOut, command: 6, btwAnswered: 4, btwNotAnswered: 3 },
        posts: [
          post,
          { ...post, postId: older, readsComments: "no", plugin: "@sjawhar/pi-envoy 33.5.5" },
          { ...post, postId: unknown, readsComments: "unknown", plugin: null },
          { ...post, postId: twice, shown: 2, outcome: "shown_twice", broadcast: true },
          { ...post, postId: later, outcome: "same_words_later", notCertain: true },
          { ...post, postId: again, outcome: "same_words_again", notCertain: true, plugin: "" },
          { ...post, postId: inATurn, outcome: "in_claude_turn", notCertain: true },
          { ...post, postId: expired, outcome: "expired", notCertain: true },
          { ...post, postId: resting, outcome: "in_claude_turn" },
        ],
      },
      before: { ...none, posts: [{ ...post, postId: OTHER, program: "codex" }] },
    }).join("\n");
    const idsUnder = (title: string) =>
      [POST, ...ids].filter((id) => sectionOf(text, title).includes(id));
    expect(idsUnder("Missed on a plugin that reads comments")).toEqual([POST]);
    expect(idsUnder("Missed on an older plugin")).toEqual([older]);
    expect(idsUnder("Missed, plugin not known")).toEqual([unknown]);
    expect(idsUnder("Not certain: read each by hand")).toEqual([later, again, inATurn, expired]);
    expect(idsUnder("Shown twice")).toEqual([twice]);
    expect(sectionOf(text, "Shown twice")).toMatch(new RegExp(`${twice}.+Broadcast copy.+2`));
    expect(sectionOf(text, "Not certain")).toMatch(new RegExp(`Perhaps missed.+${later}`));
    expect(sectionOf(text, "Not certain")).toMatch(new RegExp(`${again}.+Listed with no name`));
    expect(sectionOf(text, "Missed, plugin")).toContain("Not listed before the send");
    expect(text).toContain("| Missed | 3 / 0 | 0 / 0 | 0 / 1 | 0 / 0 | 0 / 0 | 3 / 1 |");
    expect(text).toContain("| Missed | 1 / 1 | 1 / 0 | 1 / 0 |");
    expect(text).toContain("a typed command 6 / 0");
    expect(text).toContain("a `btw` with an answer 4 / 0, with none 3 / 0.");
  });

  test("says so where no post was missed on a plugin that reads comments", () => {
    const text = directPostsReport({ after: none, before: none }).join("\n");
    expect(sectionOf(text, "Missed on a plugin that reads comments")).toContain("None.");
  });
});

test("the direct posts of a window are those with an attempt in it, without their words", async () => {
  const older = {
    ...direct({ createdAt: at(-600) }),
    attempts: [
      attempt({ createdAt: at(-600) }),
      attempt({ attempt: 2, createdAt: at(5), envelopeId: "env-2" }),
    ],
  };
  const queries: string[] = [];
  const connect = () => {
    const transaction = {
      unsafe: async (query: string) => {
        queries.push(query);
        return [{ records: JSON.stringify([older]) }];
      },
    };
    const sql = {
      begin: (_mode: string, read: (reads: typeof transaction) => unknown) => read(transaction),
      close: async () => {},
    };
    return sql as unknown as SQL;
  };
  const window = { from: SENT, to: at(60) };
  const [read] = await readDirectPosts(connect, window, true);
  expect(read?.attempts.map((one) => one.attempt)).toEqual([2]);
  expect(queries).toHaveLength(1);
  expect(await readDirectPosts(connect, window, false)).toHaveLength(1);
  expect(queries[1]).toContain("from messages");
  expect(queries[1]).toContain("i.post_kind in ('message', 'broadcast')");
});

test("the words of a post with many spaces are read at once", () => {
  const words = `Look${" ".repeat(200_000)}here.`;
  const [turn] = personTurnsOf("omp", { at: SENT, role: "user", text: ` \t${words}\r\n` });
  expect(turn?.words).toBe(digest(words));
});

test("only the turns of a session's own posts are kept", async () => {
  const rows = [prompt(1, WORDS), prompt(2, "Private words of the terminal.")];
  const source = sourceOf([{ rows }, { id: "s-two", rows }]);
  const heads = await source.heads([SESSION, "s-two"]);
  const known = new Map([[SESSION, new Set([digest(WORDS)])]]);
  expect([...(await readTurns(source, heads, known, at(-60)))]).toEqual([
    [SESSION, [{ at: Date.parse(at(1)), words: digest(WORDS) }]],
    ["s-two", []],
  ]);
});

test("the whole count reads the database first, and prints no words and no digest of them", async () => {
  const steps: string[] = [];
  const queries: string[] = [];
  const connect = () => {
    steps.push("database");
    const transaction = {
      unsafe: async (query: string) => {
        queries.push(query);
        return [{ records: JSON.stringify([direct({ createdAt: at(-60) })]) }];
      },
    };
    const sql = {
      begin: (_mode: string, read: (reads: typeof transaction) => unknown) => read(transaction),
      close: async () => {},
    };
    return sql as unknown as SQL;
  };
  const stored = sourceOf([{ rows: [IDLE, prompt(1, WORDS), says(2)] }]);
  const source: TranscriptSource = {
    ...stored,
    heads: (ids) => {
      steps.push("transcripts");
      return stored.heads(ids);
    },
  };
  const window = { from: SENT, to: at(60) };
  const saved = join(scratch, "saved.json");
  writeFileSync(saved, JSON.stringify([listed(-9, "33.7.0")]));
  const options = { releaseAt: SENT, countedAt: at(90), attached: [], now: [], saved: [saved] };
  const report = await countAll(
    { ...options, json: true, after: window, before: { from: at(-120), to: SENT } },
    connect,
    source
  );
  expect(steps.lastIndexOf("database")).toBeLessThan(steps.indexOf("transcripts"));
  expect(report.after?.directPosts.posts).toMatchObject([
    { outcome: "shown_once", plugin: "@sjawhar/pi-envoy 33.7.0", readsComments: "yes" },
  ]);
  expect(queries.filter((query) => query.includes("from messages m"))).toHaveLength(2);
  expect(report.before.directPosts.posts).toEqual([]);
  for (const printed of [JSON.stringify(report), renderReport(report)]) {
    expect(printed).not.toContain(WORDS);
    expect(printed).not.toContain(digest(WORDS));
  }
  expect(renderReport(report)).toContain("## Direct posts and broadcast copies");
  expect(renderReport(report)).toContain("Posts sent to a session: 1 / 0.");
});
