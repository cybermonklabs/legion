import { expect, test } from "bun:test";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamPart,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { AgentStreamPublisher } from "./agent-stream";
import { historyCursor } from "./agent-stream-history";
import type { AgentStreamToolDescriber } from "./agent-stream-tools";
import { renderBody } from "./agent-stream-render";

const subject = agentStreamFramesSubject("session");
const secret = new Uint8Array(32);
const wide = -2.2250738585072014e-308;
const { historyBytes, partChars } = AGENT_STREAM_LIMITS;
const size = (value: unknown) => Buffer.byteLength(JSON.stringify(value));
const describedLimit = historyBytes - 2;
const frameLimit = describedLimit - 1 - size({ kind: "conversation-cleared", seq: wide, v: AGENT_STREAM_PROTOCOL });
const marker = { type: "text", text: AGENT_STREAM_TRUNCATION_SUFFIX } as const;

function fixture(describeTools?: AgentStreamToolDescriber) {
  const frames: AgentStreamFrame[] = [];
  const errors: unknown[] = [];
  const stream = new AgentStreamPublisher({
    now: () => 100,
    publish: (_subject, payload) => frames.push(JSON.parse(payload)),
    transcriptSources: () => ({ kind: "none" }),
    failed: (error) => errors.push(error),
    ...(describeTools !== undefined && { describeTools }),
  });
  stream.noteViewer();
  return { errors, frames, stream };
}

function atWidth(limit: number, extra: readonly AgentStreamPart[]) {
  const parts: { text: string; type: "text" }[] = Array.from({ length: 32 }, () => ({ text: Buffer.alloc(partChars, 97).toString(), type: "text" }));
  const widest = {
    kind: "message",
    message: { at: wide, id: "a1", historyTie: "A".repeat(43), parts: [...extra, ...parts, { text: "", type: "text" }], role: "assistant", streaming: false },
    conversationSeq: wide, seq: wide, v: AGENT_STREAM_PROTOCOL,
    publishedAt: wide,
  };
  const end = Buffer.alloc(limit - size(widest), 98).toString();
  parts.push({ text: end, type: "text" });
  widest.message.parts = [...extra, ...parts];
  expect(size(widest)).toBe(limit);
  return parts;
}

test("T3 keeps the exact plain-frame limit and cuts one byte over it", () => {
  for (const extra of [0, 1]) {
    const { stream, frames, errors } = fixture();
    const parts = atWidth(frameLimit + extra, []);
    stream.record(subject, { content: parts, role: "assistant", timestamp: 1 }, false);
    const frame = frames.at(-1);
    expect(errors).toEqual([]);
    expect(frame?.kind === "message" && frame.message.parts).toEqual(extra === 0 ? parts : [...parts.slice(0, -1), marker]);
  }
});

test("T3 keeps descriptions at their exact limit and strips them one byte over it", () => {
  const view = { command: Buffer.alloc(300, 121).toString(), kind: "execute" } as const;
  const hostCall = { id: "call", name: "bash", type: "toolCall" } as const;
  const widestCall = { argsText: "", toolCallId: "call", toolName: "bash", type: "tool-call", kind: "execute", status: "in_progress", startedAt: wide, view } as const;
  for (const extra of [0, 1]) {
    const { stream, frames, errors } = fixture({ call: () => ({ kind: "execute", view }), result: () => ({}) });
    const parts = atWidth(describedLimit + extra, [widestCall]);
    stream.record(subject, { content: [hostCall, ...parts], role: "assistant", timestamp: 1 }, false);
    const frame = frames.at(-1);
    expect(errors).toEqual([]);
    expect(frame?.kind === "message" && frame.message.parts.slice(1)).toEqual(parts);
    const call = frame?.kind === "message" ? frame.message.parts[0] : undefined;
    expect(call?.type === "tool-call" && call.view).toEqual(extra === 0 ? view : undefined);
  }
});

test("T11 reads card details once at commit and once for a separate transcript row", async () => {
  const { stream } = fixture();
  const counts = [0, 0];
  const cards = counts.map((_count, index) => ({
    content: "envoy:\n  from: dispatch\n  dispatch:\n    type: message.created\n    actor:\n      id: user\n      kind: user\n    payload:\n      body: hello",
    customType: "envoy-message",
    get details() {
      counts[index] = (counts[index] ?? 0) + 1;
      return { dispatchMessageId: `message-${index}`, envoyCard: `card-${index}`, event_id: `event-${index}` };
    },
    display: true,
    role: "custom",
    timestamp: index + 1,
  }));
  stream.attachHistory("session", {
    read: async () => ({ messages: cards.slice(1), withMessageBodies: async (read) => read(async (row) => row) }),
  }, () => true, secret);
  stream.record(subject, cards[0], false, undefined, "journal");
  const page = await stream.history("session", historyCursor(secret, undefined));
  expect(page?.frames.filter((frame) => frame.kind === "message")).toHaveLength(2);
  expect(counts).toEqual([1, 1]);
});

test("T5 rendered plain, picture and overlay bytes each own an exact buffer", () => {
  const raw = {
    role: "assistant",
    timestamp: 1,
    content: [
      { type: "image", data: "AQID", mimeType: "image/png" },
      { type: "toolCall", id: "call", name: "read" },
    ],
  };
  const describer = { call: () => ({ kind: "read" as const }), result: () => ({}) };
  const result = renderBody({
    kind: "message",
    message: {
      delivered: undefined, host: raw, isError: false, model: undefined, role: raw.role,
      tag: undefined, timestamp: 1, toolCallId: undefined, toolName: undefined,
    },
  }, {
    cursorPrefix: "", dispatchMessageId: undefined, key: "a:1", supersedes: [],
    tools: { describer, ended: new Set(), started: new Map() },
  });
  if (result.kind !== "body") throw new Error("Expected a rendered body");
  const { plain, described, pictures } = result.body;
  if (described === undefined || pictures === undefined) throw new Error("The buffer probe must enumerate all three fields");
  const arrays = [plain, described, pictures];
  for (const array of arrays) {
    expect(array.byteOffset).toBe(0);
    expect(array.buffer.byteLength).toBe(array.byteLength);
  }
  expect(new Set(arrays.map((array) => array.buffer)).size).toBe(3);
});
