import { expect, test } from "bun:test";
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFailure,
  type AgentStreamFrame,
} from "@legion/contracts";
import { materializedHistory } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";
import { historyCursor } from "./agent-stream-history";
import type { AgentStreamToolDescriber } from "./agent-stream-tools";

const SESSION = "session";
const SUBJECT = "agentstream.session.frames";
const { historyBytes, historyMessages, partChars } = AGENT_STREAM_LIMITS;
const encoder = new TextEncoder();
const bytesOf = (value: unknown) => encoder.encode(JSON.stringify(value)).length;

function failureOf(reply: unknown): AgentStreamFailure | undefined {
  const { errorMessage, stopReason } = reply as Record<string, unknown>;
  if (stopReason !== "error") return undefined;
  return typeof errorMessage === "string" && errorMessage !== ""
    ? { title: "Reply failed", words: errorMessage }
    : { title: "Reply failed" };
}

const describeTools: AgentStreamToolDescriber = {
  call: ({ arguments: given }) => ({
    kind: "execute",
    view: {
      command:
        typeof given === "object" && given !== null && "command" in given
          ? String(given.command)
          : "",
      kind: "execute",
    },
  }),
  result: () => ({}),
};

function harness(
  describeFailure?: (reply: unknown) => AgentStreamFailure | undefined,
  transcript?: readonly unknown[]
) {
  const published: AgentStreamFrame[] = [];
  const stream = new AgentStreamPublisher({
    describeTools,
    now: () => 1_000,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
    transcriptSources: () => ({ kind: "none" }),
    ...(describeFailure !== undefined && { describeFailure }),
  });
  stream.noteViewer();
  const secret = new Uint8Array(32);
  stream.attachHistory(
    SESSION,
    { read: () => (transcript === undefined ? undefined : materializedHistory(transcript)) },
    () => false,
    secret
  );
  return { published, secret, stream };
}

const messageFrames = (frames: readonly AgentStreamFrame[]) =>
  frames.filter((frame) => frame.kind === "message");

const failures = (frames: readonly AgentStreamFrame[]) =>
  frames.flatMap((frame) =>
    frame.kind === "message" && frame.message.failure !== undefined
      ? [[frame.message.id, frame.message.failure]]
      : []
  );

const reply = (timestamp: number, text: string, ending: Record<string, unknown> = {}) => ({
  content: [{ text, type: "text" }],
  role: "assistant",
  stopReason: "stop",
  timestamp,
  ...ending,
});

test("a reply its runtime says failed carries the failure in its own row live, in a replay and on an earlier page, and no other row is asked", async () => {
  const asked: unknown[] = [];
  const { published, secret, stream } = harness((raw) => {
    asked.push(typeof raw === "object" && raw !== null && "role" in raw ? raw.role : raw);
    return failureOf(raw);
  });
  stream.record(SUBJECT, { content: "Summarize the log.", role: "user", timestamp: 10 }, false);
  stream.record(SUBJECT, reply(20, "Reading it.", { stopReason: "toolUse" }), false);
  stream.record(
    SUBJECT,
    {
      content: [{ text: "a.log", type: "text" }],
      isError: false,
      role: "toolResult",
      timestamp: 30,
      toolCallId: "call-1",
      toolName: "read",
    },
    false
  );
  stream.record(
    SUBJECT,
    reply(40, "", { errorMessage: "429 Too Many Requests", stopReason: "error" }),
    false
  );
  stream.record(
    SUBJECT,
    { content: [], role: "assistant", stopReason: "error", timestamp: 50 },
    false
  );
  const expected = [
    ["a40", { title: "Reply failed", words: "429 Too Many Requests" }],
    ["a50", { title: "Reply failed" }],
  ];
  expect(failures(published)).toEqual(expected);
  expect(failures(stream.replay(SESSION).frames)).toEqual(expected);
  const page = await stream.history(SESSION, historyCursor(secret, undefined));
  expect(failures(page?.frames ?? [])).toEqual(expected);
  expect(asked.length).toBeGreaterThan(0);
  expect(new Set(asked)).toEqual(new Set(["assistant"]));
});

test("a describer that throws or gives a failure the contract refuses costs the reply that failure and nothing else", async () => {
  const read = async (describeFailure?: (reply: unknown) => AgentStreamFailure | undefined) => {
    const { published, secret, stream } = harness(describeFailure);
    stream.record(SUBJECT, reply(20, "Partial words.", { stopReason: "error" }), false);
    const page = await stream.history(SESSION, historyCursor(secret, undefined));
    return { live: published, page: page?.frames, replay: stream.replay(SESSION).frames };
  };
  const plain = JSON.stringify(await read());
  expect(
    JSON.stringify(
      await read(() => {
        throw new Error("the describer broke");
      })
    )
  ).toBe(plain);
  expect(JSON.stringify(await read(() => ({ title: 7 }) as unknown as AgentStreamFailure))).toBe(
    plain
  );
  const overlong = await read(() => ({ title: "Reply failed", words: "w".repeat(partChars * 2) }));
  expect(
    [overlong.live, overlong.replay, overlong.page].map((frames) => failures(frames ?? []))
  ).toEqual([
    [["a20", { title: "Reply failed" }]],
    [["a20", { title: "Reply failed" }]],
    [["a20", { title: "Reply failed" }]],
  ]);
});

test("a reply that leaves no room for its failure keeps its whole row and loses only the failure, live, in a replay and on an earlier page", async () => {
  const content = (total: number) =>
    Array.from({ length: Math.ceil(total / partChars) }, (_, index) => ({
      text: "x".repeat(Math.min(partChars, total - index * partChars)),
      type: "text" as const,
    }));
  const read = async (total: number, stopReason: string) => {
    const { published, secret, stream } = harness(failureOf);
    stream.record(
      SUBJECT,
      {
        content: content(total),
        errorMessage: "429 Too Many Requests",
        role: "assistant",
        stopReason,
        timestamp: 50,
      },
      false
    );
    const page = await stream.history(SESSION, historyCursor(secret, undefined));
    return [
      messageFrames(published),
      messageFrames(stream.replay(SESSION).frames),
      messageFrames(page?.frames ?? []),
    ];
  };
  const estimate = 32 * partChars + 7_000;
  const [, [measured]] = await read(estimate, "stop");
  const total = estimate + historyBytes - 2 - 20 - bytesOf(measured);
  const answers = await read(total, "error");
  expect(JSON.stringify(answers)).toBe(JSON.stringify(await read(total, "stop")));
  for (const frames of answers) {
    expect(frames).toHaveLength(1);
    const [frame] = frames;
    expect(frame?.kind === "message" && frame.message.parts).toEqual(content(total));
  }
  expect(bytesOf(answers[1]?.[0])).toBe(historyBytes - 2 - 20);
  const roomy = await read(total - 200, "error");
  expect(roomy.map(failures)).toEqual(
    Array.from({ length: 3 }, () => [
      ["a50", { title: "Reply failed", words: "429 Too Many Requests" }],
    ])
  );
});

function seeded(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

test("a live row that fits only without its failure is published without it, its time included in the count", () => {
  const live = (total: number, stopReason: string) => {
    const { published, stream } = harness(failureOf);
    const content = Array.from({ length: Math.ceil(total / partChars) }, (_, index) => ({
      text: "x".repeat(Math.min(partChars, total - index * partChars)),
      type: "text",
    }));
    const errorMessage = "502 Bad Gateway";
    stream.record(SUBJECT, reply(50, "", { content, errorMessage, stopReason }), false);
    const [frame] = messageFrames(published);
    if (frame === undefined) throw new Error("the reply was not published");
    return frame;
  };
  const start = 522_000;
  const total = start + historyBytes - 2 - bytesOf(live(start, "error"));
  expect(bytesOf(live(total, "error"))).toBe(historyBytes - 2);
  expect(failures([live(total, "error")])).toHaveLength(1);
  const over = live(total + 1, "error");
  expect(failures([over])).toEqual([]);
  expect(bytesOf(over)).toBe(bytesOf(live(total + 1, "stop")));
});

const LETTERS = ["a", "é", "界", "😀", '"', "\n"] as const;

interface Session {
  readonly failing: readonly unknown[];
  readonly plain: readonly unknown[];
  readonly counted: readonly unknown[];
  readonly failed: ReadonlySet<string>;
}

function randomSession(seed: number): Session {
  const next = seeded(seed);
  const pick = (count: number) => Math.floor(next() * count);
  const words = (length: number) => {
    const letter = LETTERS[pick(LETTERS.length)] ?? "a";
    return `${pick(1_000)}:${letter.repeat(Math.ceil(length / letter.length))}`;
  };
  const small = next() < 0.5;
  const sized = () => {
    const roll = next();
    if (small) return roll < 0.95 ? pick(150) : pick(1_500);
    if (roll < 0.7) return pick(3_000);
    if (roll < 0.97) return pick(12_000);
    return partChars - 10;
  };
  const failing: unknown[] = [];
  const plain: unknown[] = [];
  const counted: unknown[] = [];
  const failed = new Set<string>();
  const rows = 150 + pick(450);
  for (let index = 0; index < rows; index += 1) {
    const timestamp = 10_000 + index * 10;
    if (next() < 0.2) {
      const asked = { content: words(sized()), role: "user", timestamp };
      failing.push(asked);
      plain.push(asked);
      counted.push(asked);
      continue;
    }
    const content: Record<string, unknown>[] = [];
    if (next() < 0.9) content.push({ text: words(sized()), type: "text" });
    if (!small && next() < 0.02) {
      for (let part = 0; part < 12; part += 1) {
        content.push({ text: "界".repeat(partChars), type: "text" });
      }
    }
    const calls = next() < 0.3 ? 1 + pick(4) : 0;
    for (let call = 0; call < calls; call += 1) {
      content.push({
        arguments: { command: words(pick(small ? 200 : 2_000)) },
        id: `call-${seed}-${index}-${call}`,
        name: "bash",
        type: "toolCall",
      });
    }
    const answered = { content, role: "assistant", stopReason: "stop", timestamp };
    plain.push(answered);
    if (next() >= 0.35) {
      failing.push(answered);
      counted.push(answered);
      continue;
    }
    const errorMessage = next() < 0.1 ? "" : words(pick(12_000));
    failed.add(`a${timestamp}`);
    failing.push({ ...answered, errorMessage, stopReason: "error" });
    counted.push({
      ...answered,
      content: [{ thinking: errorMessage || "Reply failed", type: "thinking" }, ...content],
    });
  }
  return { counted, failed, failing, plain };
}

interface Answer {
  readonly earlier: unknown;
  readonly frames: readonly AgentStreamFrame[];
}

async function answersOf(rows: readonly unknown[]): Promise<Answer[]> {
  const { published, stream } = harness(failureOf, rows);
  for (const row of rows) stream.record(SUBJECT, row, false);
  const replay = stream.replay(SESSION);
  const answers: Answer[] = [
    { earlier: null, frames: published },
    { earlier: replay.earlier ?? null, frames: replay.frames },
  ];
  for (let cursor = replay.earlier; typeof cursor === "string"; ) {
    const page = await stream.history(SESSION, cursor);
    if (page === undefined || answers.length > 40) throw new Error(`No page answered ${cursor}`);
    answers.push({ earlier: page.earlier ?? null, frames: page.frames });
    cursor = page.earlier;
  }
  return answers;
}

function withoutFailures(answers: readonly Answer[], reasoning = false): string[] {
  return answers.map(({ earlier, frames }) =>
    JSON.stringify({
      earlier,
      frames: frames.map((frame) => {
        if (frame.kind !== "message") return { ...frame, seq: 0 };
        const { failure: _failure, ...message } = frame.message;
        const parts = reasoning
          ? message.parts.filter((part) => part.type !== "reasoning")
          : message.parts;
        return { ...frame, message: { ...message, parts }, seq: 0 };
      }),
    })
  );
}

function firstDifference(left: readonly string[], right: readonly string[]): string | undefined {
  if (left.length !== right.length) return `${left.length} answers against ${right.length}`;
  const at = left.findIndex((answer, index) => answer !== right[index]);
  return at === -1 ? undefined : `answer ${at} differs`;
}

test("over random sessions near the byte and row limits, failures move, cut or drop no row: every answer holds the frames and borders of the same session without them", async () => {
  const seen = { byteCuts: 0, caught: 0, leftOut: 0, rowCuts: 0, shown: 0 };
  for (let seed = 1; seed <= 12; seed += 1) {
    const session = randomSession(seed);
    expect(session.failed.size).toBeGreaterThan(0);
    const failing = await answersOf(session.failing);
    const plain = withoutFailures(await answersOf(session.plain));
    expect({ difference: firstDifference(withoutFailures(failing), plain), seed }).toEqual({
      difference: undefined,
      seed,
    });
    for (const [index, { earlier, frames }] of failing.entries()) {
      seen.shown += failures(frames).length;
      if (index > 0) {
        seen.leftOut += messageFrames(frames).filter(
          (frame) =>
            frame.kind === "message" &&
            frame.message.failure === undefined &&
            session.failed.has(frame.message.id)
        ).length;
      }
      if (earlier !== null && bytesOf(frames) > historyBytes - partChars) seen.byteCuts += 1;
      if (earlier !== null && frames.length === historyMessages) seen.rowCuts += 1;
    }
    const counted = withoutFailures(await answersOf(session.counted), true);
    if (firstDifference(counted, plain) !== undefined) seen.caught += 1;
  }
  expect(Object.entries(seen).filter(([, count]) => count === 0)).toEqual([]);
});
