import { expect, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_REPLAY_WAIT_MS,
  AGENT_STREAM_REPLY_MAX_BYTES,
  type AgentStreamFrame,
  type AgentStreamReplay,
  agentStreamFramesSubject,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import { assistant, ids, materializedHistory, SESSION } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";
import { AgentStreamChildren } from "./agent-stream-children";
import { historyCursor, readHistoryCursor, sealAgentStreamReply } from "./agent-stream-history";

const LIMIT = AGENT_STREAM_REPLY_MAX_BYTES;
const SECRET = new Uint8Array(32);
const SUBJECT = agentStreamFramesSubject(SESSION);
const TAIL = historyCursor(SECRET, undefined);

type History = Pick<AgentStreamPublisher, "history">;

async function historyWire(
  history: History,
  session: string,
  before: string
): Promise<string | undefined> {
  const method = Reflect.get(history, "historyReply");
  if (typeof method === "function") return Reflect.apply(method, history, [session, before]);
  return JSON.stringify(await history.history(session, before));
}

function fixture(replyBytes = LIMIT) {
  let metadata: TranscriptSources = { kind: "none" };
  const failures: string[] = [];
  const clock = { at: 0 };
  const stream = new AgentStreamPublisher({
    monotonic: () => clock.at,
    now: () => 1_000,
    publish: () => undefined,
    replyBytes,
    transcriptSources: () => metadata,
    failed: (_, reason) => failures.push(reason),
  });
  const setMetadata = (chars: number) => {
    metadata = { kind: "sessions", sessions: [`雪${"x".repeat(chars)}`] };
  };
  return { clock, stream, failures, setMetadata, sources: () => metadata };
}

function required(wire: string | undefined): string {
  if (wire === undefined) throw new Error("Missing wire reply");
  return wire;
}

test.each(["ring", "transcript"] as const)(
  "T3 seals the complete %s page at exactly one MiB",
  async (source) => {
    const { stream, failures, setMetadata, sources } = fixture();
    const rows = [assistant(1, "older"), assistant(2, "newer")];
    stream.attachHistory(
      SESSION,
      {
        read: () => ({ ...materializedHistory(rows), transcriptSources: sources }),
      },
      () => source === "transcript",
      SECRET
    );
    stream.noteViewer();
    if (source === "ring") for (const row of rows) stream.record(SUBJECT, row, false);
    setMetadata(0);
    const minimal = required(await historyWire(stream, SESSION, TAIL));
    const room = LIMIT - Buffer.byteLength(minimal);
    setMetadata(room);
    const exact = required(await historyWire(stream, SESSION, TAIL));
    expect(Buffer.byteLength(exact)).toBe(LIMIT);
    expect(ids(JSON.parse(exact).frames)).toEqual(["a1", "a2"]);
    setMetadata(room + 1);
    const trimmed = required(await historyWire(stream, SESSION, TAIL));
    expect(Buffer.byteLength(trimmed)).toBeLessThanOrEqual(LIMIT);
    expect(ids(JSON.parse(trimmed).frames)).toEqual(["a2"]);
    expect(readHistoryCursor(SECRET, JSON.parse(trimmed).earlier)).toMatchObject({ at: 2 });
    expect(failures).toEqual([]);
  }
);

test("T3 a probe with oversize metadata reports unknown transcript sources", async () => {
  const { stream, failures, setMetadata } = fixture();
  stream.attachHistory(SESSION, { read: () => materializedHistory([]) }, () => false, SECRET);
  stream.noteViewer();
  setMetadata(LIMIT);
  const wire = required(await historyWire(stream, SESSION, AGENT_STREAM_HISTORY_PROBE));
  expect(Buffer.byteLength(wire)).toBeLessThanOrEqual(LIMIT);
  expect(JSON.parse(wire).transcriptSources).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
  expect(failures).toEqual([]);
});

test("T3 a replay bigger than one MiB even without source metadata reports an envelope failure", async () => {
  const { stream, failures } = fixture();
  const reply = await stream.requestReplay("x".repeat(LIMIT));
  expect(reply).toBeUndefined();
  expect(failures).toEqual(["reply-envelope"]);
});

test("T3 a child page retains its cursor prefix after the whole-reply trim", async () => {
  let metadata: TranscriptSources = { kind: "none" };
  const rows = [assistant(1, "older"), assistant(2, "newer")];
  const children = new AgentStreamChildren();
  const before = children.cursor("child", {
    read: () => ({ ...materializedHistory<unknown>(rows), transcriptSources: () => metadata }),
  });
  try {
    metadata = { kind: "sessions", sessions: ["雪"] };
    const minimal = required(await historyWire(children, SESSION, before));
    metadata = {
      kind: "sessions",
      sessions: [`雪${"x".repeat(LIMIT - Buffer.byteLength(minimal) + 1)}`],
    };
    const wire = required(await historyWire(children, SESSION, before));
    expect(Buffer.byteLength(wire)).toBeLessThanOrEqual(LIMIT);
    const { frames, earlier } = JSON.parse(wire);
    expect(ids(frames)).toEqual(["a2"]);
    expect(earlier.startsWith(`${before}.`)).toBe(true);
  } finally {
    children.clear();
  }
});

test("T3 reduces source metadata before throwing away the only pageable row", async () => {
  const { stream, setMetadata } = fixture();
  stream.attachHistory(SESSION, { read: () => materializedHistory([]) }, () => false, SECRET);
  stream.noteViewer();
  stream.record(SUBJECT, assistant(1, "the only row on the page"), false);
  setMetadata(LIMIT);
  const reply = JSON.parse(required(await historyWire(stream, SESSION, TAIL)));
  expect(ids(reply.frames)).toEqual(["a1"]);
  expect(reply.earlier).not.toBe(TAIL);
  expect(reply.transcriptSources).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

test("T3 refuses a nonempty page when the one remaining row cannot advance the cursor within the limit", async () => {
  const { stream, failures, setMetadata } = fixture(130);
  stream.attachHistory(SESSION, { read: () => materializedHistory([]) }, () => false, SECRET);
  stream.noteViewer();
  stream.record(SUBJECT, assistant(1, "a page of bounded rows"), false);
  setMetadata(90);
  expect(await stream.historyReply(SESSION, TAIL)).toBeUndefined();
  expect(failures).toEqual(["reply-envelope"]);
});

test("T3 reads oversize source metadata once however many rows the seal trims", async () => {
  let reads = 0;
  const statement = "x".repeat(LIMIT);
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({
      kind: "sessions",
      get sessions() {
        reads += 1;
        return [statement];
      },
    }),
  });
  stream.noteViewer();
  for (let at = 1; at <= 200; at += 1) {
    stream.record(SUBJECT, assistant(at, "short"), false, undefined, "journal");
  }
  expect(stream.replay(SESSION).frames).toHaveLength(200);
  reads = 0;
  const reply = JSON.parse(required(await stream.requestReplay(SESSION)));
  expect(ids(reply.frames)).toEqual(["a200"]);
  expect(reply.transcriptSources).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
  expect(reads).toBe(1);
});

test("T3 serializes each frame of a trimmed reply at most twice: to measure it and to send it", () => {
  const serialized = new Map<number, number>();
  const frames = Array.from(
    { length: 200 },
    (_, index) =>
      ({
        kind: "message",
        seq: index + 1,
        v: AGENT_STREAM_PROTOCOL,
        get message() {
          serialized.set(index, (serialized.get(index) ?? 0) + 1);
          return { at: index, id: `a${index}`, parts: [], role: "assistant", streaming: false };
        },
      }) as unknown as AgentStreamFrame
  );
  const answer: AgentStreamReplay = {
    frames,
    seq: 200,
    session_id: SESSION,
    transcriptSources: { kind: "none" },
    v: AGENT_STREAM_PROTOCOL,
  };
  let dropped = 0;
  const limit = 1_000;
  const json = sealAgentStreamReply(
    answer,
    () =>
      dropped + 1 < frames.length ? { ...answer, frames: frames.slice(++dropped) } : undefined,
    limit
  );
  expect(Buffer.byteLength(required(json))).toBeLessThanOrEqual(limit);
  expect(dropped).toBeGreaterThan(150);
  expect(Math.max(...serialized.values())).toBeLessThanOrEqual(2);
});

test("T3 seals a full image piece at exactly one MiB, then reduces its sources, then refuses it", async () => {
  const data = Buffer.alloc(AGENT_STREAM_LIMITS.historyBytes, 1).toString("base64");
  const pictured = (replyBytes = LIMIT) => {
    const made = fixture(replyBytes);
    made.stream.attachHistory(
      SESSION,
      { read: () => materializedHistory([]) },
      () => false,
      SECRET
    );
    made.stream.noteViewer();
    made.stream.record(
      SUBJECT,
      {
        content: [{ text: "Generated a picture", type: "text" }],
        details: { images: [{ data, mimeType: "image/png" }] },
        isError: false,
        role: "toolResult",
        timestamp: 1,
        toolCallId: "picture",
        toolName: "generate_image",
      },
      false
    );
    const frame = made.stream.replay(SESSION).frames.find((frame) => frame.kind === "tool-result");
    const cursor = frame?.kind === "tool-result" ? frame.result.images?.[0]?.cursor : undefined;
    if (cursor === undefined) throw new Error("Replay has no picture cursor");
    return { ...made, cursor };
  };
  const { stream, failures, setMetadata, sources, cursor } = pictured();
  setMetadata(0);
  const minimal = JSON.parse(required(await stream.historyReply(SESSION, cursor)));
  expect(minimal.image.next).toEqual(expect.any(String));
  expect(data.startsWith(minimal.image.data)).toBe(true);
  const room = LIMIT - Buffer.byteLength(JSON.stringify(minimal));
  setMetadata(room);
  const exact = required(await stream.historyReply(SESSION, cursor));
  expect(Buffer.byteLength(exact)).toBe(LIMIT);
  expect(JSON.parse(exact)).toEqual({ ...minimal, transcriptSources: sources() });
  setMetadata(room + 1);
  const reduced = required(await stream.historyReply(SESSION, cursor));
  expect(Buffer.byteLength(reduced)).toBeLessThanOrEqual(LIMIT);
  expect(JSON.parse(reduced)).toEqual({
    ...minimal,
    transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
  });
  expect(failures).toEqual([]);
  const fits = Buffer.byteLength(
    JSON.stringify({ ...minimal, transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES })
  );
  for (const [replyBytes, sealed] of [
    [fits, true],
    [fits - 1, false],
  ] as const) {
    const tight = pictured(replyBytes);
    tight.setMetadata(LIMIT);
    const wire = await tight.stream.historyReply(SESSION, tight.cursor);
    expect(wire === undefined ? undefined : Buffer.byteLength(wire)).toBe(
      sealed ? replyBytes : undefined
    );
    expect(tight.failures).toEqual(sealed ? [] : ["reply-envelope"]);
  }
});

test.each(["deadline", "backlog"] as const)(
  "T3 seals the empty replay a pending request gets on its %s at exactly one MiB, then reduces its sources, then refuses it",
  async (arm) => {
    const pending = async (made: ReturnType<typeof fixture>) => {
      const { promise: ready, resolve: release } = Promise.withResolvers<void>();
      made.stream.trackReady(ready);
      const held =
        arm === "backlog"
          ? Array.from({ length: 8 }, () => made.stream.requestReplay(SESSION))
          : [];
      const reply = made.stream.requestReplay(SESSION);
      expect(typeof reply === "string" || reply === undefined).toBe(arm === "backlog");
      made.clock.at += AGENT_STREAM_REPLAY_WAIT_MS;
      release();
      await Promise.all(held);
      return await reply;
    };
    const made = fixture();
    made.setMetadata(0);
    const minimal = JSON.parse(required(await pending(made)));
    expect(minimal).toEqual({
      frames: [],
      session_id: SESSION,
      transcriptSources: made.sources(),
      v: AGENT_STREAM_PROTOCOL,
    });
    const room = LIMIT - Buffer.byteLength(JSON.stringify(minimal));
    made.setMetadata(room);
    const exact = required(await pending(made));
    expect(Buffer.byteLength(exact)).toBe(LIMIT);
    expect(JSON.parse(exact)).toEqual({ ...minimal, transcriptSources: made.sources() });
    made.setMetadata(room + 1);
    const reduced = required(await pending(made));
    expect(Buffer.byteLength(reduced)).toBeLessThanOrEqual(LIMIT);
    expect(JSON.parse(reduced)).toEqual({
      ...minimal,
      transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
    });
    expect(made.failures).toEqual([]);
    const fits = Buffer.byteLength(
      JSON.stringify({ ...minimal, transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES })
    );
    for (const [replyBytes, sealed] of [
      [fits, true],
      [fits - 1, false],
    ] as const) {
      const tight = fixture(replyBytes);
      tight.setMetadata(LIMIT);
      const wire = await pending(tight);
      expect(wire === undefined ? undefined : Buffer.byteLength(wire)).toBe(
        sealed ? replyBytes : undefined
      );
      expect(tight.failures.filter((reason) => reason === "reply-envelope")).toEqual(
        sealed ? [] : arm === "backlog" ? Array(9).fill("reply-envelope") : ["reply-envelope"]
      );
    }
  }
);
