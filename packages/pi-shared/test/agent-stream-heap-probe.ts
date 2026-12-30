import { heapStats } from "bun:jsc";
import { Buffer } from "node:buffer";
import { setImmediate } from "node:timers/promises";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { AgentStreamPublisher, storedAgentStreamRow } from "../src/agent-stream";

const REPLIES = 200;
const REPLY_CHARS = 200_000;
const SLICE_CHARS = 1_024;
const SUBJECT = "agentstream.s1.frames";
const encoder = new TextEncoder();

export type HeapProbeMode = "empty" | "publisher" | "raw" | "substring" | "bytes";

export interface HeapMeasurement {
  readonly heapChange: number;
  readonly retainedBytes: number;
}

interface ColdReply {
  readonly role: "assistant";
  readonly timestamp: number;
  readonly content: readonly { type: "text"; text: string }[];
  readonly retainedBodyLength: number;
}

type RetainedValue = ColdReply | string | Uint8Array;

function collectedHeapBytes(): number {
  for (let i = 0; i < 3; i++) Bun.gc(true);
  return heapStats().heapSize;
}

function measureRowFixedBytes(): number {
  const count = 10_000;
  const maps: Map<string, { readonly body: { readonly plain: Uint8Array } | undefined }>[] = [];
  let rows = new Map<string, { readonly body: { readonly plain: Uint8Array } | undefined }>();
  const before = collectedHeapBytes();
  let variableBytes = 0;
  for (let index = 0; index < count; index++) {
    if (index % AGENT_STREAM_LIMITS.historyMessages === 0) {
      rows = new Map();
      maps.push(rows);
    }
    const key = String(10_000 + index);
    const body = {
      kind: "conversation",
      plain: new Uint8Array(1),
      overlayDelta: 0,
      calls: 0,
      idFrom: "none",
    } as const;
    const row = storedAgentStreamRow({
      key,
      at: index,
      seq: index + 1,
      committed: true,
      written: true,
      role: "assistant",
      timestamp: index,
      settled: true,
      readable: true,
      body,
    });
    rows.set(row.key, row);
    variableBytes += 1 + 2 * (key.length + 43);
  }
  const after = collectedHeapBytes();
  if (maps.length !== 50 || maps.some((map) => map.size !== 200) || rows.get("19999")?.body?.plain.byteLength !== 1) {
    throw new Error(`Expected ${count} distinct stored rows with one-byte bodies`);
  }
  return (after - before - variableBytes) / count;
}

function coldReply(timestamp: number, mode: HeapProbeMode, retained: RetainedValue[]): ColdReply {
  let body: string | undefined;
  return {
    role: "assistant",
    timestamp,
    get content() {
      const source = Buffer.alloc(REPLY_CHARS, 0x78);
      source.write(String(timestamp), "ascii");
      const text = source.toString("latin1");
      if (mode === "raw") body = text;
      if (mode === "substring") retained.push(text.slice(0, SLICE_CHARS));
      if (mode === "bytes") {
        const bytes = new Uint8Array(REPLY_CHARS);
        encoder.encodeInto(text, bytes);
        retained.push(bytes);
      }
      return [{ type: "text" as const, text }];
    },
    get retainedBodyLength() {
      return body?.length ?? 0;
    },
  };
}

function commitReplies(
  publisher: AgentStreamPublisher | undefined,
  mode: HeapProbeMode
): RetainedValue[] {
  const retained: RetainedValue[] = [];
  for (let timestamp = 1; timestamp <= REPLIES; timestamp++) {
    const reply = coldReply(timestamp, mode, retained);
    if (publisher === undefined) {
      void reply.content;
    } else if (!publisher.record(SUBJECT, reply, false, undefined, "journal")) {
      throw new Error(`The publisher did not commit reply ${timestamp}`);
    }
    if (mode === "raw") retained.push(reply);
  }
  return retained;
}

function checkRetainedValues(mode: HeapProbeMode, values: readonly RetainedValue[]): void {
  const count = mode === "empty" || mode === "publisher" ? 0 : REPLIES;
  const length = mode === "substring" ? SLICE_CHARS : REPLY_CHARS;
  if (
    values.length !== count ||
    values.some((value) => {
      if (typeof value === "string") return value.length !== length;
      if (value instanceof Uint8Array) return value.byteLength !== length;
      return value.retainedBodyLength !== length;
    })
  ) {
    throw new Error(`${mode} control expected ${count} retained values of length ${length}`);
  }
}

async function measureReplies(mode: HeapProbeMode): Promise<HeapMeasurement> {
  const publisher =
    mode === "empty"
      ? undefined
      : new AgentStreamPublisher({
          now: () => 1_000,
          publish: () => {},
          transcriptSources: () => ({ kind: "none" }),
        });
  await setImmediate();
  const before = collectedHeapBytes();
  const kept = commitReplies(publisher, mode);
  await setImmediate();
  const after = collectedHeapBytes();
  checkRetainedValues(mode, kept);
  if (
    publisher !== undefined &&
    !Array.from(publisher.retainedRows()).some(
      ({ key, bytes }) => key === `m:a${REPLIES}` && bytes > 0
    )
  ) {
    throw new Error("Expected the newest committed reply to have a stored body");
  }
  return { heapChange: after - before, retainedBytes: publisher?.retainedBytes ?? 0 };
}

if (import.meta.main) {
  const mode = process.argv[2] ?? "row";
  switch (mode) {
    case "row":
      console.log(JSON.stringify(measureRowFixedBytes()));
      break;
    case "empty":
    case "publisher":
    case "raw":
    case "substring":
    case "bytes":
      console.log(JSON.stringify(await measureReplies(mode)));
      break;
    default:
      throw new Error(`Unknown heap probe mode: ${mode}`);
  }
}
