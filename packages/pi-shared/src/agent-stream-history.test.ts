import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WATCH_TTL_MS,
  type AgentStreamFrame,
  compareAgentStreamHistoryPosition,
  isAgentStreamHistoryTie,
  parseAgentStreamHistoryRequest,
} from "@legion/contracts";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  type AssistantMessage,
  type AssistantMetadata,
  assistant,
  ids,
  materializedHistory,
  messagesOf,
  older,
  publisher,
  SESSION,
} from "../test/history-pages";
import { olderEvents } from "../test/slow-events";
import {
  type AgentStreamEvent,
  type AgentStreamHistoryRead,
  AgentStreamPublisher,
} from "./agent-stream";
import { HistoryFrames } from "./agent-stream-history";

const SUBJECT = "agentstream.session.frames";
const { historyBytes, historyMessages, partChars } = AGENT_STREAM_LIMITS;
const encoder = new TextEncoder();

function recordingPublisher(): { published: AgentStreamFrame[]; stream: AgentStreamPublisher } {
  const published: AgentStreamFrame[] = [];
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
  });
  return { published, stream };
}

const user = (timestamp: number, text: string) => ({ content: text, role: "user", timestamp });

const tieOf = (key: string): string => createHash("sha256").update(key).digest("base64url");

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

test.each(["restore", "record"])(
  "a history page uses the replay's UTF-8 array budget and pages a byte cut without rereading the ring (%s)",
  async (fill) => {
    const stream = publisher();
    let reads = 0;
    stream.attachHistory(SESSION, {
      read: () => {
        reads += 1;
        return materializedHistory([]);
      },
    });
    const text = "界".repeat(partChars);
    const messages = Array.from({ length: 40 }, (_, index) => assistant(index + 1, text));
    if (fill === "restore") {
      stream.restore(messages);
    } else {
      for (const message of messages) stream.record(SUBJECT, message, false);
    }
    stream.noteViewer();

    const replay = stream.replay(SESSION);
    if (fill === "restore") {
      expect(replay.unwatchedThrough).toBeGreaterThan(0);
      expect(replay.unwatchedThrough).toBeLessThan(replay.frames[0]?.seq ?? 0);
    } else {
      expect(replay.unwatchedThrough).toBe(replay.frames.at(-1)?.seq);
    }
    const newest = ids(replay.frames);
    expect(newest.length).toBeLessThan(messages.length);
    expect(encoder.encode(JSON.stringify(replay.frames)).length).toBeLessThanOrEqual(historyBytes);
    const page = await older(stream, replay.earlier);
    expect(page.earlier).toBeString();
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
  },
  210_000
);

const wireBytes = (value: unknown) => Buffer.byteLength(JSON.stringify(value));

test.each(["replay", "ring page"])(
  "background facts alone defer a complete event from %s",
  async (surface) => {
    const origin = "Source supplied by the fixture 🔭";
    const notice = "Recorded output 🚀\nCommand exited with code 42";
    const job = { durationMs: 4_739, jobId: "bg_42", status: "failed", toolName: "bash" } as const;
    const event = (id: string, timestamp: number, content: string): AgentStreamEvent => ({
      content,
      id,
      origin,
      role: "event",
      timestamp,
    });
    const reads: string[] = [];
    const fixture = async (padding: number, typed: boolean) => {
      const result = event("result", 9, notice);
      const rows = [
        typed
          ? {
              ...result,
              readBackgroundJobs: () => {
                reads.push(result.id);
                return [job];
              },
            }
          : result,
        event("filler", 11, "界" + "x".repeat(padding)),
      ];
      if (surface === "ring page") rows.push(event("anchor", 13, "z".repeat(historyBytes)));
      const stream = publisher();
      stream.attachHistory(SESSION, { read: () => materializedHistory([]) });
      stream.restore(rows);
      stream.noteViewer();
      expect(reads).toEqual([]);
      const replay = stream.replay(SESSION);
      if (surface === "replay") return { first: replay, stream };
      expect(ids(replay.frames)).toEqual(["e:anchor"]);
      expect(reads).toEqual([]);
      return { first: await older(stream, replay.earlier), stream };
    };
    const { first: sizing } = await fixture(1, false);
    const padding = historyBytes - wireBytes(sizing.frames) + 1;
    const { first: control } = await fixture(padding, false);
    expect(ids(control.frames)).toEqual(["e:result", "e:filler"]);
    expect(wireBytes(control.frames)).toBe(historyBytes);
    expect(JSON.stringify(control.frames).length).toBeLessThan(historyBytes);

    const { first, stream } = await fixture(padding, true);
    expect(ids(first.frames)).toEqual(["e:filler"]);
    expect(wireBytes(first.frames)).toBe(wireBytes(control.frames.slice(1)));
    expect(reads).toEqual(["result"]);
    const next = await older(stream, first.earlier);
    expect(ids([...next.frames, ...first.frames])).toEqual(["e:result", "e:filler"]);
    expect(next.earlier).toBeUndefined();
    expect(messagesOf(next.frames)[0]).toMatchObject({
      backgroundJobs: [job],
      parts: [
        { type: "text", text: `${origin}:` },
        { type: "text", text: notice },
      ],
    });
    expect(messagesOf(next.frames)[0]).not.toHaveProperty("backgroundJobsTruncated");
    expect(wireBytes(next.frames)).toBe(
      wireBytes(control.frames.slice(0, 1)) + wireBytes({ backgroundJobs: [job] }) - 1
    );
  }
);

test.each(["complete", "oversized"])(
  "an oversized background fact list keeps whole jobs and a %s notice in the first frame",
  async (bodySize) => {
    const { published, stream } = recordingPublisher();
    const origin = "Fixture runtime — exact source";
    const notice = "Native output 🚀\n";
    const body = bodySize === "complete" ? notice : notice + "x".repeat(historyBytes);
    const jobs = Array.from({ length: 24 }, (_, index) => ({
      durationMs: index + 1,
      jobId: `bg_${index + 1}_${"界".repeat(8_192)}`,
      status: "completed" as const,
      toolName: "bash",
    }));
    const earlier = "界".repeat(170_000);
    stream.attachHistory(SESSION, { read: () => materializedHistory([]) });
    stream.record(
      SUBJECT,
      { content: earlier, id: "older", origin, role: "event", timestamp: 10 },
      false
    );
    stream.noteViewer();
    stream.setTurn(SUBJECT, { running: true, stoppable: true, turnId: "fixture" });
    stream.record(
      SUBJECT,
      {
        content: body,
        id: "big",
        origin,
        readBackgroundJobs: () => jobs,
        role: "event",
        timestamp: 11,
      },
      false
    );
    const replay = stream.replay(SESSION);
    expect(replay.frames.map(({ kind }) => kind)).toEqual(["message", "turn"]);
    const live = published.slice(-1);
    for (const frames of [live, replay.frames]) {
      expect(wireBytes(frames)).toBeLessThanOrEqual(historyBytes);
      expect(ids(frames)).toEqual(["e:big"]);
      const [message] = messagesOf(frames);
      expect(message).toMatchObject({
        backgroundJobs: jobs.slice(0, 21),
        backgroundJobsTruncated: true,
      });
      const [heading, words] = message?.parts ?? [];
      expect(heading).toEqual({ type: "text", text: `${origin}:` });
      expect(message?.parts).toHaveLength(2);
      if (words?.type !== "text") throw new Error("Expected the native notice");
      if (bodySize === "complete") expect(words.text).toBe(body);
      else {
        expect(words.text.startsWith(notice)).toBe(true);
        expect(words.text.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
        expect(words.text.split(AGENT_STREAM_TRUNCATION_SUFFIX)).toHaveLength(2);
        expect(wireBytes(frames)).toBe(historyBytes);
      }
    }
    const page = await older(stream, replay.earlier);
    expect(page.earlier).toBeUndefined();
    expect(ids([...page.frames, ...replay.frames])).toEqual(["e:older", "e:big"]);
    expect(messagesOf(page.frames)[0]?.parts).toEqual([
      { type: "text", text: `${origin}:` },
      { type: "text", text: earlier },
    ]);
  }
);

const headerBoundaryJob = {
  durationMs: 123,
  jobId: "bg_57",
  status: "completed",
  toolName: "bash",
} as const;
const headerBoundarySource = "Fixture runtime ⚙️";
const headerBoundaryStart = "Recorded output 🚀\n";
const headerBoundaryEnd = " END OF NOTICE";
const headerBoundaryTurn = { running: true, stoppable: true, turnId: "header-turn-0001" } as const;

function replayWithNotice(
  content: string,
  {
    clear = false,
    turn = true,
    typed = true,
    transcript = false,
  }: { clear?: boolean; turn?: boolean; typed?: boolean; transcript?: boolean } = {}
) {
  const notice: AgentStreamEvent = {
    content,
    id: "omp:turn-boundary",
    origin: headerBoundarySource,
    role: "event",
    timestamp: 11,
    ...(typed && { readBackgroundJobs: () => [headerBoundaryJob] }),
  };
  const earlier: AgentStreamEvent = {
    content: "Earlier record.",
    id: "older",
    origin: headerBoundarySource,
    role: "event",
    timestamp: 10,
  };
  const stream = publisher();
  stream.attachHistory(
    SESSION,
    { read: () => materializedHistory(transcript ? [earlier, notice] : [notice]) },
    () => transcript
  );
  if (clear) stream.replaceConversation(SUBJECT, undefined, undefined, false);
  stream.restore([notice]);
  stream.noteViewer();
  if (turn) stream.setTurn(SUBJECT, headerBoundaryTurn);
  return { replay: stream.replay(SESSION), stream };
}

test.each(["ring only", "with an earlier transcript record"])(
  "a standalone-fit native notice survives a replay header (%s)",
  async (mode) => {
    const sample = headerBoundaryStart + headerBoundaryEnd;
    const { replay: sizing } = replayWithNotice(sample, { turn: false });
    const padding = historyBytes - 3 - wireBytes(sizing.frames);
    const body = headerBoundaryStart + "x".repeat(padding) + headerBoundaryEnd;

    const { replay: standalone } = replayWithNotice(body, { turn: false });
    expect(wireBytes(standalone.frames)).toBe(524_285);
    const [complete] = messagesOf(standalone.frames);
    expect(complete?.parts[1]).toEqual({ type: "text", text: body });

    const { replay: oldShape } = replayWithNotice(body, { typed: false });
    expect(wireBytes(oldShape.frames)).toBe(historyBytes);
    expect(messagesOf(oldShape.frames)[0]?.parts[1]).toEqual({ type: "text", text: body });
    expect(wireBytes([standalone.frames[0], oldShape.frames.at(-1)])).toBe(524_381);

    const { replay, stream } = replayWithNotice(body, {
      transcript: mode === "with an earlier transcript record",
    });
    expect(wireBytes(replay.frames)).toBeLessThanOrEqual(historyBytes);
    expect(replay.frames.map(({ kind }) => kind)).toEqual(["turn"]);
    const page = await older(stream, replay.earlier);
    expect(ids(page.frames)).toEqual(["e:omp:turn-boundary"]);
    expect(messagesOf(page.frames)).toEqual([complete]);
    expect(wireBytes(page.frames)).toBe(524_285);
    expect(page.earlier).not.toBe(replay.earlier);
    if (mode === "ring only") {
      expect(page.earlier).toBeUndefined();
    } else {
      const olderPage = await older(stream, page.earlier);
      expect(ids(olderPage.frames)).toEqual(["e:older"]);
      expect(olderPage.earlier).toBeUndefined();
    }
  }
);

test("typed native replay distinguishes exact fit from a real overflow", async () => {
  const sample = headerBoundaryStart + headerBoundaryEnd;
  const { replay: bare } = replayWithNotice(sample, { turn: false });
  const { replay: headed } = replayWithNotice(sample);
  const roomWithTurn = historyBytes - wireBytes(headed.frames);
  const roomAlone = historyBytes - wireBytes(bare.frames);
  const noticeAt = (padding: number) =>
    headerBoundaryStart + "x".repeat(padding) + headerBoundaryEnd;
  const exact = noticeAt(roomWithTurn);
  const { replay: exactReplay } = replayWithNotice(exact);
  expect(wireBytes(exactReplay.frames)).toBe(historyBytes);
  expect(messagesOf(exactReplay.frames)[0]?.parts[1]).toEqual({ type: "text", text: exact });
  expect(exactReplay.earlier).toBeNull();

  for (const padding of [roomWithTurn + 1, roomAlone]) {
    const body = noticeAt(padding);
    const { replay, stream } = replayWithNotice(body);
    expect(replay.frames.map(({ kind }) => kind)).toEqual(["turn"]);
    const page = await older(stream, replay.earlier);
    expect(ids(page.frames)).toEqual(["e:omp:turn-boundary"]);
    expect(messagesOf(page.frames)[0]?.parts[1]).toEqual({ type: "text", text: body });
    expect(wireBytes(page.frames)).toBe(wireBytes(bare.frames) + padding);
    expect(page.earlier).toBeUndefined();
  }

  const overflow = noticeAt(roomAlone + 1);
  const { replay: bounded } = replayWithNotice(overflow);
  expect(wireBytes(bounded.frames)).toBe(historyBytes);
  expect(bounded.frames.map(({ kind }) => kind)).toEqual(["message", "turn"]);
  expect(messagesOf(bounded.frames)[0]?.backgroundJobs).toEqual([headerBoundaryJob]);
  const words = messagesOf(bounded.frames)[0]?.parts[1];
  if (words?.type !== "text") throw new Error("Expected the clipped native notice");
  expect(words.text.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  expect(overflow.startsWith(words.text.slice(0, -AGENT_STREAM_TRUNCATION_SUFFIX.length))).toBe(
    true
  );
  expect(bounded.earlier).toBeNull();
});

test("a history page uses all standalone bytes after a conversation clear", async () => {
  const sample = headerBoundaryStart + headerBoundaryEnd;
  const { replay: sizing } = replayWithNotice(sample, { clear: true });
  const sizedNotice = sizing.frames.find((frame) => frame.kind === "message");
  if (sizedNotice === undefined) throw new Error("Expected an observed typed frame to size");
  const padding = historyBytes - wireBytes([sizedNotice]);
  const body = headerBoundaryStart + "x".repeat(padding) + headerBoundaryEnd;
  const { replay, stream } = replayWithNotice(body, { clear: true });
  expect(replay.frames.map(({ kind }) => kind)).toEqual(["conversation-cleared", "turn"]);
  const page = await older(stream, replay.earlier);
  expect(ids(page.frames)).toEqual(["e:omp:turn-boundary"]);
  expect(wireBytes(page.frames)).toBe(historyBytes);
  expect(messagesOf(page.frames)[0]?.parts[1]).toEqual({ type: "text", text: body });
  expect(page.earlier).toBeUndefined();
});

test("an uninterrupted live view keeps a standalone-fit native notice when its timing stamp would clip it", () => {
  const stamp = 1_000;
  function sendNotice(padding: number) {
    const body = headerBoundaryStart + "x".repeat(padding) + headerBoundaryEnd;
    const { published, stream } = recordingPublisher();
    stream.attachHistory(SESSION, { read: () => materializedHistory([]) });
    stream.noteViewer();
    expect(stream.replay(SESSION)).toMatchObject({ earlier: null, frames: [] });
    const notice: AgentStreamEvent = {
      content: body,
      id: "omp:turn-boundary",
      origin: headerBoundarySource,
      readBackgroundJobs: () => [headerBoundaryJob],
      role: "event",
      timestamp: 11,
    };
    stream.record(SUBJECT, notice, false, undefined, "journal");
    expect(published).toHaveLength(1);
    const [frame] = published;
    if (frame?.kind !== "message") throw new Error("Expected the live native result");
    expect(frame.message.id).toBe("e:omp:turn-boundary");
    expect(frame.message.backgroundJobs).toEqual([headerBoundaryJob]);
    expect(frame.message.parts[0]).toEqual({
      text: `${headerBoundarySource}:`,
      type: "text",
    });
    const part = frame.message.parts[1];
    if (part?.type !== "text") throw new Error("Expected the recorded notice");
    return { body, frame, visible: part.text };
  }

  const sample = sendNotice(0);
  expect(sample.frame.publishedAt).toBe(stamp);
  const stampBytes = wireBytes({ publishedAt: stamp }) - 1;
  const exactStampedFit = historyBytes - wireBytes([sample.frame]);
  const standaloneFit = exactStampedFit + stampBytes;

  const stamped = sendNotice(exactStampedFit);
  expect(wireBytes([stamped.frame])).toBe(historyBytes);
  expect(stamped.frame.publishedAt).toBe(stamp);
  expect(stamped.visible).toBe(stamped.body);

  for (const padding of [exactStampedFit + 1, standaloneFit - 3, standaloneFit]) {
    const exact = sendNotice(padding);
    expect(exact.visible).toBe(exact.body);
    expect(exact.frame.publishedAt).toBeUndefined();
    expect(wireBytes([exact.frame])).toBe(historyBytes + padding - standaloneFit);
  }

  const oversized = sendNotice(standaloneFit + 1);
  expect(oversized.frame.publishedAt).toBe(stamp);
  expect(oversized.visible.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  expect(
    oversized.body.startsWith(oversized.visible.slice(0, -AGENT_STREAM_TRUNCATION_SUFFIX.length))
  ).toBe(true);
  expect(wireBytes([oversized.frame])).toBe(historyBytes);
});

test("the first watch of a replacement publisher can recover a turn it never recorded", async () => {
  const missed = assistant(3, "recorded while the previous publisher was unwatched");
  const previous = publisher();
  previous.attachHistory(SESSION, { read: () => undefined });
  previous.record(SUBJECT, missed, false);
  expect(previous.replay(SESSION)).toEqual({ frames: [], session_id: SESSION, v: 1 });

  const published: unknown[] = [];
  const next = new AgentStreamPublisher({
    now: () => 2_000,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
  });
  const transcript = [assistant(1, "old"), assistant(2, "held"), missed];
  next.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
  next.noteViewer();
  next.publishState(SUBJECT);
  const replay = next.replay(SESSION);
  expect(replay.unwatchedThrough).toBeGreaterThan(0);
  expect(published).toEqual([{ kind: "replay-needed", seq: replay.unwatchedThrough, v: 1 }]);
  expect(replay.frames).toEqual([]);
  expect(ids((await older(next, replay.earlier)).frames)).toEqual(["a1", "a2", "a3"]);
});

test("frame arrays accept exactly the byte cap, including brackets and any replay tail", () => {
  const entry = { at: 1, key: "t:tool" };
  const frame = {
    kind: "tool-result",
    result: { at: 1, isError: false, output: "", toolCallId: "tool", toolName: "tool" },
    seq: 2,
    v: 1,
  } satisfies AgentStreamFrame;
  const commands = { commands: [], kind: "commands", seq: 3, v: 1 } satisfies AgentStreamFrame;
  for (const tail of [[], [commands]]) {
    const bytes = encoder.encode(JSON.stringify([frame, ...tail])).length;
    const exact = {
      ...frame,
      result: { ...frame.result, output: "x".repeat(historyBytes - bytes) },
    };
    const kept = new HistoryFrames(tail);
    expect(kept.tryAdd(entry, exact)).toBe(true);
    expect(kept.tryAdd(entry, frame)).toBe(false);
    expect(kept.cut).toBe(true);
    expect(kept.first).toBe(entry);
    expect(kept.finish()).toEqual([exact, ...tail]);

    const cut = new HistoryFrames(tail);
    const over = { ...exact, result: { ...exact.result, output: `${exact.result.output}x` } };
    expect(cut.tryAdd(entry, over)).toBe(false);
    expect(cut.first).toBeUndefined();
    expect(cut.finish()).toEqual(tail);
  }
});

test("rows stamped in one millisecond cross the ring and page count cuts without missing or repeating an identity", async () => {
  const transcript = Array.from({ length: historyMessages * 2 + 9 }, (_, index) => ({
    content: [{ text: `output ${index}`, type: "text" }],
    role: "assistant",
    streamId: `a:response-${index}`,
    timestamp: 10,
  }));
  const initial = publisher();
  initial.attachHistory(SESSION, { read: () => materializedHistory(transcript) });
  initial.restore(transcript);
  initial.noteViewer();
  const live = publisher();
  live.attachHistory(SESSION, { read: () => materializedHistory(transcript) });
  for (const message of transcript) live.record(SUBJECT, message, false);
  live.noteViewer();

  const replay = live.replay(SESSION);
  expect(replay.frames).toHaveLength(historyMessages);
  expect(messagesOf(replay.frames)).toEqual(messagesOf(initial.replay(SESSION).frames));
  const page = await older(live, replay.earlier);
  expect(page.frames).toHaveLength(historyMessages);
  const first = await older(live, page.earlier);
  expect(first.frames).toHaveLength(9);
  expect(first.earlier).toBeUndefined();
  const all = messagesOf([...first.frames, ...page.frames, ...replay.frames]);
  expect(all.map(({ id }) => id)).toEqual(transcript.map(({ streamId }) => streamId));
  expect(all.map(({ at }) => at)).toEqual(transcript.map((_message, index) => 10 + index));
  const ties = all.map(({ historyTie }) => historyTie);
  expect(ties).toEqual(all.map(({ id }) => tieOf(`m:${id}`)));
  expect(ties.every(isAgentStreamHistoryTie)).toBe(true);
});

test("native stream IDs use a host's identity instead of its live or transcript clock", () => {
  const stream = publisher();
  const live = [
    { content: "repeat", role: "user", streamId: "u:row-1", timestamp: 2 },
    { ...assistant(3, "repeat"), streamId: "a:response-1" },
    { content: "repeat", role: "user", streamId: "u:row-2", timestamp: 4 },
    { ...assistant(5, "repeat"), streamId: "a:response-2" },
  ];
  const transcript = live.map((message) => ({ ...message, timestamp: message.timestamp + 10 }));
  stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) });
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
        return materializedHistory(transcript);
      },
    },
    () => true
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
  expect(page.frames[0]?.seq).toBe(AGENT_STREAM_TRANSCRIPT_SEQ);
  expect(page.frames[2]?.seq).toBeGreaterThan(AGENT_STREAM_TRANSCRIPT_SEQ);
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
  stream.attachHistory(SESSION, { read: () => materializedHistory([]) });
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
  const source = { read: () => materializedHistory(transcript) };
  stream.attachHistory(SESSION, source);
  stream.restore(transcript);
  stream.noteViewer();
  const replay = stream.replay(SESSION);
  const before = replay.earlier;
  if (typeof before !== "string") throw new Error("Expected an earlier cursor");
  expect(await stream.history("another-session", before)).toBeUndefined();
  const foreignReplay = stream.replay("another-session");
  expect(foreignReplay).not.toHaveProperty("earlier");
  expect(foreignReplay.frames[0]).toMatchObject({ kind: "message" });
  const foreignFrame = foreignReplay.frames[0];
  expect(foreignFrame?.kind === "message" && foreignFrame.message.historyTie).toBeUndefined();
  expect(await stream.history(SESSION, `${before}x`)).toBeUndefined();
  const other = publisher();
  other.attachHistory(SESSION, source);
  other.restore(transcript);
  other.noteViewer();
  expect(await other.history(SESSION, before)).toBeUndefined();

  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
  const last = before.slice(-1);
  const alias = alphabet.charAt(alphabet.indexOf(last) + 1);
  expect(alias).not.toBe("");
  expect(await stream.history(SESSION, `${before.slice(0, -1)}${alias}`)).toBeUndefined();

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
  const transcript: AgentStreamHistoryRead<AssistantMetadata, AssistantMessage> = {
    messages: Array.from({ length: historyMessages }, (_, index) => ({
      role: "assistant" as const,
      timestamp: index + 1,
    })),
    withMessageBodies: (use) =>
      use(async (raw) => {
        const at = raw.timestamp;
        hydrated.push(at);
        return assistant(at, "字".repeat(partChars));
      }),
  };
  stream.attachHistory(SESSION, { read: () => transcript }, () => true);
  stream.restore([assistant(historyMessages + 1, "live")]);
  stream.noteViewer();

  const page = await older(stream, stream.replay(SESSION).earlier);
  expect(page.frames.length).toBeGreaterThan(0);
  expect(page.earlier).toBeString();
  expect(hydrated).toHaveLength(page.frames.length + 1);
  expect(ids(page.frames).toReversed()).toEqual(hydrated.slice(0, -1).map((at) => `a${at}`));
  expect(page.frames.every((frame) => frame.seq === AGENT_STREAM_TRANSCRIPT_SEQ)).toBe(true);
});

test("a page whose bodies are being read cannot reply after the conversation is replaced", async () => {
  const stream = publisher();
  const reading = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const transcript: AgentStreamHistoryRead<AssistantMetadata, AssistantMessage> = {
    messages: [{ role: "assistant", timestamp: 1 }],
    withMessageBodies: (use) =>
      use(async () => {
        reading.resolve();
        await release.promise;
        return assistant(1, "old body");
      }),
  };
  const source = { read: () => transcript };
  stream.attachHistory(SESSION, source, () => true);
  stream.restore([assistant(2, "anchor")]);
  stream.noteViewer();
  const before = stream.replay(SESSION).earlier;
  if (typeof before !== "string") throw new Error("Expected an earlier cursor");

  const page = stream.history(SESSION, before);
  await settled("the history page to begin reading a message body", reading.promise);
  stream.resetConversation();
  stream.attachHistory(SESSION, source, () => true);
  release.resolve();
  expect(await page).toBeUndefined();
});

async function pagedBefore(
  stream: AgentStreamPublisher,
  earlier: string | null | undefined
): Promise<AgentStreamFrame[]> {
  const read: AgentStreamFrame[] = [];
  for (let before = earlier; typeof before === "string"; ) {
    const page = await older(stream, before);
    read.unshift(...page.frames);
    before = page.earlier;
  }
  return read;
}

test("a follow-up recorded after later turns takes the position after the newest turn, keeps its id, and replays after them", () => {
  const { published, stream } = recordingPublisher();
  stream.attachHistory(SESSION, { read: () => materializedHistory([]) });
  stream.noteViewer();
  stream.record(SUBJECT, user(60, "the request"), false);
  stream.record(SUBJECT, assistant(100, "working on it"), false);
  stream.record(SUBJECT, assistant(150, "done"), false);
  const followUp = user(65, "a follow-up queued during the run");
  stream.record(SUBJECT, followUp, true);
  stream.record(SUBJECT, followUp, false);
  stream.record(SUBJECT, user(66, "a second follow-up queued during the run"), false);
  stream.record(SUBJECT, user(160, "a later message"), false);

  expect(
    messagesOf(published)
      .slice(3)
      .map(({ at, historyTie, id }) => ({ at, historyTie, id }))
  ).toEqual([
    { at: 151, historyTie: tieOf("m:u65"), id: "u65" },
    { at: 151, historyTie: tieOf("m:u65"), id: "u65" },
    { at: 152, historyTie: tieOf("m:u66"), id: "u66" },
    { at: 160, historyTie: tieOf("m:u160"), id: "u160" },
  ]);
  const replayed = messagesOf(stream.replay(SESSION).frames);
  expect(replayed.map(({ id }) => id)).toEqual(["u60", "a100", "a150", "u65", "u66", "u160"]);
  expect(replayed.map(({ at }) => at)).toEqual([60, 100, 150, 151, 152, 160]);
});

test("a restore seeds the newest turn, which outlives the ring, and a page from the transcript gives a moved message the position live gave it", async () => {
  const { published, stream } = recordingPublisher();
  const transcript: unknown[] = [
    user(60, "the request"),
    assistant(100, "working on it"),
    assistant(150, "done"),
  ];
  stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) });
  stream.restore(transcript);
  stream.noteViewer();
  const write = (message: unknown) => {
    transcript.push(message);
    stream.record(SUBJECT, message, false);
  };
  write(user(65, "a follow-up queued during the run"));
  const later = Array.from({ length: historyMessages }, (_, index) =>
    assistant(200 + index, "a later turn")
  );
  for (const turn of later) write(turn);
  write(user(70, "a follow-up queued before the ring evicted every turn it follows"));

  const live = messagesOf(published);
  expect(live.find(({ id }) => id === "u65")?.at).toBe(151);
  expect(live.at(-1)).toMatchObject({ at: 200 + historyMessages, id: "u70" });
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).not.toContain("u65");
  const all = messagesOf([...(await pagedBefore(stream, replay.earlier)), ...replay.frames]);
  expect(all.map(({ id }) => id)).toEqual([
    "u60",
    "a100",
    "a150",
    "u65",
    ...later.map(({ timestamp }) => `a${timestamp}`),
    "u70",
  ]);
  expect(all.find(({ id }) => id === "u65")?.at).toBe(151);
});

async function everyRecord(stream: AgentStreamPublisher): Promise<{ at: number; id: string }[]> {
  const replay = stream.replay(SESSION);
  return [...(await pagedBefore(stream, replay.earlier)), ...replay.frames].flatMap((frame) => {
    if (frame.kind === "message") return [{ at: frame.message.at, id: frame.message.id }];
    if (frame.kind === "tool-result") {
      return [{ at: frame.result.at, id: `t:${frame.result.toolCallId}` }];
    }
    return [];
  });
}

function compacted(): { cut: number; transcript: unknown[] } {
  const transcript: unknown[] = [
    user(60, "the request"),
    assistant(100, "working on it"),
    assistant(150, "done"),
  ];
  const cut = transcript.length;
  transcript.push(user(120, "a follow-up queued during the run"));
  return { cut, transcript };
}

function restoredAfterCut(
  transcript: unknown[],
  cut: number,
  whole: () => Iterable<unknown> | undefined = () => transcript
): { published: AgentStreamFrame[]; stream: AgentStreamPublisher } {
  const { published, stream } = recordingPublisher();
  stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
  stream.restore(transcript.slice(cut), undefined, whole);
  return { published, stream };
}

test.each([
  ["a ring with room", 0],
  ["a full ring", historyMessages],
])(
  "a restore after a compaction's cut shows every written turn once, in the order the session wrote it, as a restart does (%s)",
  async (_ring, laterTurns) => {
    const { cut, transcript } = compacted();
    const { published, stream } = restoredAfterCut(transcript, cut);
    stream.noteViewer();
    const write = (message: unknown) => {
      transcript.push(message);
      stream.record(SUBJECT, message, false);
    };
    write(user(65, "a second follow-up queued during the run"));
    const later = Array.from({ length: laterTurns }, (_, index) =>
      assistant(200 + index, "a later turn")
    );
    for (const turn of later) write(turn);

    const expected = [
      { at: 60, id: "u60" },
      { at: 100, id: "a100" },
      { at: 150, id: "a150" },
      { at: 151, id: "u120" },
      { at: 152, id: "u65" },
      ...later.map(({ timestamp }) => ({ at: timestamp, id: `a${timestamp}` })),
    ];
    expect(await everyRecord(stream)).toEqual(expected);
    expect(messagesOf(published).map(({ at, id }) => ({ at, id }))).toEqual(expected.slice(4));
    const restarted = restoredAfterCut(transcript, cut).stream;
    restarted.noteViewer();
    expect(await everyRecord(restarted)).toEqual(expected);
  },
  210_000
);

test("a tool result behind the cut stays readable, where the transcript wrote it before the turn a restore moved", async () => {
  const { cut, transcript } = compacted();
  transcript.splice(cut, 0, {
    content: [{ text: "output", type: "text" }],
    role: "toolResult",
    timestamp: 170,
    toolCallId: "call-1",
    toolName: "read",
  });
  const { stream } = restoredAfterCut(transcript, cut + 1);
  stream.noteViewer();
  const answer = assistant(200, "the answer");
  transcript.push(answer);
  stream.record(SUBJECT, answer, false);

  expect(await everyRecord(stream)).toEqual([
    { at: 60, id: "u60" },
    { at: 100, id: "a100" },
    { at: 150, id: "a150" },
    { at: 170, id: "t:call-1" },
    { at: 171, id: "u120" },
    { at: 200, id: "a200" },
  ]);
});

test("a restore after a compaction's cut while a viewer watches places the turns before anything shows them", async () => {
  const { cut, transcript } = compacted();
  const { published, stream } = recordingPublisher();
  stream.noteViewer();
  stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
  stream.restore(transcript.slice(cut), undefined, () => transcript);
  expect(stream.watched).toBe(true);
  const followUp = user(65, "a second follow-up queued during the run");
  transcript.push(followUp);
  stream.record(SUBJECT, followUp, false);

  expect(messagesOf(published).map(({ at, id }) => ({ at, id }))).toEqual([{ at: 152, id: "u65" }]);
  expect(await everyRecord(stream)).toEqual([
    { at: 60, id: "u60" },
    { at: 100, id: "a100" },
    { at: 150, id: "a150" },
    { at: 151, id: "u120" },
    { at: 152, id: "u65" },
  ]);
});

test("a viewer is armed only once the whole transcript can be read, and is never shown a place it would change", async () => {
  const { cut, transcript } = compacted();
  let readable = false;
  const { published, stream } = restoredAfterCut(transcript, cut, () =>
    readable ? transcript : undefined
  );
  stream.noteViewer();
  expect(stream.watched).toBe(false);
  expect(stream.replay(SESSION)).toEqual({ frames: [], session_id: SESSION, v: 1 });
  const followUp = user(65, "a second follow-up queued during the run");
  transcript.push(followUp);
  stream.record(SUBJECT, followUp, false);
  stream.record(
    SUBJECT,
    { content: "ls\n\nThe command printed nothing.", role: "user", tag: "send", timestamp: 300 },
    false,
    "send",
    undefined,
    false
  );
  expect(published).toEqual([]);

  readable = true;
  stream.noteViewer();
  expect(stream.watched).toBe(true);
  const late = user(70, "a third follow-up queued during the run");
  transcript.push(late);
  stream.record(SUBJECT, late, false);
  expect(messagesOf(published).map(({ at, id }) => ({ at, id }))).toEqual([{ at: 153, id: "u70" }]);
  expect(await everyRecord(stream)).toEqual([
    { at: 60, id: "u60" },
    { at: 100, id: "a100" },
    { at: 150, id: "a150" },
    { at: 151, id: "u120" },
    { at: 152, id: "u65" },
    { at: 153, id: "u70" },
    { at: 299.5, id: "u300:send" },
  ]);

  readable = false;
  stream.resetConversation();
  stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
  stream.restore(transcript.slice(cut), undefined, () => (readable ? transcript : undefined));
  expect(stream.watched).toBe(false);
  expect(stream.replay(SESSION)).toEqual({ frames: [], session_id: SESSION, v: 1 });
  readable = true;
  stream.noteViewer();
  expect(await everyRecord(stream)).toEqual([
    { at: 60, id: "u60" },
    { at: 100, id: "a100" },
    { at: 150, id: "a150" },
    { at: 151, id: "u120" },
    { at: 152, id: "u65" },
    { at: 153, id: "u70" },
  ]);
});

function longCompacted(count: number): { cut: number; reads: () => number; transcript: unknown[] } {
  let reads = 0;
  const older = olderEvents(count, 5, () => {
    reads += 1;
  });
  const { cut, transcript } = compacted();
  return { cut: count + cut, reads: () => reads, transcript: [...older, ...transcript] };
}

const placesOf = (frames: readonly AgentStreamFrame[]) =>
  messagesOf(frames).map(({ at, id }) => ({ at, id }));

test("the first watch after a partial restore of a long transcript reads it in slices of the event loop, and arms the ring once the read ends", async () => {
  const { cut, reads, transcript } = longCompacted(20_000);
  const { published, stream } = restoredAfterCut(transcript, cut);
  stream.noteViewer();
  expect(reads()).toBeLessThan(20_000);
  expect(stream.watched).toBe(false);

  await until("the read of the whole transcript arms the ring", () => stream.watched);
  expect(reads()).toBe(20_000);
  expect(published.map(({ kind }): string => kind)).toEqual(["replay-needed"]);
});

test("records and a second watch during a sliced read of the whole transcript put nothing on the wire, and the replay and the first frame after it carry the order that read gives", async () => {
  const { cut, reads, transcript } = longCompacted(20_000);
  const { published, stream } = restoredAfterCut(transcript, cut, () => [...transcript]);
  const write = (message: unknown) => {
    transcript.push(message);
    stream.record(SUBJECT, message, false);
  };
  stream.noteViewer();
  write(user(65, "a second follow-up queued during the run"));
  stream.noteViewer();
  expect(stream.watched).toBe(false);
  expect(stream.replay(SESSION).frames).toEqual([]);
  expect(published).toEqual([]);

  await until("the read of the whole transcript arms the ring", () => stream.watched);
  expect(reads()).toBe(20_000);
  expect(messagesOf(published)).toEqual([]);
  write(user(70, "a third follow-up queued during the run"));

  const reference = restoredAfterCut(transcript, cut).stream;
  reference.noteViewer();
  await until("the reference's read arms its ring", () => reference.watched);
  const order = placesOf(reference.replay(SESSION).frames);
  expect(order.map(({ id }) => id).slice(-3)).toEqual(["u120", "u65", "u70"]);
  expect(placesOf(stream.replay(SESSION).frames)).toEqual(order);
  expect(placesOf(published)).toEqual(order.slice(-1));
});

test("a restore while a viewer watches, whose read of the whole transcript takes more than a slice, shows nothing until the read ends and then tells the viewer to replay the order it gives", async () => {
  const { cut, transcript } = longCompacted(20_000);
  const { published, stream } = recordingPublisher();
  stream.noteViewer();
  stream.resetConversation();
  stream.replaceConversation(SUBJECT, undefined, undefined, false);
  stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
  stream.restore(transcript.slice(cut), undefined, () => [...transcript]);
  const sent = published.length;
  expect(stream.watched).toBe(false);
  expect(stream.replay(SESSION).frames).toEqual([]);

  await until("the read of the whole transcript arms the ring again", () => stream.watched);
  const reference = restoredAfterCut(transcript, cut).stream;
  reference.noteViewer();
  await until("the reference's read arms its ring", () => reference.watched);
  const order = placesOf(reference.replay(SESSION).frames);
  const atArm = published.slice(sent);
  expect(atArm.map(({ kind }): string => kind)).toContain("replay-needed");
  expect(atArm.map(({ kind }): string => kind)).toContain("conversation-cleared");
  expect(placesOf(atArm)).toEqual(order);
  expect(placesOf(stream.replay(SESSION).frames)).toEqual(order);
});

test("a restore that arms the ring and publishes the replacement itself says so, and one of a ring watched through it leaves the replacement to its caller", () => {
  let now = 1_000;
  const published: AgentStreamFrame[] = [];
  const stream = new AgentStreamPublisher({
    now: () => now,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
  });
  const replacements = () => published.filter(({ kind }) => kind === "conversation-cleared");
  const move = (lapse = false) => {
    const { cut, transcript } = compacted();
    stream.resetConversation();
    stream.replaceConversation(SUBJECT, undefined, undefined, false);
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    return stream.restore(transcript.slice(cut), undefined, () => {
      if (lapse) now += AGENT_STREAM_WATCH_TTL_MS;
      return transcript;
    });
  };

  const long = longCompacted(20_000);
  stream.attachHistory(SESSION, { read: () => materializedHistory(long.transcript) }, () => true);
  expect(stream.restore(long.transcript.slice(long.cut), undefined, () => long.transcript)).toBe(
    false
  );
  stream.noteViewer();
  expect(stream.watched).toBe(false);
  expect(move()).toBe(true);
  expect(stream.watched).toBe(true);
  expect(replacements()).toHaveLength(1);

  expect(move()).toBe(false);
  expect(replacements()).toHaveLength(1);

  expect(move(true)).toBe(true);
  expect(stream.watched).toBe(true);
  expect(replacements()).toHaveLength(2);
});

test("a report recorded after a partial restore's walk stands above the reports the walk placed, at an `at` no other row holds", async () => {
  const { cut, transcript } = compacted();
  const { published, stream } = restoredAfterCut(transcript, cut);
  const report = (tag: string) =>
    stream.record(
      SUBJECT,
      { content: `ls\n\n${tag}`, role: "user", tag, timestamp: 100 },
      false,
      tag,
      undefined,
      false
    );
  report("first");
  report("second");
  stream.noteViewer();
  report("third");

  const rows = await everyRecord(stream);
  expect(rows.map(({ id }) => id)).toEqual([
    "u60",
    "a100",
    "a150",
    "u120",
    "u100:first",
    "u100:second",
    "u100:third",
  ]);
  expect(new Set(rows.map(({ at }) => at)).size).toBe(rows.length);
  expect(messagesOf(published).map(({ at, id }) => ({ at, id }))).toEqual(rows.slice(-1));
});

function sameMillisecondRun() {
  return Array.from({ length: historyMessages * 2 + 7 }, (_, index) => ({
    content: `row ${index}`,
    id: `run-${index}`,
    origin: "Oh My Pi",
    role: "event",
    timestamp: 50,
  }));
}

async function readAcrossTwoEdges(stream: AgentStreamPublisher) {
  const replay = stream.replay(SESSION);
  expect(messagesOf(replay.frames)).toHaveLength(historyMessages);
  const page = await older(stream, replay.earlier);
  expect(messagesOf(page.frames)).toHaveLength(historyMessages);
  const first = await older(stream, page.earlier);
  expect(messagesOf(first.frames)).toHaveLength(7);
  expect(first.earlier).toBeUndefined();
  return messagesOf([...first.frames, ...page.frames, ...replay.frames]);
}

test.each(["restored from the journal", "committed live"])(
  "a page edge inside a run of rows stamped in one millisecond brings each row once, a millisecond after the row before it (%s)",
  async (fill) => {
    const run = sameMillisecondRun();
    const stream = new AgentStreamPublisher({
      journalOrder: true,
      now: () => 1_000,
      publish: () => undefined,
    });
    stream.attachHistory(SESSION, { read: () => materializedHistory(run) });
    if (fill === "committed live") {
      for (const row of run) stream.record(SUBJECT, row, false, undefined, "journal");
    } else {
      stream.restore(run);
    }
    stream.noteViewer();

    const shown = await readAcrossTwoEdges(stream);
    const ids = run.map(({ id }) => `e:${id}`);
    expect(shown.map(({ id }) => id)).toEqual(ids);
    expect(shown.map(({ at }) => at)).toEqual(run.map((_row, index) => 50 + index));
    expect(shown.toSorted(compareAgentStreamHistoryPosition).map(({ id }) => id)).toEqual(ids);
  },
  210_000
);

test("a page edge inside a run of rows its host placed itself brings each row once, at the place the host gave it", async () => {
  const run = sameMillisecondRun();
  const stream = publisher();
  const transcript = run.map((row, index) => ({ ...row, timestamp: 50 + index }));
  stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) });
  for (const [index, row] of run.entries()) {
    stream.record(SUBJECT, row, false, undefined, { at: 50 + index });
  }
  stream.noteViewer();

  const shown = await readAcrossTwoEdges(stream);
  const ids = run.map(({ id }) => `e:${id}`);
  expect(shown.map(({ id }) => id)).toEqual(ids);
  expect(shown.map(({ at }) => at)).toEqual(run.map((_row, index) => 50 + index));
  expect(shown.toSorted(compareAgentStreamHistoryPosition).map(({ id }) => id)).toEqual(ids);
});

test("a redraw of a transcript-page result the ring no longer holds goes out again under a new seq, and unknown call keys read nothing", async () => {
  let status: "completed" | "in_progress" = "in_progress";
  const published: AgentStreamFrame[] = [];
  const stream = new AgentStreamPublisher({
    describeTools: {
      call: () => undefined,
      result: () => (status === "completed" ? { endedAt: 900, status } : { status }),
    },
    now: () => 1_000,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
  });
  const call = {
    content: [{ arguments: { command: "make" }, id: "call-1", name: "bash", type: "toolCall" }],
    role: "assistant",
    timestamp: 1,
  };
  const result = {
    content: [{ text: "running in the background", type: "text" }],
    role: "toolResult",
    timestamp: 2,
    toolCallId: "call-1",
    toolName: "bash",
  };
  const later = Array.from({ length: historyMessages }, (_, index) =>
    assistant(10 + index, `later ${index}`)
  );
  const transcript = [call, result, ...later];
  let reads = 0;
  stream.attachHistory(SESSION, {
    read: () => {
      reads += 1;
      return materializedHistory(transcript);
    },
  });
  for (const message of transcript) stream.record(SUBJECT, message, false);
  stream.noteViewer();
  const replay = stream.replay(SESSION);
  const resultsOf = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame] : []));
  expect(resultsOf(replay.frames)).toEqual([]);
  const [paged] = resultsOf((await older(stream, replay.earlier)).frames);
  expect(paged?.result).toMatchObject({ status: "in_progress", toolCallId: "call-1" });

  const paging = reads;
  stream.redrawResult(SUBJECT, "running-call");
  stream.redrawResult(SUBJECT, "child-job");
  expect(reads).toBe(paging);
  status = "completed";
  stream.redrawResult(SUBJECT, "call-1");
  await until("the redrawn result", () => resultsOf(published).length > 0);
  const [redrawn, ...more] = resultsOf(published);
  expect(more).toEqual([]);
  expect(redrawn?.result).toEqual({ ...paged?.result, endedAt: 900, status: "completed" });
  expect(redrawn?.seq).toBeGreaterThan(Math.max(...replay.frames.map(({ seq }) => seq)));
  expect(reads).toBe(paging + 1);
});

test("a redraw of a result a watching viewer was sent and the ring then dropped reads it once and sends it again under a new seq", async () => {
  let status: "completed" | "in_progress" = "in_progress";
  const published: AgentStreamFrame[] = [];
  const stream = new AgentStreamPublisher({
    describeTools: {
      call: () => undefined,
      result: () => (status === "completed" ? { endedAt: 900, status } : { status }),
    },
    now: () => 1_000,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
  });
  const call = {
    content: [{ arguments: { command: "make" }, id: "call-1", name: "bash", type: "toolCall" }],
    role: "assistant",
    timestamp: 1,
  };
  const result = {
    content: [{ text: "running in the background", type: "text" }],
    role: "toolResult",
    timestamp: 2,
    toolCallId: "call-1",
    toolName: "bash",
  };
  const transcript: unknown[] = [call, result];
  let reads = 0;
  stream.attachHistory(SESSION, {
    read: () => {
      reads += 1;
      return materializedHistory(transcript);
    },
  });
  stream.noteViewer();
  const resultsOf = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame] : []));
  for (const message of transcript) stream.record(SUBJECT, message, false);
  const [sent] = resultsOf(published);
  expect(sent?.result).toMatchObject({ status: "in_progress", toolCallId: "call-1" });
  for (let index = 0; index <= historyMessages; index += 1) {
    const later = assistant(10 + index, `later ${index}`);
    transcript.push(later);
    stream.record(SUBJECT, later, false);
  }
  expect(resultsOf(stream.replay(SESSION).frames)).toEqual([]);

  status = "completed";
  stream.redrawResult(SUBJECT, "call-1");
  await until("the redrawn result", () => resultsOf(published).length > 1);
  const [, redrawn, ...more] = resultsOf(published);
  expect(more).toEqual([]);
  expect(redrawn?.result).toEqual({ ...sent?.result, endedAt: 900, status: "completed" });
  expect(redrawn?.seq).toBeGreaterThan(Math.max(...published.map(({ seq }) => seq).slice(0, -1)));
  expect(reads).toBe(1);
});

test.each(["watching", "watch lapsed"] as const)(
  "a result read from a ring page before deferred ordering drops it is redrawn from one history read (%s)",
  async (watch) => {
    let status: "completed" | "in_progress" = "in_progress";
    let now = 1_000;
    let reads = 0;
    const published: AgentStreamFrame[] = [];
    const stream = new AgentStreamPublisher({
      describeTools: {
        call: () => undefined,
        result: () => (status === "completed" ? { endedAt: 900, status } : { status }),
      },
      now: () => now,
      publish: (_subject, payload) => published.push(JSON.parse(payload)),
    });
    const call = {
      content: [{ arguments: { command: "make" }, id: "call-1", name: "bash", type: "toolCall" }],
      role: "assistant",
      timestamp: 1,
    };
    const result = {
      content: [{ text: "running in the background", type: "text" }],
      role: "toolResult",
      timestamp: 2,
      toolCallId: "call-1",
      toolName: "bash",
    };
    const later = Array.from({ length: 11 }, (_, index) =>
      assistant(10 + index, "界".repeat(partChars))
    );
    const transcript = [call, result, assistant(3, "outside the restored context"), ...later];
    stream.attachHistory(SESSION, {
      read: () => {
        reads += 1;
        return materializedHistory(transcript);
      },
    });
    stream.restore([call, result, ...later]);
    stream.noteViewer();
    const resultsOf = (frames: readonly AgentStreamFrame[]) =>
      frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame] : []));
    const replay = stream.replay(SESSION);
    expect(resultsOf(replay.frames)).toEqual([]);
    const [paged] = resultsOf((await older(stream, replay.earlier)).frames);
    expect(paged?.result).toMatchObject({ status: "in_progress", toolCallId: "call-1" });
    expect(reads).toBe(0);
    stream.restore(later.slice(-1), undefined, () => transcript);
    expect(resultsOf(stream.replay(SESSION).frames)).toEqual([]);

    status = "completed";
    if (watch === "watch lapsed") {
      const before = stream.replay(SESSION);
      now += AGENT_STREAM_WATCH_TTL_MS;
      stream.redrawResult(SUBJECT, "running-call");
      stream.noteViewer();
      expect(stream.replay(SESSION).unwatchedThrough).toBe(before.unwatchedThrough);
      now += AGENT_STREAM_WATCH_TTL_MS;
      stream.redrawResult(SUBJECT, "call-1");
      expect(reads).toBe(0);
      expect(published).toEqual([]);
      stream.noteViewer();
      stream.publishState(SUBJECT);
      const after = stream.replay(SESSION);
      expect(after.unwatchedThrough).toBeGreaterThan(before.unwatchedThrough ?? 0);
      const notices: unknown[] = published;
      expect(notices).toEqual([{ kind: "replay-needed", seq: after.unwatchedThrough, v: 1 }]);
    }
    stream.redrawResult(SUBJECT, "call-1");
    await until("the redrawn result", () => resultsOf(published).length > 0);
    const [redrawn, ...more] = resultsOf(published);
    expect(more).toEqual([]);
    expect(redrawn?.result).toEqual({ ...paged?.result, endedAt: 900, status: "completed" });
    expect(redrawn?.seq).toBeGreaterThan(Math.max(...replay.frames.map(({ seq }) => seq)));
    expect(reads).toBe(1);
  }
);

test("a result the ring drops again counts as the newest outside the ring, so its redraw still reads it after thousands of older results are forgotten", async () => {
  let reads = 0;
  const { published, stream } = recordingPublisher();
  const result = (id: string, timestamp: number) => ({
    content: [{ text: "running in the background", type: "text" }],
    role: "toolResult",
    timestamp,
    toolCallId: id,
    toolName: "bash",
  });
  const transcript: unknown[] = [];
  stream.attachHistory(SESSION, {
    read: () => {
      reads += 1;
      return materializedHistory(transcript);
    },
  });
  const write = (message: unknown) => {
    transcript.push(message);
    stream.record(SUBJECT, message, false);
  };
  write({ ...result("again", 0), content: [{ text: "older output", type: "text" }] });
  write(result("again", 1));
  for (let index = 0; index < 3_000; index += 1) write(result(`older-${index}`, 2 + index));
  stream.record(SUBJECT, result("again", 3_002), false);
  for (let index = 0; index < 3_000; index += 1) write(result(`newer-${index}`, 3_003 + index));
  stream.noteViewer();

  stream.redrawResult(SUBJECT, "older-0");
  expect(reads).toBe(0);
  stream.redrawResult(SUBJECT, "again");
  expect(reads).toBe(1);
  const resultsOf = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame] : []));
  await until("the redrawn result", () => resultsOf(published).length > 0);
  expect(resultsOf(published).map(({ result }) => result.toolCallId)).toEqual(["again"]);
  expect(resultsOf(published)[0]?.result).toMatchObject({
    at: 1,
    output: "running in the background",
  });
});
