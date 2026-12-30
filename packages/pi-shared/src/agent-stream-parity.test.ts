import { test } from "bun:test";
import { deepStrictEqual, ok, strictEqual } from "node:assert/strict";

import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPart,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { type AgentStreamEvent, AgentStreamPublisher } from "./agent-stream";
import { historyCursor } from "./agent-stream-history";
import type { AgentStreamToolDescriber } from "./agent-stream-tools";

const SESSION = "parity";
const SUBJECT = agentStreamFramesSubject(SESSION);
const SECRET = Buffer.alloc(32, 0x2a);
const PREFIX = "";
const TAIL = historyCursor(SECRET, undefined);
const DISPATCH_ID = "44444444-4444-4444-8444-444444444444";
const GOLDEN = new URL("./agent-stream-parity.golden.jsonl", import.meta.url);
const { historyBytes, partChars, snapshotIntervalMs, toolChars } = AGENT_STREAM_LIMITS;
const WIDE = -2.2250738585072014e-308;
const CLEARED_MAX = Buffer.byteLength(
  JSON.stringify({ kind: "conversation-cleared", seq: WIDE, v: AGENT_STREAM_PROTOCOL })
);
const FRAME_LIMIT = historyBytes - 2 - (CLEARED_MAX + 1);
const PUBLISH_STAMP_ROOM = 40;

interface TraceEntry {
  readonly label: string;
  readonly kind: "publish" | "reply";
  readonly subject?: string;
  readonly bytes: number;
  readonly payload: string;
}

const describeTools: AgentStreamToolDescriber = {
  call: ({ id }) => ({
    kind: "execute",
    ...(id === "call-2" && { status: "pending" }),
    view: { command: `inspect ${id}`, cwd: "/example", kind: "execute" },
  }),
  started: (id) => (id === "call-3" ? 1_020 : undefined),
  result: ({ isError }) => ({
    endedAt: isError ? 1_170 : 1_160,
    status: isError ? "failed" : "completed",
    view: { exitCode: isError ? 1 : 0, kind: "execute" },
  }),
};

function harness(
  trace: TraceEntry[],
  scenario: string,
  messages: readonly unknown[] = [],
  hasEarlier = false,
  dispatchMessageIdOf?: (message: unknown) => string | undefined
) {
  let now = 1_000;
  let publishing: { label: string; count: number } | undefined;
  const callbacks: { at: number; run: () => void }[] = [];
  const capture = (label: string, kind: TraceEntry["kind"], payload: string, subject?: string) => {
    trace.push({
      label: `${scenario}/${label}`,
      kind,
      subject,
      bytes: Buffer.byteLength(payload),
      payload,
    });
  };
  const publisher = new AgentStreamPublisher({
    describeTools,
    failed: (error, work) => {
      throw new Error(`${scenario}/${publishing?.label ?? work}: ${work} failed`, { cause: error });
    },
    journalOrder: true,
    now: () => now,
    publish: (subject, payload) => {
      ok(publishing, `${scenario}: published outside an active operation`);
      publishing.count += 1;
      capture(`${publishing.label}/${publishing.count}`, "publish", payload, subject);
    },
    schedule: (run, delay) => callbacks.push({ at: now + delay, run }),
    transcriptSources: () => ({ kind: "none" }),
  });
  publisher.attachHistory(
    SESSION,
    {
      read: () => ({
        ...(dispatchMessageIdOf === undefined ? {} : { dispatchMessageIdOf }),
        messages,
        withMessageBodies: (use) => use(async (message) => message),
      }),
    },
    () => hasEarlier,
    SECRET,
    PREFIX
  );
  publisher.noteViewer();

  return {
    publisher,
    step(label: string, expected: number, run: () => void) {
      const operation = { label, count: 0 };
      publishing = operation;
      try {
        run();
        strictEqual(operation.count, expected, `${scenario}/${label}: published payload count`);
      } finally {
        publishing = undefined;
      }
    },
    advance(ms: number) {
      now += ms;
    },
    flushStart() {
      strictEqual(callbacks.length, 1, `${scenario}: queued tool-start callbacks`);
      const callback = callbacks.shift();
      ok(callback);
      now = callback.at;
      callback.run();
    },
    replay(label: string) {
      const method = Reflect.get(publisher, "requestReplay");
      const wire: unknown =
        typeof method === "function" ? Reflect.apply(method, publisher, [SESSION]) : undefined;
      const reply =
        typeof wire === "string"
          ? (JSON.parse(wire) as ReturnType<typeof publisher.replay>)
          : publisher.replay(SESSION);
      capture(label, "reply", typeof wire === "string" ? wire : JSON.stringify(reply));
      return reply;
    },
    async page(label: string, before: string): Promise<AgentStreamHistoryPage> {
      const method = Reflect.get(publisher, "historyReply");
      const wire: unknown =
        typeof method === "function"
          ? await Reflect.apply(method, publisher, [SESSION, before])
          : undefined;
      const reply =
        typeof wire === "string"
          ? (JSON.parse(wire) as AgentStreamHistoryPage)
          : await publisher.history(SESSION, before);
      ok(reply, `${scenario}/${label}: expected a history reply`);
      capture(label, "reply", typeof wire === "string" ? wire : JSON.stringify(reply));
      return reply;
    },
  };
}

function text(value: string) {
  return { text: value, type: "text" } as const;
}

function assistant(timestamp: number, streamId: string, content: readonly unknown[]) {
  return { content, role: "assistant", streamId, timestamp } as const;
}

function user(timestamp: number, streamId: string, content: string) {
  return { content, role: "user", streamId, timestamp } as const;
}

function picture(fill: number) {
  return {
    data: Buffer.alloc(64 + fill, fill).toString("base64"),
    mimeType: "image/png",
    type: "image",
  } as const;
}

function card(timestamp: number, dispatch: boolean) {
  const eventId = dispatch ? "dispatch-card" : "peer-card";
  const body = dispatch ? "Check the image output." : "The other worker finished.";
  const actor = {
    id: "01a0aaaa-bbbb-7ccc-dddd-eeeeeeeeeeee",
    kind: "session",
    origin: { session_title: "Architect" },
  };
  const payload = dispatch
    ? JSON.stringify({
        delivery: { attempt: 1, mode: "steer" },
        event: {
          actor,
          issue_key: "CORE-1",
          payload: {
            author: actor,
            body,
            created_at: new Date(1_000).toISOString(),
            deliveries: [],
            id: DISPATCH_ID,
            in_reply_to: null,
            issue_key: "CORE-1",
            target: `session:${SESSION}`,
          },
          type: "message.created",
        },
      })
    : body;
  const rendered = renderInbound(
    JSON.stringify({
      dedupe_key: eventId,
      event_id: eventId,
      issued_at: 1,
      payload,
      payload_summary: body,
      source: dispatch ? "dispatch" : "agent",
      source_event_id: eventId,
      ...(dispatch && { source_session: actor.id }),
      topic: `notifications.agent.${SESSION}`,
      trace_id: eventId,
    }),
    SESSION
  ).content;
  return {
    content: [text(rendered), text("A second card block.")],
    customType: "envoy-message",
    details: { event_id: eventId, ...(dispatch && { dispatchMessageId: DISPATCH_ID }) },
    display: true,
    role: "custom",
    timestamp,
  } as const;
}

function conversation() {
  const prompt = user(310, "u:prompt", "Show the output with pictures.\nInclude Unicode: 界.");
  const reply = assistant(320, "a:reply", [
    text("I’ll check the output."),
    { thinking: "Inspect the arguments before calling the tools.", type: "thinking" },
    {
      arguments: {
        command: "  ls\t-la  ",
        values: [undefined, Object("wrapped"), Object(12), Object(false), -0, NaN],
      },
      id: "call-1",
      name: "bash",
      type: "toolCall",
    },
    {
      arguments: {
        toJSON(key: string) {
          return { key, value: [undefined, "from toJSON"] };
        },
      },
      id: "call-2",
      name: "bash",
      type: "toolCall",
    },
    {
      arguments: Buffer.concat([
        Buffer.alloc(toolChars - 2, 0x61),
        Buffer.from("🚀 at the cut"),
      ]).toString("utf8"),
      id: "call-3",
      name: "bash",
      type: "toolCall",
    },
  ]);
  const result = {
    content: [picture(1), text(Buffer.alloc(toolChars + 40, 0x72).toString("utf8"))],
    details: { images: [picture(2), picture(3)].map(({ data, mimeType }) => ({ data, mimeType })) },
    isError: false,
    role: "toolResult",
    timestamp: 330,
    toolCallId: "call-1",
    toolName: "bash",
  } as const;
  const failed = {
    content: [
      text("The command exited with an error."),
      text(Buffer.alloc(toolChars + 30, 0x65).toString("utf8")),
    ],
    isError: true,
    role: "toolResult",
    timestamp: 340,
    toolCallId: "call-2",
    toolName: "bash",
  } as const;
  const event: AgentStreamEvent = {
    content: [text("The background command completed.")],
    id: "background",
    origin: "Oh My Pi background result",
    readBackgroundJobs: () => [
      { durationMs: 271, jobId: "bg-1", status: "completed", toolName: "bash" },
      { durationMs: 115, jobId: "bg-2", status: "failed", toolName: "bash" },
    ],
    role: "event",
    timestamp: 350,
  };
  const delivered = {
    ...user(380, "u:delivery", "unformatted host text"),
    delivered: {
      body: "Check this second message.",
      notes: ["note: Include the summary."],
      sender: "Operator",
    },
  };
  const contextNote: AgentStreamEvent = {
    content: "Keep the full tool output in the artifact.",
    id: "omp:context-note",
    origin: "Oh My Pi context notes",
    role: "event",
    timestamp: 390,
  };
  const runtimeNote: AgentStreamEvent = {
    content: "The runtime picked up the review plan.",
    id: "omp:runtime-note",
    origin: "Oh My Pi runtime",
    role: "event",
    timestamp: 400,
  };
  const pictures = {
    ...user(410, "u:pictures", ""),
    content: [
      text("Sixteen pictures follow."),
      ...Array.from({ length: 16 }, (_, index) => picture(index + 4)),
    ],
  };
  return {
    prompt,
    reply,
    result,
    failed,
    event,
    peerCard: card(360, false),
    dispatchCard: card(370, true),
    delivered,
    contextNote,
    runtimeNote,
    pictures,
  };
}

function earlier(reply: { readonly earlier?: string | null }, label: string): string {
  ok(reply.earlier, `${label}: expected an earlier cursor`);
  return reply.earlier;
}

async function mixedScenario(trace: TraceEntry[]) {
  const rows = conversation();
  const messages = Object.values(rows);
  const { publisher, step, advance, flushStart, replay, page } = harness(trace, "mixed", messages);
  step("live/user", 1, () => publisher.record(SUBJECT, rows.prompt, false));
  step("journal/user", 0, () =>
    publisher.record(SUBJECT, rows.prompt, false, undefined, "journal")
  );
  step("live/start", 1, () => publisher.record(SUBJECT, { ...rows.reply, content: [] }, true));
  advance(snapshotIntervalMs);
  step("live/update", 1, () =>
    publisher.record(
      SUBJECT,
      { ...rows.reply, content: rows.reply.content.slice(0, 2) },
      true,
      undefined,
      "update"
    )
  );
  advance(snapshotIntervalMs);
  step("live/end", 1, () => publisher.record(SUBJECT, rows.reply, false));
  step("journal/assistant", 0, () =>
    publisher.record(SUBJECT, rows.reply, false, undefined, "journal")
  );
  advance(17);
  step("toolStarted", 0, () => publisher.toolStarted(SUBJECT, "call-1"));
  advance(4);
  step("toolStarted/static-status", 0, () => publisher.toolStarted(SUBJECT, "call-2"));
  step("sendStarts", 1, flushStart);
  replay("replay/started");
  step("live/result-with-pictures", 1, () => publisher.record(SUBJECT, rows.result, false));
  step("journal/result-with-pictures", 0, () =>
    publisher.record(SUBJECT, rows.result, false, undefined, "journal")
  );
  step("journal/result-failed", 1, () =>
    publisher.record(SUBJECT, rows.failed, false, undefined, "journal")
  );
  step("journal/event-with-jobs", 1, () =>
    publisher.record(SUBJECT, rows.event, false, undefined, "journal")
  );
  step("live/card-without-dispatch", 1, () => publisher.record(SUBJECT, rows.peerCard, false));
  step("live/card-with-dispatch", 1, () => publisher.record(SUBJECT, rows.dispatchCard, false));
  step("live/delivered-user", 1, () =>
    publisher.record(SUBJECT, rows.delivered, false, DISPATCH_ID)
  );
  step("journal/context-note", 1, () =>
    publisher.record(SUBJECT, rows.contextNote, false, undefined, "journal")
  );
  step("journal/runtime-note", 1, () =>
    publisher.record(SUBJECT, rows.runtimeNote, false, undefined, "journal")
  );
  step("live/sixteen-pictures", 1, () => publisher.record(SUBJECT, rows.pictures, false));
  const settled = replay("replay/settled");
  strictEqual(settled.frames.length, messages.length, "mixed: replay must include every message");
  strictEqual(
    (await page("ring-page", TAIL)).frames.length,
    messages.length,
    "mixed: ring page row count"
  );
  const toolResult = settled.frames.find(
    (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call-1"
  );
  const pictureMessage = settled.frames.find(
    (frame) => frame.kind === "message" && frame.message.id === "u:pictures"
  );
  ok(
    toolResult?.kind === "tool-result" && toolResult.result.images?.length === 3,
    "mixed: tool-result picture listing"
  );
  ok(
    pictureMessage?.kind === "message" && pictureMessage.message.images?.length === 16,
    "mixed: user picture listing"
  );
  for (const [label, images] of [
    ["tool-result", toolResult.result.images],
    ["user", pictureMessage.message.images],
  ] as const) {
    for (const [index, { cursor }] of images.entries()) {
      const piece = await page(`picture-reply/${label}/${index + 1}`, cursor);
      ok(
        piece.image && piece.image.next === undefined,
        `mixed: expected one piece for ${label} picture ${index + 1}`
      );
    }
  }

  step("live/copy", 1, () =>
    publisher.record(SUBJECT, assistant(420, "a:copy", [text("A reply copy.")]), false)
  );
  step("supersede", 1, () => publisher.supersede(SUBJECT, "m:a:reply", "m:a:copy"));
  step("reposition", 1, () => publisher.reposition(SUBJECT, "m:a:reply", { at: 325 }));
  replay("replay/superseded-and-repositioned");
  step("replaceConversation", 0, () =>
    publisher.replaceConversation(
      SUBJECT,
      [user(510, "u:new", "A new branch."), assistant(520, "a:new", [text("Ready.")])],
      undefined,
      false
    )
  );
  step("publishReplacement", 3, () => publisher.publishReplacement(SUBJECT));
  replay("replay/replacement");
}

async function transcriptScenario(trace: TraceEntry[]) {
  const rows = conversation();
  const selected = Object.values(rows);
  const messages = [
    ...Array.from({ length: 210 - selected.length }, (_, index) =>
      user(index + 1, `u:older-${index + 1}`, `Transcript row ${index + 1}.`)
    ),
    ...selected,
  ];
  const { page } = harness(trace, "transcript-210", messages, true, (row) =>
    row === rows.delivered ? DISPATCH_ID : undefined
  );
  const newest = await page("transcript-page/newest", TAIL);
  const oldest = await page("transcript-page/oldest", earlier(newest, "transcript-210/newest"));
  deepStrictEqual(
    [newest.frames.length, oldest.frames.length, oldest.earlier],
    [200, 10, undefined],
    "transcript-210: page boundaries"
  );
  ok(
    [...newest.frames, ...oldest.frames].every(
      (frame) => frame.seq === AGENT_STREAM_TRANSCRIPT_SEQ
    ),
    "transcript-210: expected rows to come from the transcript"
  );
}

async function boundaryScenario(trace: TraceEntry[]) {
  const id = "a:largest";
  const envelope = (
    parts: ReadonlyArray<Extract<AgentStreamPart, { type: "text" }>>
  ): AgentStreamFrame => ({
    kind: "message",
    message: {
      at: WIDE,
      id,
      historyTie: Buffer.alloc(43, 0x41).toString("ascii"),
      parts,
      role: "assistant",
      streaming: false,
    },
    conversationSeq: WIDE,
    seq: WIDE,
    v: AGENT_STREAM_PROTOCOL,
  });
  const partCount = 41;
  const target = FRAME_LIMIT - PUBLISH_STAMP_ROOM;
  const emptyParts = Array.from({ length: partCount }, () => text(""));
  const room = target - Buffer.byteLength(JSON.stringify(envelope(emptyParts)));
  const parts = Array.from({ length: partCount }, (_, index) => {
    const size = Math.floor(room / partCount) + Number(index < room % partCount);
    return text(Buffer.alloc(size, 0x62 + (index % 10)).toString("utf8"));
  });
  ok(
    parts.every((part) => part.text.length <= partChars),
    "largest: individual text parts must fit"
  );
  strictEqual(
    Buffer.byteLength(JSON.stringify(envelope(parts))),
    target,
    "largest: width with widest envelope and stamp room"
  );
  const row = assistant(530, id, parts);
  const { publisher, step, replay, page } = harness(trace, "largest", [row]);
  step("clear", 1, () => publisher.replaceConversation(SUBJECT));
  step("live", 1, () => publisher.record(SUBJECT, row, false));
  step("journal", 0, () => publisher.record(SUBJECT, row, false, undefined, "journal"));
  const live = replay("replay");
  const ring = await page("ring-page", TAIL);
  const transcript = await harness(trace, "largest-from-transcript", [row], true).page(
    "transcript-page",
    TAIL
  );
  for (const [label, frames] of [
    ["replay", live.frames],
    ["ring", ring.frames],
    ["transcript", transcript.frames],
  ] as const) {
    const message = frames.find((frame) => frame.kind === "message" && frame.message.id === id);
    ok(message?.kind === "message", `largest/${label}: expected the largest in-limit row`);
    strictEqual(message.message.parts.length, partCount, `largest/${label}: whole message`);
  }
}

async function denseScenario(trace: TraceEntry[]) {
  const character = Buffer.from([0x7a]).toString("utf8");
  const parts = Array.from({ length: 11_000 }, () => text(character));
  const messages = Array.from({ length: 3 }, (_, index) =>
    assistant(610 + index, `a:dense-${index + 1}`, parts)
  );
  const { publisher, step, replay, page } = harness(trace, "dense-in-limit", messages);
  for (const [index, row] of messages.entries()) {
    const widest: AgentStreamFrame = {
      kind: "message",
      message: {
        at: WIDE,
        id: row.streamId,
        historyTie: Buffer.alloc(43, 0x41).toString("ascii"),
        parts,
        role: "assistant",
        streaming: false,
      },
      conversationSeq: WIDE,
      seq: WIDE,
      v: AGENT_STREAM_PROTOCOL,
    };
    ok(
      Buffer.byteLength(JSON.stringify(widest)) <= FRAME_LIMIT,
      `dense-in-limit/${index + 1}: widest frame fits`
    );
    step(`journal/${index + 1}`, 1, () =>
      publisher.record(SUBJECT, row, false, undefined, "journal")
    );
  }
  const retained = Reflect.get(publisher, "retainedRows");
  if (typeof retained === "function") {
    strictEqual(
      Array.from(Reflect.apply(retained, publisher, [])).length,
      messages.length,
      "dense-in-limit: every recorded row stays inside the count and byte limits"
    );
  }
  replay("replay");
  let cursor = TAIL;
  for (const index of [3, 2, 1]) {
    const label = `history-page/${index}`;
    const reply = await page(label, cursor);
    strictEqual(reply.frames.length, 1, `dense-in-limit/${label}: expected one complete row`);
    ok(
      reply.frames.every((frame) => frame.seq !== AGENT_STREAM_TRANSCRIPT_SEQ),
      `dense-in-limit/${label}: byte eviction must not make any row fall back to the transcript`
    );
    if (index > 1) cursor = earlier(reply, `dense-in-limit/${label}`);
    else strictEqual(reply.earlier, undefined, `dense-in-limit/${label}: expected the last page`);
  }
}

function compare(trace: readonly TraceEntry[], golden: readonly TraceEntry[]) {
  const mismatches: string[] = [];
  for (let index = 0; index < Math.max(trace.length, golden.length); index += 1) {
    const actual = trace[index];
    const expected = golden[index];
    const label = `line ${index + 1} (${expected?.label ?? "no golden entry"} / ${actual?.label ?? "no actual entry"})`;
    if (actual === undefined || expected === undefined) {
      mismatches.push(label);
      continue;
    }
    if (
      actual.label !== expected.label ||
      actual.kind !== expected.kind ||
      actual.subject !== expected.subject
    ) {
      mismatches.push(`${label}: trace metadata differs`);
    }
    const goldenBytes = Buffer.byteLength(expected.payload);
    const actualBytes = Buffer.from(actual.payload);
    if (actual.bytes !== expected.bytes || goldenBytes !== expected.bytes) {
      mismatches.push(
        `${label}: byte length ${actual.bytes}, expected ${expected.bytes} (golden payload has ${goldenBytes})`
      );
    }
    const stringsMatch = actual.payload === expected.payload;
    const bytesMatch = actualBytes.equals(Buffer.from(expected.payload));
    if (!stringsMatch || !bytesMatch) {
      let offset = 0;
      while (
        offset < Math.min(actual.payload.length, expected.payload.length) &&
        actual.payload[offset] === expected.payload[offset]
      ) {
        offset += 1;
      }
      const excerpt = (payload: string) =>
        JSON.stringify(payload.slice(Math.max(0, offset - 12), offset + 32));
      mismatches.push(
        `${label}: payload differs at UTF-16 offset ${offset}; expected ${excerpt(expected.payload)}, got ${excerpt(actual.payload)}`
      );
    }
  }
  if (mismatches.length > 0) throw new Error(mismatches.join("\n"));
}

test("agent-stream payloads and replies match pinned main on every in-limit path", async () => {
  const trace: TraceEntry[] = [];
  await mixedScenario(trace);
  await transcriptScenario(trace);
  await boundaryScenario(trace);
  await denseScenario(trace);

  if (process.env.GENERATE_AGENT_STREAM_GOLDEN === "1") {
    await Bun.write(GOLDEN, `${trace.map((entry) => JSON.stringify(entry)).join("\n")}\n`);
    return;
  }
  const source = await Bun.file(GOLDEN).text();
  ok(source.endsWith("\n"), "agent-stream-parity.golden.jsonl: expected a final newline");
  const golden = source
    .slice(0, -1)
    .split("\n")
    .map((line, index) => {
      const label = `agent-stream-parity.golden.jsonl line ${index + 1} (${trace[index]?.label ?? "no actual entry"})`;
      let entry: TraceEntry;
      try {
        entry = JSON.parse(line) as TraceEntry;
      } catch (error) {
        throw new Error(`${label}: invalid JSON`, { cause: error });
      }
      ok(
        typeof entry?.label === "string" &&
          (entry.kind === "publish" || entry.kind === "reply") &&
          typeof entry.payload === "string" &&
          Number.isSafeInteger(entry.bytes),
        `${label}: invalid trace entry`
      );
      ok(JSON.stringify(entry) === line, `${label}: golden entry differs from its serialized form`);
      return entry;
    });
  compare(trace, golden);
}, 30_000);
