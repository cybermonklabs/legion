import { describe, expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { cardsOf } from "../older-plugin-cases/cards.ts";
import type { Attempt, CommentRecord } from "../older-plugin-cases/dispatch-records.ts";
import {
  type Judged,
  judgeWindow,
  type StoredSession,
  type WindowCount,
} from "../older-plugin-cases/rule.ts";
import { parseSessionList, sessionLists } from "../older-plugin-cases/session-lists.ts";
import { type ConversationRow, turnAfter } from "../older-plugin-cases/turns.ts";
import { lastWorkingDayBefore } from "../older-plugin-cases/windows.ts";
import { DATABASE_VARIABLE } from "../older-plugin-cases.ts";
import { censusChildEnvironment } from "./census-child-environment.ts";

const COMMENT = "10000000-0000-4000-8000-000000000001";
const OTHER = "10000000-0000-4000-8000-000000000002";
const ASK = "20000000-0000-4000-8000-000000000001";
const RELEASE = "2026-12-28T10:00:00.000Z";
const SENT = "2026-12-28T11:00:00.000Z";
const at = (minutes: number): string => new Date(Date.parse(SENT) + minutes * 60_000).toISOString();

function card(fields: {
  readonly comment: string;
  readonly id: string;
  readonly type?: string;
  readonly body?: string;
  readonly re?: string;
  readonly ask?: string;
}): string {
  const body = JSON.stringify(fields.body ?? "Please look at this before you go on.");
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

describe("a card", () => {
  const omp = (text: string) => ({ at: SENT, role: "custom:envoy-message", text });

  test("names its comment and its event on Oh My Pi", () => {
    expect(cardsOf("omp", omp(card({ comment: COMMENT, id: "dispatch-7" })))).toMatchObject([
      { commentId: COMMENT, eventId: "dispatch-7", type: "comment.created", oneLine: false },
    ]);
  });

  test("is read from both rows Claude Code writes", () => {
    const text = card({ comment: COMMENT, id: "dispatch-7" });
    const channel = `<channel source="plugin:claude-envoy:envoy" event_id="dispatch-7">\n${text}\n</channel>`;
    const prompt = `The claude-envoy plugin sent a message:\n${text}\n\nAddress the message above.`;
    const expected = [{ commentId: COMMENT, eventId: "dispatch-7" }];
    expect(cardsOf("claude", { at: SENT, role: "user:meta", text: channel })).toMatchObject(
      expected
    );
    expect(cardsOf("claude", { at: SENT, role: "user", text: prompt })).toMatchObject(expected);
  });

  test("is read from a Codex prompt, and each one from a Codex hook's batch", () => {
    const first = card({ comment: COMMENT, id: "dispatch-7" });
    const second = card({ comment: OTHER, id: "dispatch-8" });
    const batch = `Messages delivered to this session while it worked (Envoy, through the Envoy plugin):\n\n${first}\n\n${second}`;
    expect(cardsOf("codex", { at: SENT, role: "user", text: first })).toHaveLength(1);
    expect(
      cardsOf("codex", { at: SENT, role: "developer:harness", text: batch }).map((c) => c.commentId)
    ).toEqual([COMMENT, OTHER]);
  });

  test("is no row that only has the comment's id or words", () => {
    const words = `Comment ${COMMENT}: Please look at this.`;
    expect(cardsOf("omp", { at: SENT, role: "toolResult", text: words })).toEqual([]);
    expect(cardsOf("codex", { at: SENT, role: "user", text: words })).toEqual([]);
    expect(
      cardsOf("omp", omp(card({ comment: OTHER, id: "dispatch-8", re: COMMENT })))
    ).toMatchObject([{ commentId: OTHER }]);
  });

  test("of a reply on an ask names its event and the ask", () => {
    expect(cardsOf("omp", omp(card({ comment: COMMENT, id: "env-1", ask: ASK })))).toMatchObject([
      { commentId: undefined, eventId: "env-1", askId: ASK },
    ]);
  });

  test("is read where its body or its event as text is no JSON string", () => {
    const text = card({ comment: COMMENT, id: "dispatch-7" });
    const badBody = text.replace(/body: .*/, 'body: "a \\u in "the" body"');
    expect(cardsOf("omp", omp(badBody))).toMatchObject([
      { commentId: COMMENT, eventId: "dispatch-7", oneLine: false },
    ]);
    const badEvent = 'envoy:\n  from: dispatch\n  id: dispatch-7\n  dispatch: "{\\u"';
    expect(cardsOf("omp", omp(badEvent))).toMatchObject([{ eventId: "dispatch-7" }]);
  });

  test("is read where the plugin wrote its event as text", () => {
    const event = JSON.stringify({
      type: "comment.created",
      actor: { kind: "user", id: "alice@example.com" },
      payload: { id: COMMENT, body: "Please look at this." },
    });
    const text = `envoy:\n  from: dispatch\n  id: dispatch-7\n  dispatch: ${JSON.stringify(event)}`;
    expect(cardsOf("omp", omp(text))).toMatchObject([
      { commentId: COMMENT, eventId: "dispatch-7", type: "comment.created" },
    ]);
  });

  test("is the one line only where that line is the whole text", () => {
    const line = `You were shown this comment before. alice sent it to you as \`steer\`: dispatch://ACME-1/comment/${COMMENT}. Its text is not repeated here.`;
    const oneLine = (body: string) =>
      cardsOf("omp", omp(card({ comment: COMMENT, id: "e", body })))[0]?.oneLine;
    expect(oneLine(line)).toBe(true);
    expect(oneLine(`The plan says "${line}", and I agree.`)).toBe(false);
  });
});

describe("a turn after the frame", () => {
  const row = (minutes: number, kind: string, role = kind): ConversationRow => ({
    at: at(minutes),
    kind,
    role,
  });
  const turn = (rows: readonly ConversationRow[], openCallAt: string | null = null) =>
    turnAfter(rows, Date.parse(SENT), openCallAt);

  test("is not the rest of the turn in which the frame was sent", () => {
    const rows = [row(-2, "user"), row(1, "tool_result"), row(2, "assistant")];
    expect(turn(rows)).toEqual({ laterAt: undefined, open: false });
  });

  test("starts at a prompt after the agent's last words", () => {
    const rows = [row(-2, "user"), row(2, "assistant"), row(5, "user"), row(6, "assistant")];
    expect(turn(rows)).toEqual({ laterAt: Date.parse(at(5)), open: false });
  });

  test("is no message that arrives between two tool calls", () => {
    const rows = [
      row(-2, "user"),
      row(1, "tool_result"),
      row(2, "system", "custom:envoy-message"),
      row(3, "assistant"),
    ];
    expect(turn(rows).laterAt).toBeUndefined();
  });

  test("is open after a tool result, or while a call has no end", () => {
    expect(turn([row(-2, "user"), row(-1, "tool_result")]).open).toBe(true);
    expect(turn([row(-2, "user"), row(-1, "assistant")], at(-1)).open).toBe(true);
  });

  test("is not held open by a call that was left long before", () => {
    expect(turn([row(-2, "user"), row(-1, "assistant")], at(-600)).open).toBe(false);
  });
});

describe("the session lists", () => {
  const lists = sessionLists(
    parseSessionList('[{"session_id":"a","plugin":"@sjawhar/pi-envoy"}]'),
    parseSessionList(
      JSON.stringify({
        sessions: [
          { session_id: "a", plugin: "@sjawhar/pi-envoy", host_rules: ["comment-once"] },
          { session_id: "b", plugin: "@sjawhar/codex-envoy", state: "live" },
          { session_id: "c", plugin: "@sjawhar/claude-envoy", host_rules: ["comment-once"] },
          { session_id: "d", plugin: "another-client" },
        ],
      })
    )
  );

  test("group a session by the attached list, then by the read at the count", () => {
    expect(["a", "b", "c", "d", "e"].map((id) => lists.find(id, undefined))).toMatchObject([
      { list: "attached", program: "omp", rules: false, rulesLoadedSince: true },
      { list: "without", program: "codex", rules: false, live: true },
      { list: "with", program: "claude", rules: true },
      { list: "without", program: "other" },
      { list: "none", program: "unknown" },
    ]);
  });

  test("take the program of an unlisted session from its transcript", () => {
    expect(lists.find("e", "codex").program).toBe("codex");
  });

  test("refuse a file that holds no list", () => {
    expect(() => parseSessionList('{"error":"no"}')).toThrow("session list");
  });
});

test("the last full working day before a Monday is the Friday", () => {
  expect(lastWorkingDayBefore(RELEASE)).toEqual({
    from: "2026-12-25T00:00:00.000Z",
    to: "2026-12-26T00:00:00.000Z",
  });
});

describe("a pair of a comment and a session", () => {
  const SESSION = "s-one";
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
    requestedByKind: null,
    createdAt: SENT,
    withdrawnAt: null,
    mentionAddedAt: null,
    ...fields,
  });
  const comment = (fields: Partial<CommentRecord> = {}): CommentRecord => ({
    id: COMMENT,
    authorKind: "user",
    authorId: "alice@example.com",
    createdAt: SENT,
    askId: null,
    events: [
      {
        id: "7",
        type: "comment.created",
        createdAt: SENT,
        publishedAt: SENT,
        publishedDestinations: [`notifications.agent.${SESSION}`],
        refusedDestinations: {},
      },
    ],
    attempts: [],
    ...fields,
  });
  const noCopy = comment().events.map((event) => ({ ...event, publishedDestinations: [] }));
  const session = (fields: Partial<StoredSession> = {}): StoredSession => ({
    id: SESSION,
    host: "host-a",
    cwd: "/work",
    format: "omp",
    parent: null,
    startedAt: at(-600),
    endedAt: at(60),
    loadedAt: at(6000),
    openCallAt: null,
    cards: [],
    conversation: [
      { at: at(5), kind: "user", role: "user" },
      { at: at(6), kind: "assistant", role: "assistant" },
    ],
    ...fields,
  });
  const shown = (minutes: number, id: string, type = "comment.created") =>
    cardsOf("omp", {
      at: at(minutes),
      role: "custom:envoy-message",
      text: card({ comment: COMMENT, id, type }),
    });
  const judged = (
    record: CommentRecord,
    stored: StoredSession,
    now = "[]",
    after = true
  ): { pair: Judged | undefined; count: WindowCount } => {
    const count = judgeWindow({
      comments: [record],
      stored: new Map([[stored.id, stored]]),
      lists: sessionLists([], parseSessionList(now)),
      releaseAt: RELEASE,
      after,
    });
    return { count, pair: count.pairs[0] };
  };
  const WITH_RULES = `[{"session_id":"${SESSION}","plugin":"@sjawhar/pi-envoy","state":"live","host_rules":["comment-once"]}]`;

  test("reads the session from an agent subject in either form", () => {
    const events = comment().events.map((event) => ({
      ...event,
      publishedDestinations: [`notifications.agent.ACME.${SESSION}`],
    }));
    expect(judged(comment({ events }), session()).pair?.sessionId).toBe(SESSION);
  });

  test("is left out for the session's own comment, a queued frame and an answered btw", () => {
    const own = comment({ authorKind: "session", authorId: SESSION });
    const queued = comment({ events: noCopy, attempts: [attempt({ state: "queued" })] });
    const answered = comment({
      events: noCopy,
      attempts: [attempt({ delivery: "btw", replyId: OTHER })],
    });
    expect(judged(own, session()).count.leftOut.ownComment).toBe(1);
    expect(judged(queued, session()).count.leftOut.pendingOrQueued).toBe(1);
    expect(judged(answered, session()).count.leftOut.btw).toBe(1);
  });

  test("leaves out a btw before the release, a btw Retry, and a btw to a session with the rules", () => {
    const btw = comment({ events: noCopy, attempts: [attempt({ delivery: "btw" })] });
    const retried = comment({
      events: noCopy,
      attempts: [attempt({ delivery: "btw", attempt: 2, requestedByKind: "user" })],
    });
    expect(judged(btw, session(), "[]", false).count.leftOut.btw).toBe(1);
    expect(judged(retried, session()).count.leftOut.btw).toBe(1);
    expect(judged(btw, session(), WITH_RULES).count.leftOut.btw).toBe(1);
    expect(judged(btw, session()).pair?.outcome).toBe("loss");
  });

  test("is no loss where Dispatch records that the frame was refused", () => {
    const refused = comment({
      events: noCopy,
      attempts: [attempt({ state: "failed", error: "no live session s-one" })],
    });
    expect(judged(refused, session()).pair?.outcome).toBe("refused");
  });

  test("is still a loss where a failed send may have been delivered", () => {
    const unsure = comment({
      events: noCopy,
      attempts: [
        attempt({ state: "failed", error: "the message may already have been delivered." }),
      ],
    });
    expect(judged(unsure, session()).pair?.outcome).toBe("loss");
  });

  test("does not take the card of a resolution for a second card, nor for none", () => {
    const resolved = shown(9, "dispatch-9", "comment.resolved");
    const both = session({ cards: [...shown(1, "dispatch-7"), ...resolved] });
    expect(judged(comment(), both).pair?.outcome).toBe("shown_once");
    expect(judged(comment(), session({ cards: resolved })).pair?.outcome).toBe("other_id");
  });

  test("is shown by the card of a message, of a reply to one and of its edit", () => {
    for (const type of ["message.created", "message.answered"]) {
      const cards = shown(1, "dispatch-7", type);
      expect(judged(comment(), session({ cards }), "[]", false).pair?.outcome).toBe("shown_once");
      const edited = session({ cards: [...cards, ...shown(2, "dispatch-8", "message.edited")] });
      expect(judged(comment(), edited, "[]", false).pair?.outcome).toBe("edit");
    }
    const deleted = session({ cards: shown(1, "dispatch-9", "message.deleted") });
    expect(judged(comment(), deleted, "[]", false).pair?.outcome).toBe("other_id");
  });

  test("does not take another reply on the same ask for the lost one", () => {
    const replies = [COMMENT, OTHER].map((id, index) =>
      comment({
        id,
        askId: ASK,
        events: comment().events.map((event) => ({ ...event, id: String(7 + index) })),
      })
    );
    const cards = cardsOf("omp", {
      at: at(1),
      role: "custom:envoy-message",
      text: card({ comment: OTHER, id: "dispatch-8", ask: ASK }),
    });
    const { pairs } = judgeWindow({
      comments: replies,
      stored: new Map([[SESSION, session({ cards })]]),
      lists: sessionLists([], []),
      releaseAt: RELEASE,
      after: true,
    });
    expect(pairs.map((pair) => pair.outcome)).toEqual(["loss", "shown_once"]);
  });

  test("goes to what cannot be seen where the store is behind or knows no later turn", () => {
    const quiet = { conversation: [{ at: at(-9), kind: "assistant", role: "assistant" }] };
    expect(judged(comment(), session({ ...quiet, loadedAt: at(-1) })).pair?.outcome).toBe("behind");
    expect(judged(comment(), session({ ...quiet, loadedAt: null })).pair?.outcome).toBe("behind");
    expect(judged(comment(), session(quiet)).pair?.outcome).toBe("no_later_turn");
  });

  test("is read again while the session is in the turn in which the frame was sent", () => {
    const working = session({
      conversation: [{ at: at(-1), kind: "tool_result", role: "toolResult" }],
    });
    const live = `[{"session_id":"${SESSION}","plugin":"@sjawhar/pi-envoy","state":"live"}]`;
    expect(judged(comment(), working, live).pair?.outcome).toBe("in_turn");
  });

  test("breaks the rules with a second or a missing card, but not with the one line", () => {
    const line = `You were shown this comment before. alice sent it to you as \`steer\`: x. Its text is not repeated here.`;
    const oneLine = cardsOf("omp", {
      at: at(2),
      role: "custom:envoy-message",
      text: card({ comment: COMMENT, id: "env-1", body: line }),
    });
    const twice = session({ cards: [...shown(1, "dispatch-7"), ...shown(2, "dispatch-7")] });
    const once = session({ cards: [...shown(1, "dispatch-7"), ...oneLine] });
    expect(judged(comment(), twice, WITH_RULES).pair?.outcome).toBe("rules_broken");
    expect(judged(comment(), session(), WITH_RULES).pair?.outcome).toBe("rules_broken");
    expect(judged(comment(), once, WITH_RULES).pair?.outcome).toBe("shown_once");
  });

  test("before the release breaks no rules, whatever the session has loaded since", () => {
    const twice = session({ cards: [...shown(1, "dispatch-7"), ...shown(2, "dispatch-7")] });
    expect(judged(comment(), twice, WITH_RULES, false).pair?.outcome).toBe("other_repeat");
  });

  test("does not take two edits that the records do not name for one shown twice", () => {
    const cards = [
      ...shown(1, "dispatch-7"),
      ...shown(2, "dispatch-8", "comment.edited"),
      ...shown(3, "dispatch-9", "comment.edited"),
    ];
    expect(judged(comment(), session({ cards })).pair?.outcome).toBe("edit");
  });

  test("with a person's Retry 80 hours later is a Retry and not case 2", () => {
    const retried = comment({
      events: noCopy,
      attempts: [
        attempt({ delivery: "aside" }),
        attempt({ attempt: 2, envelopeId: "env-2", requestedByKind: "user", createdAt: at(4800) }),
      ],
    });
    const cards = [...shown(1, "env-1"), ...shown(4801, "env-2")];
    expect(judged(retried, session({ cards })).pair?.outcome).toBe("retry");
  });

  test("of a program with no plugin of ours is never one of the seven", () => {
    const other = `[{"session_id":"${SESSION}","plugin":"another-client","state":"live"}]`;
    const cards = [...shown(1, "dispatch-7"), ...shown(4801, "dispatch-7")];
    expect(judged(comment(), session({ cards }), other).pair).toMatchObject({
      program: "other",
      outcome: "other_repeat",
    });
  });

  test("reads only the frames after the release for an older message", () => {
    const [created] = comment().events;
    if (created === undefined) throw new Error("the comment has no event");
    const older = comment({
      createdAt: "2026-12-20T11:00:00.000Z",
      events: [
        {
          ...created,
          createdAt: "2026-12-20T11:00:00.000Z",
          publishedAt: "2026-12-20T11:00:00.000Z",
        },
      ],
      attempts: [attempt({ mentionAddedAt: SENT, target: "session:s-two", sessionId: "s-two" })],
    });
    expect(judged(older, session()).count.pairs.map((pair) => pair.sessionId)).toEqual(["s-two"]);
  });
});

describe("the script", () => {
  const home = temporaryDirectory("older-plugin-cases-home");
  const refusal = async (args: readonly string[]) => {
    const child = Bun.spawn(
      [process.execPath, join(import.meta.dir, "..", "older-plugin-cases.ts"), ...args],
      {
        env: { ...censusChildEnvironment(home), [DATABASE_VARIABLE]: undefined },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    expect({ code, stdout }).toEqual({ code: 1, stdout: "" });
    return stderr;
  };

  test("takes the database from its environment variable alone", async () => {
    const day = ["--release-at", RELEASE, "--day", "2026-12-25"];
    expect(await refusal(day)).toContain(DATABASE_VARIABLE);
    expect(await refusal([...day, "postgres://example/db"])).toContain("postgres://example/db");
  });

  test("refuses a window after the release without the attached sessions", async () => {
    expect(await refusal(["--release-at", RELEASE, "--day", "2026-12-28"])).toContain(
      "--sessions-attached"
    );
  });
});
