import { expect, test } from "bun:test";
import { setImmediate } from "node:timers/promises";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { assistant, ids, materializedHistory, older, SESSION } from "../test/history-pages";
import { type AgentStreamEvent, AgentStreamPublisher } from "./agent-stream";
import { historyCursor } from "./agent-stream-history";
import type { AgentStreamToolDescriber } from "./agent-stream-tools";

const SUBJECT = agentStreamFramesSubject(SESSION);
const SECRET = new Uint8Array(32);
const TAIL = historyCursor(SECRET, undefined);
const NOW = 1_000;
const jsonBytes = (value: unknown): number => Buffer.byteLength(JSON.stringify(value));

type MessageFrame = Extract<AgentStreamFrame, { kind: "message" }>;

interface FixtureOptions {
  readonly journalOrder?: boolean;
  readonly transcript?: readonly unknown[];
  readonly hasEarlier?: boolean;
  readonly describeTools?: AgentStreamToolDescriber;
}

function fixture({
  journalOrder = true,
  transcript = [],
  hasEarlier = false,
  describeTools,
}: FixtureOptions = {}) {
  const published: AgentStreamFrame[] = [];
  const scheduled: Array<() => void> = [];
  let now = NOW;
  const stream = new AgentStreamPublisher({
    journalOrder,
    now: () => now,
    publish: (_subject, payload) => published.push(JSON.parse(payload) as AgentStreamFrame),
    schedule: (run) => scheduled.push(run),
    transcriptSources: () => ({ kind: "none" }),
    ...(describeTools === undefined ? {} : { describeTools }),
  });
  stream.attachHistory(
    SESSION,
    { read: () => materializedHistory(transcript) },
    () => hasEarlier,
    SECRET
  );
  stream.replaceConversation(SUBJECT, undefined, undefined, false);
  stream.noteViewer();
  return {
    advance: (ms: number) => {
      now += ms;
    },
    published,
    scheduled,
    stream,
  };
}

function message(frames: readonly AgentStreamFrame[], id: string): MessageFrame {
  const matching = frames.filter(
    (candidate) => candidate.kind === "message" && candidate.message.id === id
  );
  expect(matching, `frames for ${id}`).toHaveLength(1);
  const [frame] = matching;
  if (frame?.kind !== "message") {
    throw new Error(`Expected message ${id}. Found ${ids(frames).join(", ")}.`);
  }
  return frame;
}

function journal(stream: AgentStreamPublisher, raw: unknown, dispatchMessageId?: string): boolean {
  return stream.record(SUBJECT, raw, false, dispatchMessageId, "journal");
}

test("T2 sends the same bounded whole-part prefix live, in replay, and on both kinds of page", async () => {
  const wide = -2.2250738585072014e-308;
  const clearBytes = jsonBytes({
    kind: "conversation-cleared",
    seq: wide,
    v: AGENT_STREAM_PROTOCOL,
  });
  const frameLimit = AGENT_STREAM_LIMITS.historyBytes - 2 - clearBytes - 1;
  const parts = Array.from({ length: 41 }, (_, index) => ({
    text: Buffer.alloc(16_000, 0x61 + (index % 26)).toString(),
    type: "text" as const,
  }));
  const expectedParts = [
    ...parts.slice(0, 32),
    { type: "text", text: AGENT_STREAM_TRUNCATION_SUFFIX },
  ];
  const widest = {
    kind: "message",
    message: {
      at: wide,
      historyTie: Buffer.alloc(43, 0x41).toString(),
      id: "a10",
      parts: expectedParts,
      role: "assistant",
      streaming: false,
    },
    conversationSeq: wide,
    seq: wide,
    v: AGENT_STREAM_PROTOCOL,
  };
  expect(jsonBytes(widest)).toBeLessThanOrEqual(frameLimit);
  expect(jsonBytes(parts.slice(0, 33))).toBeGreaterThan(frameLimit);

  const reply = { content: parts, role: "assistant", timestamp: 10 };
  const { published, stream } = fixture();
  expect(stream.record(SUBJECT, reply, false)).toBe(true);
  const live = message(published, "a10");
  expect(jsonBytes(live)).toBeLessThanOrEqual(frameLimit);

  journal(stream, reply);
  const replay = message(stream.replay(SESSION).frames, "a10");
  const ringPage = message((await older(stream, TAIL)).frames, "a10");
  expect(ringPage.seq).toBe(replay.seq);

  const transcript = fixture({ hasEarlier: true, transcript: [reply] });
  const transcriptPage = message((await older(transcript.stream, TAIL)).frames, "a10");
  expect(transcriptPage.seq).toBe(1);
  const expected = JSON.stringify(expectedParts);
  for (const [path, frame] of [
    ["live", live],
    ["replay", replay],
    ["ring page", ringPage],
    ["transcript page", transcriptPage],
  ] as const) {
    expect(jsonBytes(frame), path).toBeLessThanOrEqual(frameLimit);
    expect(JSON.stringify(frame.message.parts), path).toBe(expected);
  }
});

interface Probe {
  readonly reference: WeakRef<object>;
  readonly reads: { count: number };
}

function countedMessage<M extends object>(facts: M, readContent: () => unknown) {
  const reads = { count: 0 };
  const host = {
    ...facts,
    get content() {
      reads.count += 1;
      return readContent();
    },
  };
  return { host, probe: { reads, reference: new WeakRef<object>(host) } };
}

function countedAssistant(timestamp: number, text: string) {
  return countedMessage({ role: "assistant", timestamp }, () => [{ text, type: "text" }]);
}

function clobberStack(depth: number): number {
  const slots = [depth, depth + 1, depth + 2, depth + 3];
  return depth === 0 ? 0 : (slots[depth % slots.length] ?? 0) + clobberStack(depth - 1);
}

async function collect(): Promise<void> {
  for (let attempt = 0; attempt < 3; attempt += 1) {
    await setImmediate();
    clobberStack(512);
    Bun.gc(true);
  }
}

interface LifetimeCase {
  readonly name: string;
  readonly ids: readonly string[];
  readonly journalOrder?: boolean;
  readonly apply: (stream: AgentStreamPublisher) => readonly Probe[] | Promise<readonly Probe[]>;
}

const lifetimeCases: readonly LifetimeCase[] = [
  {
    name: "path 3 message end",
    ids: ["a10"],
    apply(stream) {
      const { host, probe } = countedAssistant(10, "ended");
      stream.record(SUBJECT, host, true);
      stream.record(SUBJECT, host, false);
      return [probe];
    },
  },
  {
    name: "path 4 journal commit after message end",
    ids: ["a10"],
    apply(stream) {
      const live = countedAssistant(10, "live body");
      const written = countedAssistant(10, "journal copy");
      stream.record(SUBJECT, live.host, false);
      journal(stream, written.host);
      return [live.probe, written.probe];
    },
  },
  {
    name: "path 5 first journal commit",
    ids: ["a10"],
    apply(stream) {
      const { host, probe } = countedAssistant(10, "first commit");
      journal(stream, host);
      return [probe];
    },
  },
  {
    name: "path 6 journal commit during streaming",
    ids: ["a10"],
    apply(stream) {
      const live = countedAssistant(10, "unfinished");
      const written = countedAssistant(10, "committed");
      stream.record(SUBJECT, live.host, true);
      journal(stream, written.host);
      return [live.probe, written.probe];
    },
  },
  {
    name: "path 8 changed Dispatch id",
    ids: ["a10"],
    apply(stream) {
      const first = countedAssistant(10, "written body");
      const changed = countedAssistant(10, "replacement object");
      journal(stream, first.host, "first-id");
      expect(journal(stream, changed.host, "changed-id")).toBe(true);
      return [first.probe, changed.probe];
    },
  },
  {
    name: "path 9 explicit position",
    ids: ["a10"],
    apply(stream) {
      const { host, probe } = countedAssistant(10, "positioned");
      stream.record(SUBJECT, host, false, undefined, { at: 8 });
      return [probe];
    },
  },
  ...[true, false].map(
    (journalOrder): LifetimeCase => ({
      name: journalOrder
        ? "path 10 restore with journal order"
        : "path 11 restore without journal order",
      ids: ["a10", "a11"],
      journalOrder,
      apply(stream) {
        const prior = countedAssistant(10, "existing body");
        const copy = countedAssistant(10, "current transcript copy");
        const restored = countedAssistant(11, "new transcript row");
        stream.record(SUBJECT, prior.host, false);
        stream.restore([copy.host, restored.host]);
        return [prior.probe, copy.probe, restored.probe];
      },
    })
  ),
  {
    name: "path 12 async history restore",
    ids: ["a10"],
    async apply(stream) {
      const { host, probe } = countedAssistant(10, "materialized body");
      const found = await stream.restoreHistory(
        {
          messages: [{ role: "assistant", timestamp: 10 }],
          withMessageBodies: (use) => use(async () => host),
        },
        Number.POSITIVE_INFINITY,
        () => true
      );
      expect(found).toBe(true);
      return [probe];
    },
  },
  {
    name: "path 13 backfill",
    ids: ["e:backfilled"],
    apply(stream) {
      const event: AgentStreamEvent = {
        id: "backfilled",
        origin: "test",
        role: "event",
        timestamp: 10,
      };
      const { host, probe } = countedMessage(event, () => "backfilled event");
      stream.backfill(SUBJECT, [{ event: host, position: { at: 10 } }]);
      return [probe];
    },
  },
  {
    name: "path 15 supersede",
    ids: ["a11"],
    apply(stream) {
      const removed = countedAssistant(10, "superseded");
      const survivor = countedAssistant(11, "survives");
      journal(stream, removed.host);
      journal(stream, survivor.host);
      stream.supersede(SUBJECT, "m:a11", "m:a10");
      return [removed.probe, survivor.probe];
    },
  },
  {
    name: "finalization when another live row begins",
    ids: ["a10", "a11"],
    apply(stream) {
      const first = countedAssistant(10, "abandoned stream");
      stream.record(SUBJECT, first.host, true);
      stream.record(SUBJECT, assistant(11, "next stream"), true);
      return [first.probe];
    },
  },
];

test("T8 weak references distinguish a host held by the publisher from an unheld host", async () => {
  const { advance, stream } = fixture();
  const held = startAndUpdate(stream, advance);
  const unheld = countedAssistant(11, "never recorded").probe;
  await collect();
  expect(unheld.reference.deref()).toBeUndefined();
  expect(held.reference.deref()).toBeDefined();
  expect(message(stream.replay(SESSION).frames, "a10").message.streaming).toBe(true);
});

for (const lifetime of lifetimeCases) {
  test(`T8 ${lifetime.name} releases raw hosts and serves all views without rereading them`, async () => {
    const { published, stream } = fixture({ journalOrder: lifetime.journalOrder ?? true });
    const probes = await lifetime.apply(stream);
    const reads = probes.map((probe) => probe.reads.count);
    expect(reads.some((count) => count > 0)).toBe(true);
    await collect();
    for (const probe of probes) expect(probe.reference.deref()).toBeUndefined();

    expect(ids(stream.replay(SESSION).frames)).toEqual([...lifetime.ids]);
    expect(ids((await older(stream, TAIL)).frames)).toEqual([...lifetime.ids]);
    published.length = 0;
    stream.publishReplacement(SUBJECT);
    expect(ids(published)).toEqual([...lifetime.ids]);
    expect(probes.map((probe) => probe.reads.count)).toEqual(reads);
  });
}

function startAndUpdate(stream: AgentStreamPublisher, advance: (ms: number) => void): Probe {
  let text = "start A";
  const { host, probe } = countedMessage({ role: "assistant", timestamp: 10 }, () => [
    { text, type: "text" },
  ]);
  stream.record(SUBJECT, host, true);
  for (const update of ["update A", "last A"]) {
    text = update;
    advance(AGENT_STREAM_LIMITS.snapshotIntervalMs);
    stream.record(SUBJECT, host, true, undefined, "update");
  }
  return probe;
}

test("T18 a new streaming key finalizes the previous key and releases its host", async () => {
  const { advance, published, stream } = fixture();
  const first = startAndUpdate(stream, advance);
  expect(first.reads.count).toBeGreaterThan(0);
  expect(published.at(-1)).toMatchObject({
    message: {
      id: "a10",
      parts: [{ text: "last A", type: "text" }],
      streaming: true,
    },
  });
  stream.record(SUBJECT, assistant(11, "start B"), true);
  await collect();
  expect(first.reference.deref()).toBeUndefined();
  const finalizedReads = first.reads.count;

  const replay = stream.replay(SESSION).frames;
  expect(ids(replay)).toEqual(["a10", "a11"]);
  expect(message(replay, "a10").message).toMatchObject({
    parts: [{ text: "last A", type: "text" }],
    streaming: false,
  });
  expect(message(replay, "a11").message.streaming).toBe(true);
  expect(first.reads.count).toBe(finalizedReads);
});

test("T18 resetting the conversation releases the live host without another start", async () => {
  const { advance, stream } = fixture();
  const live = startAndUpdate(stream, advance);
  expect(message(stream.replay(SESSION).frames, "a10").message.streaming).toBe(true);
  const reads = live.reads.count;
  stream.resetConversation();
  await collect();

  expect(live.reference.deref()).toBeUndefined();
  expect(ids(stream.replay(SESSION).frames)).toEqual([]);
  expect(live.reads.count).toBe(reads);
});

test("T19 finds a quoted Unicode tool id without rereading either host", () => {
  const { published, scheduled, stream } = fixture({
    describeTools: { call: () => ({}), result: () => ({}) },
  });
  const id = 'call-"雪-🪶';
  const wanted = countedMessage({ role: "assistant", timestamp: 10 }, () => [
    { id, name: "read", type: "toolCall" },
  ]);
  const decoy = countedMessage({ role: "assistant", timestamp: 11 }, () => [
    { text: `"toolCallId":${JSON.stringify(id)}`, type: "text" },
    { id: `${id}-longer`, name: "read", type: "toolCall" },
  ]);
  stream.record(SUBJECT, wanted.host, false);
  stream.record(SUBJECT, decoy.host, false);
  expect(ids(published)).toEqual(["a10", "a11"]);
  expect(message(published, "a10").message.parts[0]).not.toHaveProperty("status");
  const reads = [wanted.probe.reads.count, decoy.probe.reads.count];
  expect(reads.every((count) => count > 0)).toBe(true);
  published.length = 0;

  stream.toolStarted(SUBJECT, id);
  expect(scheduled).toHaveLength(1);
  scheduled[0]?.();
  expect([wanted.probe.reads.count, decoy.probe.reads.count]).toEqual(reads);
  expect(ids(published)).toEqual(["a10"]);
  expect(message(published, "a10").message.parts).toEqual([
    {
      argsText: "",
      startedAt: NOW,
      status: "in_progress",
      toolCallId: id,
      toolName: "read",
      type: "tool-call",
    },
  ]);
  expect(message(stream.replay(SESSION).frames, "a11").message.parts[1]).not.toHaveProperty(
    "status"
  );
  expect([wanted.probe.reads.count, decoy.probe.reads.count]).toEqual(reads);
});

test("a cold tool part keeps no tool arguments after rendering even while the host owns the part", async () => {
  const { stream } = fixture({
    describeTools: { call: () => ({ kind: "execute" }), result: () => ({}) },
  });
  let reference: WeakRef<object> | undefined;
  const part = {
    type: "toolCall",
    id: "cold-arguments",
    name: "bash",
    get arguments() {
      const args = { command: "x".repeat(200_000) };
      reference = new WeakRef(args);
      return args;
    },
  };
  stream.record(SUBJECT, { role: "assistant", timestamp: 10, content: [part] }, false);
  expect(reference?.deref()).toBeDefined();
  await collect();
  expect(reference?.deref()).toBeUndefined();
  expect(part.id).toBe("cold-arguments");
  expect(ids(stream.replay(SESSION).frames)).toEqual(["a10"]);
});

test("T17 a skipped tool result ends its call without opening the result body", () => {
  const id = "skipped-result";
  const call = (timestamp: number) => ({
    role: "assistant",
    timestamp,
    content: [{ id, name: "read", type: "toolCall" }],
  });
  const result = countedMessage(
    { role: "toolResult", timestamp: 2, toolCallId: id, toolName: "read" },
    () => []
  );
  const rows = [
    result.host,
    ...Array.from({ length: 199 }, (_, index) => assistant(index + 3, "newer")),
    call(202),
  ];
  const { stream } = fixture({
    describeTools: { call: () => ({}), result: () => ({}) },
    transcript: rows,
  });
  stream.record(SUBJECT, call(1), false);
  stream.toolStarted(SUBJECT, id);
  expect(message(stream.replay(SESSION).frames, "a1").message.parts[0]).toHaveProperty(
    "status",
    "in_progress"
  );
  stream.commitBatch(
    SUBJECT,
    rows,
    () => undefined,
    (row) => ({ at: row.timestamp })
  );
  expect(result.probe.reads.count).toBe(0);
  const final = message(stream.replay(SESSION).frames, "a202").message.parts[0];
  expect(final).toMatchObject({ startedAt: NOW, toolCallId: id });
  expect(final).not.toHaveProperty("status");
});

test("T18 a throwing finalize releases the borrowed host and reports once", async () => {
  const failures: unknown[] = [];
  const stream = new AgentStreamPublisher({
    failed: (_error, kind) => failures.push(kind),
    now: () => NOW,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.noteViewer();
  let failing = false;
  const start = () => {
    const { host, probe } = countedMessage({ role: "assistant", timestamp: 10 }, () => {
      if (failing) throw new Error("unreadable final content");
      return [{ type: "text", text: "before finalize" }];
    });
    stream.record(SUBJECT, host, true);
    return probe;
  };
  const probe = start();
  expect(message(stream.replay(SESSION).frames, "a10").message.streaming).toBe(true);
  expect(probe.reference.deref()).toBeDefined();
  failing = true;
  stream.finishLive(SUBJECT);
  await collect();
  expect(failures).toEqual(["frame-size"]);
  expect(probe.reference.deref()).toBeUndefined();
  expect(ids(stream.replay(SESSION).frames)).toEqual([]);
});

test("exception 25: a streaming row that ends without its message end publishes one settled frame", () => {
  const { published, stream } = fixture();
  stream.record(SUBJECT, assistant(10, "still streaming"), true);
  const before = published.length;
  stream.finishLive(SUBJECT);
  const settled = published.slice(before).filter((frame) => frame.kind === "message");
  expect(settled.map((frame) => frame.kind === "message" && frame.message.streaming)).toEqual([
    false,
  ]);
  expect(message(stream.replay(SESSION).frames, "a10").message.streaming).toBe(false);
});

test.each([
  [false, "is drawn again from the report, as main draws it"],
  [true, "stays as the journal committed it"],
] as const)(
  "a live tool result whose row restoreHistory already read, with journal order %p, %s",
  async (journalOrder) => {
    const result = (output: string) => ({
      content: [{ text: output, type: "text" }],
      isError: false,
      role: "toolResult",
      timestamp: 10,
      toolCallId: "call-1",
      toolName: "bash",
    });
    const transcript = [result("read from the file")];
    const { published, stream } = fixture({ journalOrder, transcript });
    const restored = await stream.restoreHistory(
      materializedHistory(transcript),
      Number.POSITIVE_INFINITY,
      () => true
    );
    expect(restored).toBe(true);
    published.length = 0;
    const drawn = stream.record(SUBJECT, result("reported live"), false);
    const outputs = published.flatMap((frame) =>
      frame.kind === "tool-result" && frame.result.toolCallId === "call-1"
        ? [frame.result.output]
        : []
    );
    expect(drawn).toBe(!journalOrder);
    expect(outputs).toEqual(journalOrder ? [] : ["reported live"]);
  }
);
