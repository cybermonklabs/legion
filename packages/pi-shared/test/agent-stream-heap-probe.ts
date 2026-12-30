import { heapStats } from "bun:jsc";
import { Buffer } from "node:buffer";
import { setImmediate } from "node:timers/promises";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { AgentStreamPublisher, storedAgentStreamRow } from "../src/agent-stream";

const REPLIES = 200;
const REPLY_CHARS = 200_000;
const SLICE_CHARS = 16;
const CONTROL_BUFFER_BYTES = 8 * 1024 * 1024;
const SUBJECT = "agentstream.s1.frames";

export type HeapProbeMode = "baseline" | "publisher" | "raw" | "substring" | "bytes";

export interface HeapMeasurement {
  readonly heapChange: number;
  readonly retainedBytes: number;
  readonly owners: ReturnType<AgentStreamPublisher["retained"]>;
}

interface ColdReply {
  readonly role: "assistant";
  readonly timestamp: number;
  readonly content: readonly { type: "text"; text: string }[];
}

type RetainedValue = string | Uint8Array;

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
      body,
    });
    rows.set(row.key, row);
    variableBytes += 1 + 2 * (key.length + 43);
  }
  const after = collectedHeapBytes();
  if (
    maps.length !== 50 ||
    maps.some((map) => map.size !== 200) ||
    rows.get("19999")?.body?.plain.byteLength !== 1
  ) {
    throw new Error(`Expected ${count} distinct stored rows with one-byte bodies`);
  }
  return (after - before - variableBytes) / count;
}

function coldReply(timestamp: number, mode: HeapProbeMode, retained: RetainedValue[]): ColdReply {
  return {
    role: "assistant",
    timestamp,
    get content() {
      const source = Buffer.alloc(mode === "baseline" ? 1 : REPLY_CHARS, 0x78);
      source.write(String(timestamp), "ascii");
      const text = source.toString("latin1");
      if (timestamp === REPLIES) {
        if (mode === "raw") retained.push(text);
        if (mode === "substring") retained.push(text.slice(0, SLICE_CHARS));
      }
      return [{ type: "text" as const, text }];
    },
  };
}

function commitReplies(publisher: AgentStreamPublisher, mode: HeapProbeMode): RetainedValue[] {
  const retained: RetainedValue[] = [];
  for (let timestamp = 1; timestamp <= REPLIES; timestamp++) {
    const reply = coldReply(timestamp, mode, retained);
    if (!publisher.record(SUBJECT, reply, false, undefined, "journal")) {
      throw new Error(`The publisher did not commit reply ${timestamp}`);
    }
    if (timestamp === REPLIES && mode === "bytes") {
      const extraRowBytes = new Uint8Array(CONTROL_BUFFER_BYTES);
      extraRowBytes.fill(1);
      retained.push(extraRowBytes);
    }
  }
  return retained;
}

function checkRetainedValues(mode: HeapProbeMode, values: readonly RetainedValue[]): void {
  const count = mode === "baseline" || mode === "publisher" ? 0 : 1;
  const length =
    mode === "substring" ? SLICE_CHARS : mode === "bytes" ? CONTROL_BUFFER_BYTES : REPLY_CHARS;
  if (
    values.length !== count ||
    values.some((value) => (typeof value === "string" ? value.length : value.byteLength) !== length)
  ) {
    throw new Error(`${mode} control expected ${count} retained values of length ${length}`);
  }
}

async function measureReplies(mode: HeapProbeMode): Promise<HeapMeasurement> {
  const publisher = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => {},
    transcriptSources: () => ({ kind: "none" }),
  });
  for (let cycle = 0; cycle < 3; cycle++) {
    commitReplies(publisher, "publisher");
    publisher.reset();
  }
  await setImmediate();
  const before = collectedHeapBytes();
  const kept = commitReplies(publisher, mode);
  await setImmediate();
  const after = collectedHeapBytes();
  checkRetainedValues(mode, kept);
  if (
    !Array.from(publisher.retainedRows()).some(
      ({ key, bytes }) => key === `m:a${REPLIES}` && bytes > 0
    )
  ) {
    throw new Error("Expected the newest committed reply to have a stored body");
  }
  const owners = publisher.retained();
  const retainedBytes =
    owners.rows.bytes +
    owners.pictures.charge +
    owners.toolIds.bytes +
    owners.pageIndex.bytes +
    owners.coverage.bytes;
  return { heapChange: after - before, retainedBytes, owners };
}

if (import.meta.main) {
  const mode = process.argv[2] ?? "row";
  switch (mode) {
    case "row":
      console.log(JSON.stringify(measureRowFixedBytes()));
      break;
    case "baseline":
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
