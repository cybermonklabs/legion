import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  parseAgentStreamHistoryRequest,
} from "@legion/contracts";
import { type AgentStreamHistoryRead, AgentStreamPublisher } from "./agent-stream";

const SESSION = "session";
const SUBJECT = "agentstream.session.frames";
const { historyBytes, historyMessages, partChars } = AGENT_STREAM_LIMITS;
const encoder = new TextEncoder();

const assistant = (timestamp: number, text: string) => ({
  content: [{ text, type: "text" }],
  role: "assistant",
  timestamp,
});

const ids = (frames: readonly AgentStreamFrame[]): string[] =>
  frames.flatMap((frame) => (frame.kind === "message" ? [frame.message.id] : []));

function publisher(): AgentStreamPublisher {
  return new AgentStreamPublisher({ now: () => 1_000, publish: () => undefined });
}

async function older(
  stream: AgentStreamPublisher,
  before: string | null | undefined
): Promise<AgentStreamHistoryPage> {
  if (typeof before !== "string") throw new Error("Expected an earlier cursor");
  const page = await stream.history(SESSION, before);
  if (page === undefined) throw new Error("Expected a history page");
  expect(page.kind).toBe("history");
  expect(page.session_id).toBe(SESSION);
  expect(page.v).toBe(1);
  expect(encoder.encode(JSON.stringify(page.frames)).length).toBeLessThanOrEqual(historyBytes);
  expect(page.frames.length).toBeLessThanOrEqual(historyMessages);
  return page;
}

test("history control accepts only a bounded, nonempty cursor with the history type and version", () => {
  const request = { before: AGENT_STREAM_HISTORY_PROBE, type: "history", v: 1 } as const;
  expect(parseAgentStreamHistoryRequest(request)).toEqual(request);
  const max = { ...request, before: "é".repeat(AGENT_STREAM_HISTORY_CURSOR_BYTES / 2) };
  expect(parseAgentStreamHistoryRequest(max)).toEqual(max);
  expect(parseAgentStreamHistoryRequest({ ...max, before: `${max.before}x` })).toBeNull();
  expect(parseAgentStreamHistoryRequest({ ...request, before: "" })).toBeNull();
  expect(parseAgentStreamHistoryRequest({ ...request, v: 2 })).toBeNull();
  expect(parseAgentStreamHistoryRequest({ ...request, type: "replay" })).toBeNull();
  expect(parseAgentStreamHistoryRequest(null)).toBeNull();
});

test("a history page uses the replay's UTF-8 array budget and pages a byte cut without rereading the ring", async () => {
  const stream = publisher();
  let reads = 0;
  stream.attachHistory(SESSION, {
    read: () => {
      reads += 1;
      return { messages: [] };
    },
  });
  const text = "界".repeat(partChars);
  const messages = Array.from({ length: 40 }, (_, index) => assistant(index + 1, text));
  stream.restore(messages);
  stream.noteViewer();

  const replay = stream.replay(SESSION);
  const newest = ids(replay.frames);
  expect(newest.length).toBeLessThan(messages.length);
  expect(encoder.encode(JSON.stringify(replay.frames)).length).toBeLessThanOrEqual(historyBytes);
  const page = await older(stream, replay.earlier);
  expect(page.earlier).toBeString();
  // Filling one more frame would cross the cap; the same array still fits in UTF-16 units.
  const last = page.frames.at(-1);
  const full = JSON.stringify([...page.frames, last]);
  expect(full.length).toBeLessThan(historyBytes);
  expect(encoder.encode(full).length).toBeGreaterThan(historyBytes);

  let previous = page;
  const all = [...ids(page.frames), ...newest];
  while (previous.earlier !== undefined) {
    const next = await older(stream, previous.earlier);
    expect(next.earlier).not.toBe(previous.earlier);
    all.unshift(...ids(next.frames));
    previous = next;
  }
  expect(all).toEqual(messages.map((message) => `a${message.timestamp}`));
  expect(reads).toBe(0);
});

test("equal timestamps cross the ring and page count cuts without missing or repeating an identity", async () => {
  const transcript = Array.from({ length: historyMessages * 2 + 9 }, (_, index) => ({
    content: `input ${index}`,
    role: "user",
    tag: `tag-${index}`,
    timestamp: 10,
  }));
  const initial = publisher();
  initial.attachHistory(SESSION, { read: () => ({ messages: transcript }) });
  initial.restore(transcript);
  initial.noteViewer();
  const live = publisher();
  live.attachHistory(SESSION, { read: () => ({ messages: transcript }) });
  for (const message of [...transcript].reverse()) live.record(SUBJECT, message, false);
  live.noteViewer();

  const replay = live.replay(SESSION);
  expect(replay.frames).toHaveLength(historyMessages);
  expect(ids(replay.frames)).toEqual(ids(initial.replay(SESSION).frames));
  const page = await older(live, replay.earlier);
  expect(page.frames).toHaveLength(historyMessages);
  const first = await older(live, page.earlier);
  expect(first.frames).toHaveLength(9);
  expect(first.earlier).toBeUndefined();
  const all = [...ids(first.frames), ...ids(page.frames), ...ids(replay.frames)];
  expect(all.toSorted()).toEqual(transcript.map(({ tag }) => `u10:${tag}`).toSorted());
  expect(all).not.toEqual(all.toSorted((left, right) => left.localeCompare(right)));
  const ties = [...first.frames, ...page.frames, ...replay.frames].flatMap((frame) =>
    frame.kind === "message" ? [frame.message.historyTie] : []
  );
  expect(ties).toEqual(all.map((id) => createHash("sha256").update(`m:${id}`).digest("base64url")));
  expect(ties).toEqual(ties.toSorted());
});

test("native stream IDs use a host's identity instead of its live or transcript clock", () => {
  const stream = publisher();
  const live = [
    { content: "repeat", role: "user", streamId: "row-1", timestamp: 2 },
    { ...assistant(3, "repeat"), streamId: "response-1" },
    { content: "repeat", role: "user", streamId: "row-2", timestamp: 4 },
    { ...assistant(5, "repeat"), streamId: "response-2" },
  ];
  const transcript = live.map((message) => ({ ...message, timestamp: message.timestamp + 10 }));
  stream.attachHistory(SESSION, { read: () => ({ messages: transcript }) });
  stream.noteViewer();
  for (const message of live) stream.record(SUBJECT, message, false);
  stream.restore(transcript);
  const initial = stream.replay(SESSION);
  const expected = ["u:row-1", "a:response-1", "u:row-2", "a:response-2"];
  expect(ids(initial.frames)).toEqual(expected);
  const times = initial.frames.flatMap((frame) =>
    frame.kind === "message" ? [frame.message.at] : []
  );
  expect(times).toEqual(live.map((message) => message.timestamp));
  const restarted = publisher();
  restarted.restore(transcript);
  restarted.noteViewer();
  expect(ids(restarted.replay(SESSION).frames)).toEqual(expected);
});

test("history prefers retained live content, fills from the transcript, and reaches the first frame", async () => {
  const stream = publisher();
  let reads = 0;
  let staleContentReads = 0;
  const bookend = assistant(3, "live version");
  const transcript = [
    assistant(1, "oldest"),
    assistant(2, "next"),
    {
      ...bookend,
      get content() {
        staleContentReads += 1;
        return [{ text: "stale transcript version", type: "text" }];
      },
    },
  ];
  stream.attachHistory(
    SESSION,
    {
      read: () => {
        reads += 1;
        return { messages: transcript };
      },
    },
    true
  );
  stream.record(SUBJECT, bookend, false);
  for (let at = 4; at <= 14; at += 1) {
    stream.record(SUBJECT, assistant(at, "字".repeat(partChars)), false);
  }
  expect(await stream.history(SESSION, AGENT_STREAM_HISTORY_PROBE)).toBeUndefined();
  stream.noteViewer();
  expect(await older(stream, AGENT_STREAM_HISTORY_PROBE)).toEqual({
    frames: [],
    kind: "history",
    session_id: SESSION,
    v: 1,
  });
  const replay = stream.replay(SESSION);
  expect(reads).toBe(0);
  const page = await older(stream, replay.earlier);
  expect(ids(page.frames)).toEqual(["a1", "a2", "a3", "a4"]);
  expect(page.earlier).toBeUndefined();
  expect(page.frames[2]).toMatchObject({
    kind: "message",
    message: { parts: [{ text: "live version", type: "text" }] },
  });
  expect(reads).toBe(1);
  expect(staleContentReads).toBe(0);
});

test("an empty replay tail can page a single over-budget frame without losing older turns", async () => {
  const stream = publisher();
  stream.noteViewer();
  expect(stream.replay(SESSION)).not.toHaveProperty("earlier");
  expect(await stream.history(SESSION, AGENT_STREAM_HISTORY_PROBE)).toBeUndefined();
  stream.attachHistory(SESSION, { read: () => ({ messages: [] }) });
  expect(stream.replay(SESSION).earlier).toBeNull();
  stream.record(SUBJECT, assistant(1, "before the large message"), false);
  stream.record(
    SUBJECT,
    {
      content: Array.from({ length: 12 }, () => ({ text: "字".repeat(partChars), type: "text" })),
      role: "assistant",
      timestamp: 2,
    },
    false
  );
  const replay = stream.replay(SESSION);
  expect(replay.frames).toEqual([]);
  const page = await older(stream, replay.earlier);
  expect(ids(page.frames)).toContain("a2");
  const large = page.frames.find((frame) => frame.kind === "message" && frame.message.id === "a2");
  expect(large?.kind === "message" && large.message.parts.at(-1)).toEqual({
    text: AGENT_STREAM_TRUNCATION_SUFFIX,
    type: "text",
  });
  const earlier = page.earlier === undefined ? [] : (await older(stream, page.earlier)).frames;
  expect(ids([...earlier, ...page.frames])).toEqual(["a1", "a2"]);
});

test("foreign, altered, missing-anchor, and reset cursors receive no answer", async () => {
  const stream = publisher();
  const transcript = Array.from({ length: historyMessages * 2 + 1 }, (_, index) =>
    assistant(index + 1, "turn")
  );
  const source = { read: () => ({ messages: transcript }) };
  stream.attachHistory(SESSION, source);
  stream.restore(transcript);
  stream.noteViewer();
  const replay = stream.replay(SESSION);
  const before = replay.earlier;
  if (typeof before !== "string") throw new Error("Expected an earlier cursor");
  expect(await stream.history("another-session", before)).toBeUndefined();
  expect(await stream.history(SESSION, `${before}x`)).toBeUndefined();

  const page = await older(stream, before);
  expect(ids(page.frames).at(0)).toBe("a2");
  const stale = page.earlier;
  if (stale === undefined) throw new Error("Expected an earlier cursor");
  transcript.splice(1, 1);
  expect(await stream.history(SESSION, stale)).toBeUndefined();

  stream.resetConversation();
  stream.attachHistory(SESSION, source);
  expect(await stream.history(SESSION, before)).toBeUndefined();
  expect(stream.replay(SESSION).earlier).toBeNull();
});

test("indexed history reads bodies only until the page reaches its byte budget", async () => {
  const stream = publisher();
  const hydrated: number[] = [];
  const transcript: AgentStreamHistoryRead = {
    messages: Array.from({ length: historyMessages }, (_, index) => ({
      role: "assistant",
      timestamp: index + 1,
    })),
    withMessageBodies: (use) =>
      use(async (raw) => {
        if (
          typeof raw !== "object" ||
          raw === null ||
          !("timestamp" in raw) ||
          typeof raw.timestamp !== "number"
        ) {
          throw new Error("Expected indexed metadata");
        }
        const at = raw.timestamp;
        hydrated.push(at);
        return assistant(at, "字".repeat(partChars));
      }),
  };
  stream.attachHistory(SESSION, { read: () => transcript }, true);
  stream.restore([assistant(historyMessages + 1, "live")]);
  stream.noteViewer();

  const page = await older(stream, stream.replay(SESSION).earlier);
  expect(page.frames.length).toBeGreaterThan(0);
  expect(page.earlier).toBeString();
  expect(hydrated).toHaveLength(page.frames.length + 1);
  expect(ids(page.frames).toReversed()).toEqual(hydrated.slice(0, -1).map((at) => `a${at}`));
});

test("a page whose bodies are being read cannot reply after the conversation is replaced", async () => {
  const stream = publisher();
  const reading = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const transcript: AgentStreamHistoryRead = {
    messages: [{ role: "assistant", timestamp: 1 }],
    withMessageBodies: (use) =>
      use(async () => {
        reading.resolve();
        await release.promise;
        return assistant(1, "old body");
      }),
  };
  const source = { read: () => transcript };
  stream.attachHistory(SESSION, source, true);
  stream.restore([assistant(2, "anchor")]);
  stream.noteViewer();
  const before = stream.replay(SESSION).earlier;
  if (typeof before !== "string") throw new Error("Expected an earlier cursor");

  const page = stream.history(SESSION, before);
  await reading.promise;
  stream.resetConversation();
  stream.attachHistory(SESSION, source, true);
  release.resolve();
  expect(await page).toBeUndefined();
});
