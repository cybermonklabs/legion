import { heapStats } from "bun:jsc";
import { Buffer } from "node:buffer";
import { setImmediate } from "node:timers/promises";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import { AgentStreamPublisher, storedAgentStreamRow } from "../src/agent-stream";
import type { AgentStreamToolDescriber } from "../src/agent-stream-tools";

const REPLIES = 200;
const REPLY_CHARS = 2 * AGENT_STREAM_LIMITS.partChars;
const SLICE_CHARS = 16;
const CONTROL_BUFFER_BYTES = 8 * 1024 * 1024;
const SESSION = "s1";
const SUBJECT = `agentstream.${SESSION}.frames`;
const TOOL_MESSAGES = 8;
const CALLS_PER_MESSAGE = 128;
const TOOL_PUBLISHERS = 10;
const PICTURE_ROWS = 16;
const PICTURE_BYTES = 3 * 1024;

export type HeapProbeMode = "baseline" | "publisher" | "raw" | "substring" | "bytes";
export const ROW_LAYOUTS = [
  "plain",
  "described",
  "pictures",
  "pictures-described",
  "markers",
] as const;
export type RowLayout = (typeof ROW_LAYOUTS)[number];
export type OwnerLayout = "tools" | "unstarted-tools" | "page-index" | "coverage";

export interface HeapMeasurement {
  readonly heapChange: number;
  readonly retainedBytes: number;
  readonly owners: ReturnType<AgentStreamPublisher["retained"]>;
}

export interface LayoutMeasurement {
  readonly measured: number;
  readonly charged: number;
}

export interface OwnerMeasurement {
  readonly heapChange: number;
  readonly charged: number;
  readonly count: number;
}

interface ColdReply {
  readonly role: "assistant";
  readonly timestamp: number;
  readonly content: readonly { type: "text"; text: string }[];
}

type RetainedValue = string | Uint8Array;

interface ProbeRow {
  readonly body:
    | {
        readonly plain: Uint8Array;
        readonly described?: Uint8Array | undefined;
        readonly markers?: unknown;
      }
    | undefined;
  readonly pictures?: unknown;
}

const describer: AgentStreamToolDescriber = {
  call: () => ({ kind: "execute" }),
  result: () => ({}),
};

function collectedHeapBytes(): number {
  for (let i = 0; i < 3; i++) Bun.gc(true);
  return heapStats().heapSize;
}

function measureRowLayout(layout: RowLayout): LayoutMeasurement {
  const count = 10_000;
  const pictures = layout.startsWith("pictures");
  const described = layout.endsWith("described");
  const markers = layout === "markers";
  const maps: Map<string, ProbeRow>[] = [];
  let rows = new Map<string, ProbeRow>();
  const before = collectedHeapBytes();
  let variableBytes = 0;
  let chargedFixed = 0;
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
      ...(described && { described: new Uint8Array(1) }),
      ...(pictures && { pictures: new Uint8Array(1) }),
      ...(markers && { markers: { texts: [1] } }),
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
      ...(pictures && { pictures: { state: new Uint8Array(1), verifiedIn: -1, sourceIn: 1 } }),
    });
    rows.set(row.key, row);
    const variable =
      1 + 2 * (key.length + 43) + (described ? 1 : 0) + (pictures ? 2 : 0) + (markers ? 8 : 0);
    variableBytes += variable;
    chargedFixed += row.charge - variable;
  }
  const after = collectedHeapBytes();
  const last = rows.get("19999");
  if (
    maps.length !== 50 ||
    maps.some((map) => map.size !== 200) ||
    last?.body?.plain.byteLength !== 1 ||
    (last.pictures !== undefined) !== pictures ||
    (last.body.described !== undefined) !== described ||
    (last.body.markers !== undefined) !== markers
  ) {
    throw new Error(`Expected ${count} distinct stored ${layout} rows with one-byte bodies`);
  }
  return { measured: (after - before - variableBytes) / count, charged: chargedFixed / count };
}

function recordToolCalls(publisher: AgentStreamPublisher, prefix: string): string[] {
  const ids: string[] = [];
  for (let message = 0; message < TOOL_MESSAGES; message++) {
    const content = Array.from({ length: CALLS_PER_MESSAGE }, (_, call) => {
      const id = `toolu_01${prefix}${String(message * CALLS_PER_MESSAGE + call).padStart(20, "0")}`;
      ids.push(id);
      return { arguments: { command: "ls" }, id, name: "bash", type: "toolCall" };
    });
    publisher.record(SUBJECT, { content, role: "assistant", timestamp: 10 + message }, false);
  }
  return ids;
}

function endToolCalls(
  publisher: AgentStreamPublisher,
  ids: readonly string[],
  start: boolean
): void {
  if (start) for (const id of ids) publisher.toolStarted(SUBJECT, id);
  for (const id of ids) {
    publisher.record(
      SUBJECT,
      {
        content: "ok",
        isError: false,
        role: "toolResult",
        timestamp: 2_000,
        toolCallId: id,
        toolName: "bash",
      },
      false
    );
  }
}

function toolPublisher(): AgentStreamPublisher {
  return new AgentStreamPublisher({
    describeTools: describer,
    now: () => 1_000,
    publish: () => {},
    schedule: () => {},
    transcriptSources: () => ({ kind: "none" }),
  });
}

async function measureTools(start: boolean): Promise<OwnerMeasurement> {
  const publishers = Array.from({ length: TOOL_PUBLISHERS }, toolPublisher);
  const ids = publishers.map((publisher, index) => {
    publisher.noteViewer();
    return recordToolCalls(publisher, String(index).padStart(2, "0"));
  });
  await setImmediate();
  const before = collectedHeapBytes();
  for (const [index, publisher] of publishers.entries()) {
    endToolCalls(publisher, ids[index] ?? [], start);
  }
  await setImmediate();
  const after = collectedHeapBytes();
  let charged = 0;
  let count = 0;
  for (const publisher of publishers) {
    const { toolIds } = publisher.retained();
    charged += toolIds.bytes;
    count += toolIds.count;
  }
  const expected = start ? 2 * TOOL_PUBLISHERS * TOOL_MESSAGES * CALLS_PER_MESSAGE : 0;
  if (count !== expected) throw new Error(`Expected ${expected} tool id entries, found ${count}`);
  return { heapChange: after - before, charged, count };
}

async function measureTranscriptOwner(
  layout: "page-index" | "coverage",
  count: number
): Promise<OwnerMeasurement> {
  const messages = Array.from({ length: count }, (_, index) => ({
    content: [{ text: "x", type: "text" }],
    role: "assistant",
    streamId: `s${index}`,
    timestamp: index + 1,
  }));
  const publisher = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => {},
    transcriptSources: () => ({ kind: "none" }),
  });
  publisher.attachHistory(
    SESSION,
    { read: () => ({ messages, withMessageBodies: (use) => use(async (message) => message) }) },
    () => true,
    new Uint8Array(32)
  );
  publisher.noteViewer();
  publisher.record(SUBJECT, messages.at(-1), false, undefined, "journal");
  const cursor = publisher.replay(SESSION).earlier;
  await setImmediate();
  const before = collectedHeapBytes();
  if (layout === "page-index") {
    if (typeof cursor !== "string" || (await publisher.history(SESSION, cursor)) === undefined) {
      throw new Error("Expected an earlier page");
    }
  } else if (publisher.coverageForTests() === undefined) {
    throw new Error("Expected the source's coverage");
  }
  await setImmediate();
  const after = collectedHeapBytes();
  const owners = publisher.retained();
  const owner = layout === "page-index" ? owners.pageIndex : owners.coverage;
  if (owner.rows !== count || messages.length !== count) {
    throw new Error(`Expected ${count} ${layout} rows, found ${owner.rows}`);
  }
  return { heapChange: after - before, charged: owner.bytes, count: owner.rows };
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

function pictureMessage(index: number) {
  return {
    content: [
      { text: "Here is the screen.", type: "text" },
      {
        data: Buffer.alloc(PICTURE_BYTES, index + 1).toString("base64"),
        mimeType: "image/png",
        type: "image",
      },
    ],
    role: "user",
    timestamp: REPLIES + 1 + index,
  };
}

function commitReplies(publisher: AgentStreamPublisher, mode: HeapProbeMode): RetainedValue[] {
  publisher.attachHistory(SESSION, {
    read: () => ({ messages: [], withMessageBodies: (use) => use(async (message) => message) }),
  });
  publisher.noteViewer();
  endToolCalls(publisher, recordToolCalls(publisher, "00"), true);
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
  for (let index = 0; index < PICTURE_ROWS; index++) {
    if (!publisher.record(SUBJECT, pictureMessage(index), false, undefined, "journal")) {
      throw new Error(`The publisher did not commit picture row ${index}`);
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
  const publisher = toolPublisher();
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
  const calls = TOOL_MESSAGES * CALLS_PER_MESSAGE;
  if (owners.pictures.entries !== PICTURE_ROWS || owners.toolIds.count !== 2 * calls) {
    throw new Error(
      `Expected ${PICTURE_ROWS} held pictures and ${2 * calls} tool id entries, found ${JSON.stringify(owners)}`
    );
  }
  const retainedBytes =
    owners.rows.bytes +
    owners.pictures.charge +
    owners.toolIds.bytes +
    owners.pageIndex.bytes +
    owners.coverage.bytes;
  return { heapChange: after - before, retainedBytes, owners };
}

if (import.meta.main) {
  const [mode = "row", arg] = process.argv.slice(2);
  switch (mode) {
    case "row":
      console.log(JSON.stringify(measureRowLayout((arg ?? "plain") as RowLayout)));
      break;
    case "tools":
    case "unstarted-tools":
      console.log(JSON.stringify(await measureTools(mode === "tools")));
      break;
    case "page-index":
    case "coverage":
      console.log(JSON.stringify(await measureTranscriptOwner(mode, Number(arg))));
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
