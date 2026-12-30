import { expect, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_REPLY_MAX_BYTES,
  agentStreamFramesSubject,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import { assistant, ids, materializedHistory, SESSION } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";
import { AgentStreamChildren } from "./agent-stream-children";
import { historyCursor, readHistoryCursor } from "./agent-stream-history";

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
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    replyBytes,
    transcriptSources: () => metadata,
    failed: (_, reason) => failures.push(reason),
  });
  const setMetadata = (chars: number) => {
    metadata = { kind: "sessions", sessions: [`雪${"x".repeat(chars)}`] };
  };
  return { stream, failures, setMetadata, sources: () => metadata };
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
