import { describe, expect, test } from "bun:test";
import { chmodSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import type { SQL } from "bun";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "../../../packages/contracts/src/dispatch-api-constants.ts";
import { cardsOf } from "../older-plugin-cases/cards.ts";
import {
  type Attempt,
  type CommentRecord,
  DATABASE_VARIABLE,
  readComments,
  readEvents,
  sessionsOf,
} from "../older-plugin-cases/dispatch-records.ts";
import { renderReport, windowReport } from "../older-plugin-cases/report.ts";
import {
  type Judged,
  namesBySession,
  type Outcome,
  pairsOf,
  type StoredSession,
  type WindowCount,
} from "../older-plugin-cases/rule.ts";
import { parseSessionList, sessionLists } from "../older-plugin-cases/session-lists.ts";
import {
  readSessions,
  type StoredDelivery,
  type TranscriptSource,
  transcriptStore,
} from "../older-plugin-cases/transcripts.ts";
import { type ConversationRow, turnAfter } from "../older-plugin-cases/turns.ts";
import { count, countWindow } from "../older-plugin-cases.ts";
import { censusChildEnvironment } from "./census-child-environment.ts";

const COMMENT = "10000000-0000-4000-8000-000000000001";
const OTHER = "10000000-0000-4000-8000-000000000002";
const ASK = "20000000-0000-4000-8000-000000000001";
const RELEASE = "2026-12-28T10:00:00.000Z";
const SENT = "2026-12-28T11:00:00.000Z";
const at = (minutes: number): string => new Date(Date.parse(SENT) + minutes * 60_000).toISOString();
const COUNT_BEFORE = join(import.meta.dir, "../__fixtures__/older-plugin-cases/count-before.json");
const noTranscripts: TranscriptSource = {
  heads: async () => [],
  async *deliveries() {},
  async *prompts() {},
  conversations: async () => new Map(),
};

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

const ONE_CARD = card({ comment: COMMENT, id: "dispatch-7" });
const CLAUDE_PROMPT = "The claude-envoy plugin sent a message:\n";
const UNREAD = [
  "Envoy delivered 2 messages to this session while your last request was already running, so you have not read them yet.",
  "Every label below starts with the mark [k3x9q2ab].",
  `[k3x9q2ab] An Envoy message delivered to this session, which nobody here typed:\n${ONE_CARD}`,
  `[k3x9q2ab] An Envoy message delivered to this session, which nobody here typed:\n${card({ comment: OTHER, id: "dispatch-8" })}`,
].join("\n\n");

describe("a card", () => {
  const omp = (text: string) => ({ at: SENT, role: "custom:envoy-message", text });

  test("names its comment and its event on Oh My Pi", () => {
    expect(cardsOf("omp", omp(card({ comment: COMMENT, id: "dispatch-7" })))).toMatchObject([
      { commentId: COMMENT, eventId: "dispatch-7", type: "comment.created", oneLine: false },
    ]);
  });

  test.each([
    ["a prompt with one card", "user", CLAUDE_PROMPT + ONE_CARD, [COMMENT]],
    ["a prompt that quotes unread messages", "user", CLAUDE_PROMPT + UNREAD, [COMMENT, OTHER]],
    ["a row in a turn", "user:meta", ONE_CARD, [COMMENT]],
    [
      "a row of its channel",
      "user:meta",
      `<channel source="plugin:claude-envoy:envoy" event_id="dispatch-7">\n${ONE_CARD}\n</channel>`,
      [COMMENT],
    ],
    ["no prompt in the person's own words", "user", `Read this:\n${ONE_CARD}`, []],
  ])("is read on Claude Code from %s", (_form, role, text, comments) => {
    expect(cardsOf("claude", { at: SENT, role, text }).map((c) => c.commentId)).toEqual(comments);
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

  const PASTED = `Look at this:\n\n${card({ comment: OTHER, id: "dispatch-8" })}`;
  const HOOK =
    "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):";
  test.each([
    ["Oh My Pi's row of one card", "omp", "custom:envoy-message", `${ONE_CARD}\n\n${PASTED}`],
    [
      "Claude Code's prompt with one card",
      "claude",
      "user",
      `${CLAUDE_PROMPT}${ONE_CARD}\n\n${PASTED}`,
    ],
    ["Claude Code's row in a turn", "claude", "user:meta", `${ONE_CARD}\n\n${PASTED}`],
    [
      "the person's own words in Claude Code's quoting prompt",
      "claude",
      "user",
      [
        `${CLAUDE_PROMPT}Envoy delivered 3 messages to this session while your last request was already running, so you have not read them yet.`,
        "Every label below starts with the mark [k3x9q2ab].",
        `[k3x9q2ab] Dispatch message m-1, the person's own words:\n${card({ comment: OTHER, id: "dispatch-8" })}`,
        `[k3x9q2ab] An Envoy message delivered to this session, which nobody here typed:\n${ONE_CARD}`,
        `[k3x9q2ab] Dispatch message m-2, the person's own words:\n[another1] An Envoy message delivered to this session, which nobody here typed:\n${PASTED}`,
      ].join("\n\n"),
    ],
    ["Codex's prompt with one card", "codex", "user", `${ONE_CARD}\n\n${PASTED}`],
    [
      "a person's message in Codex's hook",
      "codex",
      "developer:harness",
      `${HOOK}\n\n${ONE_CARD}\n\nA person wrote to you from Dispatch (message m-1):\n${PASTED}`,
    ],
  ])("is none that is pasted in %s", (_place, format, role, text) => {
    expect(cardsOf(format, { at: SENT, role, text }).map((c) => c.commentId)).toEqual([COMMENT]);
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
    expect(turn(rows)).toEqual({
      nextRowAt: Date.parse(at(1)),
      laterAt: undefined,
      open: false,
      sentInATurn: true,
    });
  });

  test("starts at a prompt after the agent's last words", () => {
    const rows = [row(-2, "user"), row(2, "assistant"), row(5, "user"), row(6, "assistant")];
    expect(turn(rows)).toEqual({
      nextRowAt: Date.parse(at(2)),
      laterAt: Date.parse(at(5)),
      open: false,
      sentInATurn: true,
    });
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

  test("knows the next row, and by it whether the frame was sent in a turn", () => {
    const waiting = [row(-2, "user"), row(-1, "assistant")];
    const next = Date.parse(at(1));
    expect(turn(waiting)).toMatchObject({ nextRowAt: undefined, sentInATurn: false });
    expect(turn([...waiting, row(1, "user")])).toMatchObject({
      nextRowAt: next,
      sentInATurn: false,
    });
    expect(turn([...waiting, row(1, "tool_result")])).toMatchObject({
      nextRowAt: next,
      sentInATurn: true,
    });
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

  test("give a comment's session no program that only a saved list knows", () => {
    const saved = parseSessionList(
      '[{"session_id":"e","plugin":"another-client","last_seen":1798455600000}]'
    );
    const withSaved = sessionLists([], [], saved);
    expect(withSaved.find("e", undefined).program).toBe("unknown");
    expect(withSaved.find("e", "codex").program).toBe("codex");
  });

  test("take the program of an unlisted session from its transcript", () => {
    expect(lists.find("e", "codex").program).toBe("codex");
  });

  test("refuse a file that holds no list", () => {
    expect(() => parseSessionList('{"error":"no"}')).toThrow("session list");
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
    settledAt: SENT,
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
  type Stored = StoredSession & { readonly conversation: readonly ConversationRow[] };
  const session = (fields: Partial<Stored> = {}): Stored => ({
    id: SESSION,
    host: "host-a",
    cwd: "/work",
    format: "omp",
    parent: null,
    startedAt: at(-600),
    endedAt: at(60),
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
  const judgedAll = (
    comments: readonly CommentRecord[],
    sessions: readonly Stored[],
    now = "[]"
  ): WindowCount => {
    const stored = new Map(sessions.map((one) => [one.id, one]));
    const lists = sessionLists([], parseSessionList(now));
    const window = pairsOf({ comments, stored, lists });
    return {
      ...window,
      pairs: window.pairs.map((pair) =>
        pair.judged(pair.turnsIn(stored.get(pair.sessionId)?.conversation ?? []))
      ),
    };
  };
  const judged = (
    record: CommentRecord,
    stored: Stored,
    now = "[]"
  ): { pair: Judged | undefined; count: WindowCount } => {
    const count = judgedAll([record], [stored], now);
    return { count, pair: count.pairs[0] };
  };
  const WITH_RULES = `[{"session_id":"${SESSION}","plugin":"@sjawhar/pi-envoy","state":"live","host_rules":["comment-once"]}]`;
  const LIVE = `[{"session_id":"${SESSION}","plugin":"@sjawhar/pi-envoy","state":"live"}]`;

  const retry = attempt({ attempt: 2, envelopeId: "env-2", requestedByKind: "user" });
  const toRole = attempt({ target: "role:worker", sessionId: "s-two", envelopeId: "env-3" });
  const sentToBoth = comment().events.map((event) => ({
    ...event,
    publishedDestinations: [`notifications.agent.${SESSION}`, "notifications.agent.s-two"],
  }));
  const windowMinutes = DELIVERY_DUPLICATE_WINDOW_MS / 60_000;
  const parent = session({ id: "s-parent", format: "claude", cards: shown(1, "dispatch-7") });
  const fork = { format: "claude", parent: "s-parent", startedAt: at(2) };

  test.each<[string, Outcome, CommentRecord, readonly Stored[]]>([
    [
      "case 1, a second card on Claude Code",
      "case_1",
      comment(),
      [
        session({
          format: "claude",
          cards: [...shown(1, "dispatch-7"), ...shown(2, "dispatch-7")],
        }),
      ],
    ],
    [
      "case 2, a second card after the plugin forgot the first",
      "case_2",
      comment(),
      [session({ cards: [...shown(1, "dispatch-7"), ...shown(windowMinutes + 2, "dispatch-7")] })],
    ],
    [
      "no case, a second card on Oh My Pi just before that",
      "other_repeat",
      comment(),
      [session({ cards: [...shown(1, "dispatch-7"), ...shown(windowMinutes + 1, "dispatch-7")] })],
    ],
    [
      "case 3, a card in a fork whose parent was shown this version",
      "case_3",
      comment(),
      [session({ ...fork, cards: shown(3, "dispatch-7") }), parent],
    ],
    [
      "no case, a fork that was shown only an edit",
      "shown_once",
      comment(),
      [session({ ...fork, cards: shown(3, "dispatch-8", "comment.edited") }), parent],
    ],
    [
      "case 4, the copy after the card of a Retry",
      "case_4",
      comment({ attempts: [attempt({ state: "failed", error: "no live session" }), retry] }),
      [session({ cards: [...shown(1, "env-2"), ...shown(2, "dispatch-7")] })],
    ],
    [
      "case 5, a Retry after a queued mention that was shown",
      "case_5",
      comment({ events: noCopy, attempts: [attempt({ state: "queued" }), retry] }),
      [session({ cards: [...shown(1, "env-1"), ...shown(2, "env-2")] })],
    ],
    [
      "case 6, no card where another session of the program had one",
      "case_6",
      comment({ events: sentToBoth }),
      [session(), session({ id: "s-two", endedAt: at(4), cards: shown(1, "dispatch-7") })],
    ],
    [
      "case 7, no card where the role's mention reached another session",
      "case_7",
      comment({ attempts: [toRole] }),
      [session()],
    ],
    [
      "a loss, where the role's mention failed",
      "loss",
      comment({ attempts: [{ ...toRole, state: "failed", error: "no live session" }] }),
      [session()],
    ],
    [
      "a loss, where the role's mention was withdrawn",
      "loss",
      comment({ attempts: [{ ...toRole, withdrawnAt: at(1) }] }),
      [session()],
    ],
    [
      "not seen, sent to Claude Code while a turn ran",
      "in_claude_turn",
      comment(),
      [
        session({
          format: "claude",
          conversation: [
            { at: at(-1), kind: "tool_result", role: "tool_result" },
            { at: at(1), kind: "assistant", role: "assistant" },
            ...session().conversation,
          ],
        }),
      ],
    ],
    [
      "a loss on Claude Code, sent between two turns",
      "loss",
      comment(),
      [session({ format: "claude" })],
    ],
    [
      "expired, no row until the stream no longer kept it",
      "expired",
      comment({ attempts: [toRole] }),
      [
        session({
          conversation: [
            { at: at(windowMinutes + 1), kind: "user", role: "user" },
            { at: at(windowMinutes + 2), kind: "assistant", role: "assistant" },
          ],
        }),
      ],
    ],
    [
      "a loss, with a row at the last moment at which the stream kept it",
      "loss",
      comment(),
      [
        session({
          conversation: [
            { at: at(windowMinutes), kind: "user", role: "user" },
            { at: at(windowMinutes + 2), kind: "assistant", role: "assistant" },
          ],
        }),
      ],
    ],
    [
      "not seen, sent again after the last stored row",
      "no_later_row",
      comment({ attempts: [attempt({ settledAt: at(30) })] }),
      [session()],
    ],
    [
      "not seen, sent again without a recorded time",
      "no_send_time",
      comment({ attempts: [attempt({ settledAt: null })] }),
      [session()],
    ],
    [
      "not seen, sent to Claude Code once in a turn and once after it",
      "in_claude_turn",
      comment({ attempts: [attempt({ settledAt: at(6.5) })] }),
      [
        session({
          format: "claude",
          conversation: [
            { at: at(1), kind: "tool_result", role: "tool_result" },
            { at: at(6), kind: "assistant", role: "assistant" },
            { at: at(7), kind: "user", role: "user" },
            { at: at(8), kind: "assistant", role: "assistant" },
          ],
        }),
      ],
    ],
  ])("is %s", (_name, outcome, record, sessions) => {
    const { pairs } = judgedAll([record], sessions);
    expect(pairs.find((pair) => pair.sessionId === SESSION)?.outcome).toBe(outcome);
  });

  test("goes by the time at which a send that waited was sent", () => {
    const waited = (settledAt: string | null) =>
      judged(comment({ events: noCopy, attempts: [attempt({ settledAt })] }), session()).pair;
    expect(waited(at(4))).toMatchObject({ outcome: "loss", sentAt: at(4) });
    expect(waited(at(30))?.outcome).toBe("no_later_row");
    expect(waited(null)).toMatchObject({ outcome: "no_send_time", sentAt: null });
  });

  test("has no time of its send while its event is not published everywhere", () => {
    const events = comment().events.map((event) => ({ ...event, publishedAt: null }));
    expect(judged(comment({ events }), session()).pair?.outcome).toBe("no_send_time");
  });

  test.each([
    `notifications.agent.${SESSION}`,
    `notifications.agent.ACME.${SESSION}`,
    `notifications.dispatch.agent.ACME.${SESSION}`,
  ])("reads the session from the subject %s", (subject) => {
    const events = comment().events.map((event) => ({
      ...event,
      publishedDestinations: [subject],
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

  test("leaves out a btw Retry, and a btw to a session with the rules", () => {
    const btw = comment({ events: noCopy, attempts: [attempt({ delivery: "btw" })] });
    const retried = comment({
      events: noCopy,
      attempts: [attempt({ delivery: "btw", attempt: 2, requestedByKind: "user" })],
    });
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
      expect(judged(comment(), session({ cards })).pair?.outcome).toBe("shown_once");
      const edited = session({ cards: [...cards, ...shown(2, "dispatch-8", "message.edited")] });
      expect(judged(comment(), edited).pair?.outcome).toBe("edit");
    }
    const deleted = session({ cards: shown(1, "dispatch-9", "message.deleted") });
    expect(judged(comment(), deleted).pair?.outcome).toBe("other_id");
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
    const { pairs } = judgedAll(replies, [session({ cards })]);
    expect(pairs.map((pair) => pair.outcome)).toEqual(["loss", "shown_once"]);
  });

  test("goes to what cannot be seen where no row or no turn comes after the send", () => {
    const waiting = session({
      conversation: [{ at: at(-9), kind: "assistant", role: "assistant" }],
    });
    const rested = session({
      conversation: [
        { at: at(-9), kind: "user", role: "user" },
        { at: at(1), kind: "assistant", role: "assistant" },
      ],
    });
    expect(judged(comment(), waiting).pair?.outcome).toBe("no_later_row");
    expect(judged(comment(), waiting, LIVE).pair?.outcome).toBe("no_later_row");
    expect(judged(comment(), rested).pair?.outcome).toBe("no_later_turn");
    expect(judged(comment(), rested, LIVE).pair?.outcome).toBe("loss");
  });

  test("is read again while the session is in the turn in which the frame was sent", () => {
    const working = session({
      conversation: [{ at: at(-1), kind: "tool_result", role: "toolResult" }],
    });
    expect(judged(comment(), working, LIVE).pair?.outcome).toBe("in_turn");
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

  test("counts a comment as sent only where it was, and not where it waits", () => {
    const waiting = comment({ events: noCopy, attempts: [attempt({ state: "queued" })] });
    const own = comment({ authorKind: "session", authorId: SESSION });
    const refused = comment({
      events: noCopy,
      attempts: [attempt({ state: "failed", error: "no live session" })],
    });
    expect(judgedAll([waiting, own, refused, comment()], [session()]).comments).toBe(1);
  });

  test("is judged only after the turns of its stored session were read", () => {
    const stored = new Map([[SESSION, session()]]);
    const lists = sessionLists([], []);
    const { pairs } = pairsOf({ comments: [comment()], stored, lists });
    expect(() => pairs[0]?.judged(undefined)).toThrow("were not read");
  });

  const sourceOf = (
    sessions: readonly Stored[],
    deliveries: () => readonly StoredDelivery[],
    onTurns: (sessionIds: readonly string[]) => void = () => {}
  ): TranscriptSource => ({
    heads: async (ids) => sessions.filter(({ id }) => ids.includes(id)),
    async *deliveries(ids) {
      yield* deliveries().filter(({ sessionId }) => ids.includes(sessionId));
    },
    async *prompts() {},
    conversations: async (ids) => {
      onTurns(ids);
      return new Map(
        sessions
          .filter(({ id }) => ids.includes(id))
          .map(({ id, conversation }) => [id, [...conversation]])
      );
    },
  });
  const delivered = (sessionId: string, text: string): StoredDelivery => ({
    sessionId,
    at: at(1),
    role: "custom:envoy-message",
    text,
  });
  const lists = sessionLists([], []);

  test("reads the cards again after the turns, before a comment counts as lost", async () => {
    let imported = false;
    const source = sourceOf(
      [session()],
      () => (imported ? [delivered(SESSION, ONE_CARD)] : []),
      () => {
        imported = true;
      }
    );
    const { pairs } = await countWindow(source, at(-60), {
      lists,
      comments: [comment()],
    });
    expect(pairs).toMatchObject([{ outcome: "shown_once", cards: 1 }]);
  });

  test("is case 6 where the other session's card came with a later second read", async () => {
    const between = Array.from({ length: 20 }, (_, index) => `s-p-${index}`);
    const ids = [SESSION, ...between, "s-two"];
    const events = comment().events.map((event) => ({
      ...event,
      publishedDestinations: ids.map((id) => `notifications.agent.${id}`),
    }));
    let imported = false;
    const source = sourceOf(
      [
        session(),
        ...between.map((id) => session({ id, host: "host-b" })),
        session({ id: "s-two", endedAt: at(4) }),
      ],
      () => (imported ? [delivered("s-two", ONE_CARD)] : []),
      (asked) => {
        imported ||= asked.includes("s-two");
      }
    );
    const { pairs } = await countWindow(source, at(-60), {
      lists,
      comments: [comment({ events })],
    });
    expect(pairs.find((pair) => pair.sessionId === SESSION)?.outcome).toBe("case_6");
    expect(pairs.find((pair) => pair.sessionId === "s-two")?.outcome).toBe("shown_once");
  });

  test("is case 3 where the parent's card came with the second read", async () => {
    const events = comment().events.map((event) => ({
      ...event,
      publishedDestinations: [`notifications.agent.${SESSION}`, "notifications.agent.s-parent"],
    }));
    const prompt = { role: "user", text: CLAUDE_PROMPT + ONE_CARD };
    let imported = false;
    const source = sourceOf(
      [session({ ...fork }), session({ id: "s-parent", format: "claude" })],
      () => [
        { sessionId: SESSION, at: at(3), ...prompt },
        ...(imported ? [{ sessionId: "s-parent", at: at(1), ...prompt }] : []),
      ],
      () => {
        imported = true;
      }
    );
    const { pairs } = await countWindow(source, at(-60), {
      lists,
      comments: [comment({ events })],
    });
    expect(pairs.find((pair) => pair.sessionId === SESSION)?.outcome).toBe("case_3");
  });

  test("reads the turns of a few sessions at a time", async () => {
    const ids = Array.from({ length: 45 }, (_, index) => `s-${index}`);
    const events = comment().events.map((event) => ({
      ...event,
      publishedDestinations: ids.map((id) => `notifications.agent.${id}`),
    }));
    const read: number[] = [];
    const source = sourceOf(
      ids.map((id) => session({ id })),
      () => [],
      (asked) => read.push(asked.length)
    );
    const { pairs } = await countWindow(source, at(-60), {
      lists,
      comments: [comment({ events })],
    });
    expect(read).toEqual([20, 20, 5]);
    expect(pairs.map((pair) => pair.outcome)).toEqual(ids.map(() => "loss"));
  });

  test("keeps no card but those of the comments sent to a session or to its fork", async () => {
    const other = card({ comment: OTHER, id: "dispatch-8" });
    const cards = [SESSION, "s-parent"].flatMap((id) => [
      delivered(id, ONE_CARD),
      delivered(id, other),
    ]);
    const source = sourceOf(
      [session({ parent: "s-parent" }), session({ id: "s-parent" })],
      () => cards
    );
    const stored = await readSessions(source, namesBySession([comment()]), at(-60));
    expect([...stored].map(([id, one]) => [id, one.cards.map((c) => c.commentId)])).toEqual([
      [SESSION, [COMMENT]],
      ["s-parent", [COMMENT]],
    ]);
  });
});

describe("the comments of a window", () => {
  const record = (id: string, fields: object) => ({
    id,
    authorKind: "user",
    authorId: "alice@example.com",
    createdAt: SENT,
    askId: null,
    attempts: [],
    ...fields,
  });
  const copy = [
    {
      id: "7",
      type: "comment.created",
      createdAt: SENT,
      publishedAt: SENT,
      publishedDestinations: ["notifications.agent.s-one"],
      refusedDestinations: {},
    },
  ];
  const sent = record(COMMENT, {});

  const connectTo = (records: readonly object[], steps: string[]) => () => {
    steps.push("connect");
    const transaction = {
      unsafe: async (_query: string, [from, to]: readonly string[] = []) => {
        steps.push(`${from} to ${to}`);
        return [{ records: JSON.stringify(records) }];
      },
    };
    const sql = {
      begin: (_mode: string, read: (reads: typeof transaction) => unknown) => read(transaction),
      close: async () => steps.push("close"),
    };
    return sql as unknown as SQL;
  };

  test("hold of an older message only what was sent since the window began", async () => {
    const event = { publishedAt: null, publishedDestinations: [], refusedDestinations: {} };
    const attempt = {
      ...{ attempt: 1, delivery: "steer", resolvedSessionId: null, envelopeId: null },
      ...{ state: "sent", error: null, resolveError: null, replyId: null, requestedByKind: null },
      ...{ settledAt: null, withdrawnAt: null, mentionAddedAt: null },
    };
    const events = [
      {
        ...event,
        id: "7",
        type: "comment.created",
        createdAt: "2026-12-28T10:01:00.000Z",
        publishedDestinations: ["notifications.agent.s-copy"],
      },
      { ...event, id: "8", type: "comment.edited", createdAt: "2026-12-28T11:06:00.000Z" },
    ];
    const older = record(COMMENT, {
      createdAt: "2026-12-28T10:01:00.000Z",
      attempts: [
        {
          ...attempt,
          target: "session:s-one",
          sessionId: "s-one",
          createdAt: "2026-12-28T10:01:00.000Z",
        },
        {
          ...attempt,
          target: "session:s-two",
          sessionId: "s-two",
          createdAt: "2026-12-28T11:06:00.000Z",
        },
      ],
    });
    const window = { from: "2026-12-28T11:00:00.000Z", to: "2026-12-28T12:00:00.000Z" };
    const found = new Map([[COMMENT, events]]);
    const [read] = await readComments(connectTo([older], []), window, found);
    if (read === undefined) throw new Error("the older message was not read");
    expect(sessionsOf(read)).toEqual(["s-two"]);
    expect(read.events.map(({ id }) => id)).toEqual(["8"]);
  });

  test("keep the copy of a new comment whose event was stamped just before the window", async () => {
    const early = record(COMMENT, { createdAt: "2026-12-28T11:00:00.004Z" });
    const events = copy.map((event) => ({ ...event, createdAt: "2026-12-28T10:59:59.998Z" }));
    const window = { from: "2026-12-28T11:00:00.000Z", to: "2026-12-28T12:00:00.000Z" };
    const found = new Map([[COMMENT, events]]);
    const comments = await readComments(connectTo([early], []), window, found);
    expect(comments.map(sessionsOf)).toEqual([["s-one"]]);
  });

  test("are read in parts, each once, and kept where a session or an ask names them", async () => {
    const reply = record(OTHER, { askId: ASK });
    const unsent = record("10000000-0000-4000-8000-000000000003", {});
    const steps: string[] = [];
    const connect = connectTo([sent, reply, unsent], steps);
    const window = { from: "2026-12-28T10:00:00.000Z", to: "2026-12-28T20:00:00.000Z" };
    const comments = await readComments(connect, window, new Map([[COMMENT, copy]]));
    expect(comments.map(({ id }) => id)).toEqual([COMMENT, OTHER]);
    const first = "2026-12-28T10:00:00.000Z to 2026-12-28T16:00:00.000Z";
    const second = "2026-12-28T16:00:00.000Z to 2026-12-28T20:00:00.000Z";
    expect(steps).toEqual([...["connect", first, "close"], ...["connect", second, "close"]]);
  });

  test("find their events by time, from an hour before the window until the count", async () => {
    const [event] = copy;
    const slices = [
      [
        { ...event, post: COMMENT, id: "10" },
        { ...event, post: OTHER, id: "8" },
      ],
      [{ ...event, post: COMMENT, id: "9", type: "comment.edited" }],
    ];
    const steps: string[] = [];
    const connect = () => connectTo(slices.shift() ?? [], steps)();
    const pause = async () => {
      steps.push("pause");
    };
    const from = "2026-12-28T10:00:00.000Z";
    const events = await readEvents(connect, from, "2026-12-28T12:30:00.000Z", pause);
    expect([...events].map(([post, of]) => [post, of.map(({ id }) => id)])).toEqual([
      [COMMENT, ["9", "10"]],
      [OTHER, ["8"]],
    ]);
    expect(steps).toEqual([
      ...["connect", "2026-12-28T09:00:00.000Z to 2026-12-28T11:00:00.000Z", "close", "pause"],
      ...["connect", "2026-12-28T11:00:00.000Z to 2026-12-28T12:30:00.000Z", "close"],
    ]);
  });

  test("keep their copies where the window ends after the time of the count", async () => {
    const createdAt = "2026-12-28T15:30:00.000Z";
    const rowsOf = (query: string) => {
      if (query.includes("from event_delivery")) return [{ ...copy[0], post: COMMENT, createdAt }];
      return query.includes("'broadcast'") ? [] : [record(COMMENT, { createdAt })];
    };
    const connect = () => {
      const transaction = {
        unsafe: async (query: string, [from = "", to = ""]: readonly string[] = []) => {
          const rows = rowsOf(query).filter(() => createdAt >= from && createdAt < to);
          return [{ records: JSON.stringify(rows) }];
        },
      };
      const sql = {
        begin: (_mode: string, read: (reads: typeof transaction) => unknown) => read(transaction),
        close: async () => {},
      };
      return sql as unknown as SQL;
    };
    const report = await count(
      {
        ...{ before: COUNT_BEFORE, attached: [], now: [], saved: [], json: true },
        releaseAt: RELEASE,
        countedAt: "2026-12-28T12:00:00.000Z",
        after: { from: RELEASE, to: "2026-12-28T16:00:00.000Z" },
      },
      connect,
      noTranscripts,
      async () => {}
    );
    expect(report.after.comments).toBe(1);
  });

  test("find their events with a rest only after a read that found some", async () => {
    const slices = [[], [{ ...copy[0], post: COMMENT }], [], []];
    const steps: string[] = [];
    const connect = () => connectTo(slices.shift() ?? [], steps)();
    const pause = async () => {
      steps.push("pause");
    };
    await readEvents(connect, "2026-12-28T10:00:00.000Z", "2026-12-28T17:00:00.000Z", pause);
    const order = steps.filter((step) => step === "connect" || step === "pause");
    expect(order).toEqual(["connect", "connect", "pause", "connect", "connect"]);
  });
});

describe("the numbers from before the release", () => {
  const directories = temporaryDirectories("older-plugin-cases-before");
  const withoutMessageTables = () => {
    const transaction = {
      unsafe: async (query: string) => {
        const table = /\b(?:messages|message_deliveries)\b/.exec(query)?.[0];
        if (table !== undefined) throw new Error(`relation "${table}" does not exist`);
        return [{ records: "[]" }];
      },
    };
    const sql = {
      begin: (_mode: string, read: (reads: typeof transaction) => unknown) => read(transaction),
      close: async () => {},
    };
    return sql as unknown as SQL;
  };
  const countBeside = (before: string, releaseAt = RELEASE) =>
    count(
      {
        ...{ releaseAt, before, attached: [], now: [], saved: [], json: true },
        countedAt: "2026-12-29T01:00:00.000Z",
        after: { from: RELEASE, to: "2026-12-29T00:00:00.000Z" },
      },
      withoutMessageTables,
      noTranscripts
    );
  const saved = (text: string): string => {
    const file = join(directories(), "count.json");
    writeFileSync(file, text);
    return file;
  };

  test("are those of the file, on a database without message tables", async () => {
    const report = await countBeside(COUNT_BEFORE);
    const { before } = JSON.parse(readFileSync(COUNT_BEFORE, "utf8"));
    expect(JSON.parse(JSON.stringify(report.before))).toEqual(before);
    const printed = renderReport(report);
    expect(printed).toContain(
      "Before the release: 2026-12-25T00:00:00.000Z to 2026-12-26T00:00:00.000Z, 3 comments"
    );
    expect(printed).toContain("| Shown once | 0 / 2 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 2 |");
    expect(printed).toContain("Posts sent to a session: 0 / 1.");
  });

  test("are refused from a file that holds no count, and from a day after the release", async () => {
    await expect(countBeside(saved("[]"))).rejects.toThrow("no count");
    await expect(countBeside(COUNT_BEFORE, "2026-12-25T10:00:00.000Z")).rejects.toThrow(
      "not before the release"
    );
  });
});

test("the report gives each number after the release beside the one before it", () => {
  const pair: Judged = {
    commentId: COMMENT,
    sessionId: "s-one",
    program: "omp",
    list: "none",
    rulesLoadedSince: false,
    cards: 0,
    sentAt: SENT,
    outcome: "loss",
  };
  const leftOut = { ownComment: 0, pendingOrQueued: 0, btw: 0 };
  const day = { from: "2026-12-25T00:00:00.000Z", to: "2026-12-26T00:00:00.000Z" };
  const release = { from: RELEASE, to: "2026-12-29T00:00:00.000Z" };
  const expired: Judged = { ...pair, commentId: OTHER, outcome: "expired" };
  const noDirectPosts = {
    leftOut: { command: 0, withdrawn: 0, notSent: 0, btwAnswered: 0, btwNotAnswered: 0 },
    posts: [],
  };
  const report = renderReport({
    releaseAt: RELEASE,
    countedAt: "2026-12-29T01:00:00.000Z",
    listsReadAtCount: true,
    after: windowReport(release, { comments: 5, leftOut, pairs: [pair, expired] }, noDirectPosts),
    before: windowReport(
      day,
      {
        comments: 7,
        leftOut: { ...leftOut, ownComment: 3 },
        pairs: [pair, { ...pair, commentId: OTHER }],
      },
      noDirectPosts
    ),
  });
  expect(report).toContain(`After the release: ${release.from} to ${release.to}, 5 comments`);
  expect(report).toContain(`Before the release: ${day.from} to ${day.to}, 7 comments`);
  expect(report).toMatch(
    /\| Lost, .+ \| 1 \/ 2 \| 0 \/ 0 \| 0 \/ 0 \| 0 \/ 0 \| 0 \/ 0 \| 1 \/ 2 \|/
  );
  expect(report).toMatch(/\| Expired: .+ \| 1 \/ 0 \|/);
  expect(report).toContain("the session's own comment 0 / 3,");
  const [, atOnce = ""] = report.split("## Report at once");
  expect(atOnce).toContain(COMMENT);
  expect(atOnce).not.toContain(OTHER);
});

describe("the transcript store", () => {
  const directories = temporaryDirectories("older-plugin-cases-tq");
  restoreEnvironment(["PATH", DATABASE_VARIABLE]);

  test("is read without the database's URL in the environment of tq", async () => {
    const head = {
      id: "s-one",
      host: "host-a",
      cwd: "/work",
      format: "omp",
      parent: null,
      startedAt: null,
      endedAt: null,
      openCallAt: null,
    };
    const directory = directories();
    const command = join(directory, "tq");
    writeFileSync(
      command,
      `#!/bin/sh\ncat > /dev/null\n[ -z "\${${DATABASE_VARIABLE}+set}" ] || { echo "tq has the URL" >&2; exit 1; }\necho '${JSON.stringify(head)}'\n`
    );
    chmodSync(command, 0o755);
    process.env.PATH = `${directory}:${process.env.PATH}`;
    process.env[DATABASE_VARIABLE] = "postgres://example/db";
    expect(await transcriptStore().heads(["s-one"])).toEqual([head]);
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
    const day = [
      ...["--release-at", RELEASE, "--day", "2026-12-28"],
      ...["--sessions-attached", "attached.json", "--before", COUNT_BEFORE],
    ];
    expect(await refusal(day)).toContain(DATABASE_VARIABLE);
    expect(await refusal([...day, "postgres://example/db"])).toContain("postgres://example/db");
  });

  test("refuses a window after the release without the attached sessions", async () => {
    expect(await refusal(["--release-at", RELEASE, "--day", "2026-12-28"])).toContain(
      "--sessions-attached"
    );
  });

  test("names the file of the count before the release, where it lacks one or cannot count", async () => {
    const attached = ["--release-at", RELEASE, "--sessions-attached", "attached.json"];
    expect(await refusal([...attached, "--day", "2026-12-28"])).toContain("--before");
    expect(await refusal([...attached, "--day", "2026-12-25"])).toContain("--before");
  });
});
