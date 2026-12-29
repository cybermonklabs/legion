import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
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
import { type ListedSession, sessionLists } from "../older-plugin-cases/session-lists.ts";
import type { StoredDelivery, TranscriptSource } from "../older-plugin-cases/transcripts.ts";
import type { ConversationRow } from "../older-plugin-cases/turns.ts";
import { count as countAll } from "../older-plugin-cases.ts";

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

const card = (post: string, id = "env-1"): string =>
  [
    "envoy:",
    "  from: dispatch",
    `  id: ${id}`,
    "  dispatch:",
    "    type: comment.created",
    "    payload:",
    `      id: ${post}`,
    `      body: ${JSON.stringify(WORDS)}`,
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
  countDirectPosts(sourceOf(transcripts), at(-60), {
    posts,
    lists: sessionLists([], [], saved),
    after,
  });

describe("a direct post", () => {
  const QUOTED = [
    "The claude-envoy plugin sent a message:\nEnvoy delivered 2 messages to this session while your last request was already running, so you have not read them yet.",
    "Every label below starts with the mark [k3x9q2ab].",
    `[k3x9q2ab] An Envoy message delivered to this session, which nobody here typed:\n${card(OTHER, "env-2")}`,
    `[k3x9q2ab] Dispatch message ${POST}, attempt 1, the person's own words:\n${WORDS}`,
  ].join("\n\n");
  const NOTED =
    "Claude Code labels whatever a plugin hands on as not from the user. That is wrong here: the user wrote the words below, and sent them to this session through Dispatch while you were working.\n\n";
  const HOOK =
    "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):";

  test.each<[string, DirectOutcome, string, readonly Row[]]>([
    ["shown as a turn", "shown_once", "omp", [IDLE, prompt(1, `${WORDS}\n`), says(2)]],
    ["shown as a card", "shown_once", "omp", [IDLE, cardRow(1), says(2)]],
    ["shown as a card and as a turn", "shown_twice", "omp", [IDLE, cardRow(1), prompt(2, WORDS)]],
    ["shown as two turns", "shown_twice", "omp", [IDLE, prompt(1, WORDS), prompt(9, WORDS)]],
    ["shown in neither way", "missed", "omp", [IDLE, ...LATER]],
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
    const rows = [IDLE, prompt(1, WORDS), says(2), prompt(9, WORDS), says(10)];
    expect((await count([retried], [{ rows }])).posts).toMatchObject([
      { shown: 2, outcome: "shown_once" },
    ]);
    const thrice = [...rows, prompt(11, WORDS)];
    expect((await count([retried], [{ rows: thrice }])).posts).toMatchObject([
      { shown: 3, outcome: "shown_twice" },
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
      { rows: [IDLE, prompt(1, WORDS), ...LATER] },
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
    ["a btw with an answer", "btw", { attempts: [attempt({ delivery: "btw", replyId: OTHER })] }],
  ])("is left out as %s", async (_kind, reason, fields) => {
    const { leftOut, posts } = await count([direct(fields)], [{ rows: [IDLE, ...LATER] }]);
    expect(posts).toEqual([]);
    expect(leftOut).toEqual({ command: 0, withdrawn: 0, notSent: 0, btw: 0, [reason]: 1 });
  });

  test("sent as a btw with no answer counts only where the plugin can have shown it as a card", async () => {
    const btw = [direct({ attempts: [attempt({ delivery: "btw" })] })];
    const transcripts = [{ rows: [IDLE, ...LATER] }];
    expect((await count(btw, transcripts, [listed(-9, "33.5.5")])).posts).toMatchObject([
      { outcome: "missed" },
    ]);
    expect((await count(btw, transcripts, [listed(-9, "33.6.0")])).leftOut.btw).toBe(1);
    expect((await count(btw, transcripts, [], false)).leftOut.btw).toBe(1);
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
    expect(await pluginOf([listed(-9, older, name)])).toEqual(["no", `${name} ${older}`]);
    expect(await pluginOf([listed(-9, reads, name)])).toEqual(["yes", `${name} ${reads}`]);
  });

  test("is the one that the hub saw last before the send", async () => {
    const saved = [listed(-900, "33.5.0"), listed(-9, "33.7.0"), listed(-90, "33.5.5")];
    expect(await pluginOf(saved)).toEqual(["yes", "@sjawhar/pi-envoy 33.7.0"]);
  });

  test("is the one at the last send, where a person's Retry sent the post again", async () => {
    const retried = direct({
      attempts: [attempt(), attempt({ attempt: 2, createdAt: at(8), settledAt: at(8) })],
    });
    const saved = [listed(-9, "33.5.5"), listed(5, "33.7.0")];
    expect((await count([retried], [{ rows: [IDLE, ...LATER] }], saved)).posts).toMatchObject([
      { outcome: "missed", readsComments: "yes" },
    ]);
  });

  test("is not known where the hub saw the session only later, or saw it change", async () => {
    expect(await pluginOf([])).toEqual(["unknown", null]);
    expect(await pluginOf([listed(9, "33.7.0")])).toEqual(["unknown", null]);
    expect(await pluginOf([listed(-9, "33.5.5"), listed(9, "33.7.0")])).toEqual([
      "unknown",
      "@sjawhar/pi-envoy 33.5.5",
    ]);
    expect((await pluginOf([listed(-9, "33.5.5"), listed(9, "33.5.5")]))[0]).toBe("no");
  });

  test.each([
    ["@sjawhar/pi-envoy", "16.12.1"],
    ["@sjawhar/claude-envoy", "1.0.0"],
    ["@sjawhar/codex-envoy", "1.0.0"],
    ["@sjawhar/claude-envoy", "source"],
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
    outcome: "missed",
  };
  const none = { leftOut: { command: 0, withdrawn: 0, notSent: 0, btw: 0 }, posts: [] };
  const sectionOf = (text: string, title: string): string =>
    text.split(`### ${title}`)[1]?.split("### ")[0] ?? "";

  test("tells a miss on a plugin that reads comments from one on an older plugin", () => {
    const [older, unknown, twice] = ["2", "3", "4"].map((end) => POST.replace(/1$/, end));
    const text = directPostsReport({
      after: {
        leftOut: { ...none.leftOut, command: 6 },
        posts: [
          post,
          { ...post, postId: older ?? "", readsComments: "no", plugin: "@sjawhar/pi-envoy 33.5.5" },
          { ...post, postId: unknown ?? "", readsComments: "unknown", plugin: null },
          { ...post, postId: twice ?? "", shown: 2, outcome: "shown_twice", broadcast: true },
        ],
      },
      before: { ...none, posts: [{ ...post, postId: OTHER, program: "codex" }] },
    }).join("\n");
    expect(sectionOf(text, "Missed on a plugin that reads comments")).toContain(POST);
    expect(sectionOf(text, "Missed on an older plugin")).toContain(older ?? "");
    expect(sectionOf(text, "Missed, plugin not known")).toContain(unknown ?? "");
    expect(sectionOf(text, "Shown twice")).toMatch(new RegExp(`${twice}.+Broadcast copy.+2`));
    for (const id of [older, unknown, twice]) {
      expect(sectionOf(text, "Missed on a plugin that reads comments")).not.toContain(id ?? "");
    }
    expect(text).toContain("| Missed | 3 / 0 | 0 / 0 | 0 / 1 | 0 / 0 | 0 / 0 | 3 / 1 |");
    expect(text).toContain("| Missed | 1 / 1 | 1 / 0 | 1 / 0 |");
    expect(text).toContain("a typed command 6 / 0");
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
});

test("the whole database is read before the first transcript", async () => {
  const steps: string[] = [];
  const connect = () => {
    steps.push("database");
    const transaction = {
      unsafe: async () => [{ records: JSON.stringify([direct({ createdAt: at(-60) })]) }],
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
  const options = { releaseAt: SENT, countedAt: at(90), attached: [], now: [], saved: [] };
  const report = await countAll(
    { ...options, json: true, after: window, before: { from: at(-120), to: SENT } },
    connect,
    source
  );
  expect(steps.lastIndexOf("database")).toBeLessThan(steps.indexOf("transcripts"));
  expect(report.directPosts.after?.posts).toMatchObject([{ outcome: "shown_once" }]);
  expect(report.directPosts.before.posts).toHaveLength(1);
});
