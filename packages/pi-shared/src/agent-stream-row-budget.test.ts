import { expect, test } from "bun:test";
import { setImmediate } from "node:timers/promises";
import { AGENT_STREAM_LIMITS, agentStreamFramesSubject } from "@legion/contracts";
import {
  type AssistantMessage,
  assistant,
  ids,
  materializedHistory,
  older,
  SESSION,
} from "../test/history-pages";
import * as agentStream from "./agent-stream";
import { historyCursor } from "./agent-stream-history";

const SUBJECT = agentStreamFramesSubject(SESSION);
const SECRET = new Uint8Array(32);
const { historyBytes, partChars } = AGENT_STREAM_LIMITS;
const { AGENT_STREAM_RING_BYTES, ROW_FIXED_BYTES } = agentStream as typeof agentStream & {
  readonly AGENT_STREAM_RING_BYTES?: number;
  readonly ROW_FIXED_BYTES?: number;
};

type Publisher = agentStream.AgentStreamPublisher & {
  readonly retainedBytes?: number;
  retainedRows?(): Iterable<{ readonly key: string; readonly bytes: number }>;
  commitBatch?(
    subject: string,
    messages: readonly unknown[],
    dispatchIdOf: (message: unknown) => undefined
  ): void;
};

function publisher(ringBytes: number, journalOrder = true): Publisher {
  const deps = {
    journalOrder,
    now: () => 1_000,
    publish: () => undefined,
    ringBytes,
    transcriptSources: () => ({ kind: "none" as const }),
  };
  return new agentStream.AgentStreamPublisher(deps);
}

interface IdentifiedReply extends AssistantMessage {
  readonly streamId: string;
}

function row(streamId: string, timestamp: number, text: string): IdentifiedReply {
  return { ...assistant(timestamp, text), streamId };
}

function charge(key: string, bodyBytes: number): number {
  return bodyBytes + 2 * (key.length + 43) + (ROW_FIXED_BYTES ?? 128);
}

function replyCharge({ content, streamId }: IdentifiedReply): number {
  const body = { id: streamId, role: "assistant", parts: content };
  return charge(`m:${streamId}`, Buffer.byteLength(JSON.stringify(body)));
}

function expectRetainedBytes(
  stream: Publisher,
  heldPictureBytes: number,
  step: string,
  pictureStateBytes = 0
): void {
  const rows = stream.retainedRows?.();
  expect(rows, step).toBeDefined();
  if (rows === undefined) return;
  const rowBytes = Array.from(rows, ({ key, bytes }) => charge(key, bytes));
  const total = rowBytes.reduce((sum, bytes) => sum + bytes, heldPictureBytes + pictureStateBytes);
  expect(stream.retainedBytes, step).toBe(total);
}

function start(stream: Publisher, transcript: readonly unknown[] = []): void {
  stream.attachHistory(
    SESSION,
    { read: () => materializedHistory(transcript) },
    () => false,
    SECRET
  );
  stream.replaceConversation(SUBJECT, undefined, undefined, false);
  stream.noteViewer();
}

function journal(stream: Publisher, message: unknown, dispatchMessageId?: string): void {
  stream.record(SUBJECT, message, false, dispatchMessageId, "journal");
}

test("T4 evicts only the oldest row at one byte over budget and pages it from the transcript", async () => {
  const oldest = row("first-é", 1, "A\nline");
  const messages = [oldest, row("middle-雪", 2, "B"), row("last", 3, "C")];
  const sum = messages.reduce((bytes, message) => bytes + replyCharge(message), 0);
  const expectedIds = messages.map(({ streamId }) => streamId);
  const exact = publisher(sum);
  const over = publisher(sum - 1);
  for (const stream of [exact, over]) {
    start(stream, messages);
    for (const message of messages) journal(stream, message);
  }

  expect(ids(exact.replay(SESSION).frames)).toEqual(expectedIds);
  expect(exact.replay(SESSION).earlier).toBeNull();
  const replay = over.replay(SESSION);
  expect(ids(replay.frames)).toEqual(expectedIds.slice(1));
  const page = await older(over, replay.earlier);
  expect(ids(page.frames)).toEqual(["first-é"]);
  expect(page.frames[0]).toMatchObject({ kind: "message", seq: 1 });
  expect(page.frames[0]).not.toHaveProperty("conversationSeq");
  expect(exact.retainedBytes).toBe(sum);
  expect(over.retainedBytes).toBe(sum - replyCharge(oldest));
  expect(AGENT_STREAM_RING_BYTES).toBe(4 * historyBytes);
});

test("T4 refuses one row independently of frame fitting and reports it if no transcript can page it", async () => {
  const olderRow = row("older-fit", 0, "paged with the refused row");
  const large = row("oversized-for-ring", 1, "a".repeat(1_000));
  const tail = row("tail", 2, "tail");
  const budget = replyCharge(large) - 1;
  const withHistory = publisher(budget);
  start(withHistory, [olderRow, large, tail]);
  journal(withHistory, olderRow);
  journal(withHistory, large);
  journal(withHistory, tail);
  expect(ids(withHistory.replay(SESSION).frames)).toEqual(["tail"]);
  const page = await older(withHistory, withHistory.replay(SESSION).earlier);
  expect(ids(page.frames)).toEqual(["older-fit", "oversized-for-ring"]);

  const failed: string[] = [];
  const withoutHistory = new agentStream.AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    failed: (_error, work) => failed.push(work),
    ringBytes: budget,
    transcriptSources: () => ({ kind: "none" }),
  });
  withoutHistory.noteViewer();
  journal(withoutHistory, large);
  expect(failed).toEqual(["row-over-budget"]);
  expect(withoutHistory.retained().rows.count).toBe(0);
});

function generator(seed: number): () => number {
  let state = seed;
  return () => {
    state = (Math.imul(state, 1_664_525) + 1_013_904_223) >>> 0;
    return state;
  };
}

test("T5 keeps the running byte total exact through 2,000 seeded operations", async () => {
  const large = Buffer.alloc(2_048, 0x61).toString();
  const budget = 2 * replyCharge(row("evict-2", 2, large));
  const withOrder = publisher(budget, true);
  const withoutOrder = publisher(budget, false);
  start(withoutOrder);

  const image = {
    content: [{ data: "AQID", mimeType: "image/png", type: "image" }],
    role: "assistant",
    streamId: "with-picture",
    timestamp: 1,
  };
  start(withOrder, [image]);
  withOrder.record(SUBJECT, image, false);
  const pictureLayout = agentStream.ROW_ARRAY_BYTES + agentStream.ROW_PICTURE_STATE_BYTES + 1;
  expectRetainedBytes(withOrder, 3, "before the picture commits", pictureLayout);
  expect(typeof ROW_FIXED_BYTES).toBe("number");
  journal(withOrder, image);
  const pictured = withOrder.replay(SESSION).frames.find((frame) => frame.kind === "message");
  const cursor = pictured?.kind === "message" ? pictured.message.images?.[0]?.cursor : undefined;
  if (cursor === undefined) throw new Error("The journalled picture has no cursor");
  expect(await withOrder.history(SESSION, cursor)).toBeDefined();
  expectRetainedBytes(withOrder, 0, "after the picture is verified", pictureLayout);
  withOrder.replaceConversation(SUBJECT, undefined, undefined, false);
  expectRetainedBytes(withOrder, 0, "after clearing the pictured row");

  withOrder.record(SUBJECT, row("live", 1, "streaming"), true);
  expect(Array.from(withOrder.retainedRows?.() ?? [])).toMatchObject([{ key: "m:live", bytes: 0 }]);
  expectRetainedBytes(withOrder, 0, "while a live row has no stored body");
  withOrder.replaceConversation(SUBJECT, undefined, undefined, false);

  for (const timestamp of [2, 3, 4]) {
    journal(withOrder, row(`evict-${timestamp}`, timestamp, large));
    expectRetainedBytes(withOrder, 0, `eviction setup row ${timestamp}`);
  }
  expect(ids(withOrder.replay(SESSION).frames)).toEqual(["evict-3", "evict-4"]);

  const next = generator(0x3530);
  const operations = [
    "live start",
    "live update",
    "message end",
    "journal commit",
    "changed Dispatch id",
    "positioned record",
    "supersede",
    "reposition",
    "restore with journal order",
    "restore without journal order",
    "backfill",
    "clear",
  ] as const;
  const selected = new Set<string>();
  for (let step = 0; step < 2_000; step += 1) {
    const timestamp = 10 + step * 4;
    const text = Buffer.alloc(8 + (next() >>> 24), 0x61 + (step % 26)).toString();
    const entry = row(`reply-${step % 2 === 0 ? "é" : "雪"}-${step}`, timestamp, text);
    const operation = operations[(next() >>> 16) % operations.length];
    if (operation === undefined) throw new Error("Expected an operation");
    selected.add(operation);
    const stream = operation === "restore without journal order" ? withoutOrder : withOrder;
    switch (operation) {
      case "live start":
        stream.record(SUBJECT, entry, true);
        break;
      case "live update":
        stream.record(SUBJECT, entry, true);
        stream.record(
          SUBJECT,
          row(entry.streamId, timestamp, "updated"),
          true,
          undefined,
          "update"
        );
        break;
      case "message end":
        stream.record(SUBJECT, entry, true);
        stream.record(SUBJECT, entry, false);
        break;
      case "journal commit":
        stream.record(SUBJECT, entry, false);
        journal(stream, entry);
        break;
      case "changed Dispatch id":
        journal(stream, entry, "original");
        journal(stream, entry, "replacement-message-with-a-longer-id");
        break;
      case "positioned record":
        stream.record(SUBJECT, entry, false, undefined, { at: timestamp });
        break;
      case "supersede": {
        const copy = row(`copy-${step}`, timestamp + 1, text);
        journal(stream, entry);
        journal(stream, copy);
        stream.supersede(SUBJECT, `m:${copy.streamId}`, `m:${entry.streamId}`);
        break;
      }
      case "reposition":
        journal(stream, entry);
        stream.reposition(SUBJECT, `m:${entry.streamId}`, { at: timestamp + 1 });
        break;
      case "restore with journal order":
      case "restore without journal order":
        stream.record(SUBJECT, entry, false);
        stream.restore([entry, row(`restored-${step}`, timestamp + 1, text)]);
        break;
      case "backfill":
        stream.backfill(SUBJECT, [
          {
            event: { content: text, id: `event-${step}`, origin: "test", role: "event", timestamp },
            position: { at: timestamp },
          },
        ]);
        break;
      case "clear":
        stream.replaceConversation(SUBJECT, undefined, undefined, false);
        break;
    }
    expectRetainedBytes(stream, 0, `step ${step}, ${operation}`);
  }
  expect(selected).toEqual(new Set(operations));
});

test("T14 keeps each supersede in a 300-step chain and retains the newest 200 ids", () => {
  const budget = 3 * partChars;
  const stream = publisher(budget);
  start(stream);
  const body = Buffer.alloc(partChars, 0x61).toString();
  journal(stream, row("survivor", 1, body));
  const removed: string[] = [];

  for (let index = 0; index < 300; index += 1) {
    const id = `copy-${index}`;
    journal(stream, row(id, index + 2, body));
    stream.supersede(SUBJECT, "m:survivor", `m:${id}`);
    removed.push(id);
    const replay = stream.replay(SESSION).frames;
    expect(ids(replay), id).toEqual(["survivor"]);
    const frame = replay.find((candidate) => candidate.kind === "message");
    expect(frame?.kind === "message" && frame.supersedes, id).toEqual(removed.slice(-200));
    if (stream.retainedBytes !== undefined) {
      expect(stream.retainedBytes, id).toBeLessThanOrEqual(budget);
    }
  }
});

test("T14 evicts an older row when supersede metadata pushes the ring over budget", async () => {
  const filler = row("filler", 1, Buffer.alloc(2_048, 0x61).toString());
  const survivor = row("survivor", 2, Buffer.alloc(2_048, 0x62).toString());
  const id = Buffer.alloc(500).toString();
  const streaming = row(id, 3, "transient copy");
  const budget = replyCharge(filler) + replyCharge(survivor) + charge(`m:${id}`, 0);
  const stream = publisher(budget);
  start(stream);
  journal(stream, filler);
  journal(stream, survivor);
  stream.record(SUBJECT, streaming, true);
  expect(ids(stream.replay(SESSION).frames)).toEqual(["filler", "survivor", id]);

  stream.supersede(SUBJECT, "m:survivor", `m:${id}`);
  const page = await older(stream, historyCursor(SECRET, undefined));
  expect(ids(page.frames)).toEqual(["survivor"]);
  expect(page.frames[0]).toMatchObject({ supersedes: [id] });
  expect(stream.retainedBytes).toBeLessThanOrEqual(budget);
});

const BULK_ROWS = 5_000;
const FULL_RING = AGENT_STREAM_LIMITS.historyMessages;

function countedReplies(first: number, text: string) {
  let reads = 0;
  const messages = Array.from({ length: BULK_ROWS }, (_, index) => {
    const timestamp = first + index;
    return {
      role: "assistant" as const,
      streamId: `reply-${timestamp}`,
      timestamp,
      get content() {
        reads += 1;
        return [{ text, type: "text" as const }];
      },
    };
  });
  return { messages, reads: () => reads };
}

function fillRing(stream: Publisher, first: number): string[] {
  const kept = Array.from({ length: FULL_RING }, (_, index) => {
    const timestamp = first + index;
    return row(`kept-${timestamp}`, timestamp, "already kept");
  });
  for (const message of kept) journal(stream, message);
  const expected = kept.map(({ streamId }) => streamId);
  expect(ids(stream.replay(SESSION).frames)).toEqual(expected);
  return expected;
}

test("T17 reads only the retained tail of 5,000 ascending journal rows", () => {
  const stream = publisher(4 * historyBytes);
  const { messages, reads } = countedReplies(1_000, "journal input");
  start(stream, messages);
  fillRing(stream, 1);
  let idsRead = 0;
  if (stream.commitBatch === undefined) {
    for (const raw of messages) journal(stream, raw);
  } else {
    stream.commitBatch(SUBJECT, messages, () => {
      idsRead += 1;
      return undefined;
    });
  }

  expect(reads()).toBe(FULL_RING);
  expect(BULK_ROWS - reads()).toBe(4_800);
  expect(idsRead).toBe(BULK_ROWS);
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(messages.slice(-FULL_RING).map(({ streamId }) => streamId));
  expect(replay.earlier).toBeString();
});

test.each(["batch", "unwatched", "watched"] as const)(
  "T17 handles positioned inputs older than a full ring when %s",
  (path) => {
    let now = 1_000;
    const published: string[] = [];
    const stream = new agentStream.AgentStreamPublisher({
      journalOrder: true,
      now: () => now,
      publish: (_, payload) => {
        const frame = JSON.parse(payload);
        if (frame.kind === "message") published.push(frame.message.id);
      },
      transcriptSources: () => ({ kind: "none" }),
    });
    const { messages, reads } = countedReplies(1_000, "out of range");
    start(stream, messages);
    const kept = fillRing(stream, 10_000);
    published.length = 0;
    if (path === "batch") {
      stream.commitBatch(
        SUBJECT,
        messages,
        () => undefined,
        (raw) => ({ at: raw.timestamp })
      );
    } else {
      if (path === "unwatched") now += 1_000_000;
      for (const raw of messages) {
        stream.record(SUBJECT, raw, false, undefined, { at: raw.timestamp });
      }
    }
    expect(reads()).toBe(path === "watched" ? BULK_ROWS : 0);
    expect(published).toEqual(path === "watched" ? messages.map(({ streamId }) => streamId) : []);
    stream.noteViewer();
    const replay = stream.replay(SESSION);
    expect(ids(replay.frames)).toEqual(kept);
    expect(replay.earlier).toBeString();
  }
);

test("T17 restores only the newest bodies that fit the byte budget", () => {
  const kept = 8;
  const first = 1_000;
  const text = Buffer.alloc(2_048, 0x61).toString();
  const { messages, reads } = countedReplies(first, text);
  const singleRow = replyCharge(row("reply-5999", 5_999, text));
  const stream = publisher(kept * singleRow);
  start(stream, messages);
  stream.restore(messages);

  expect(reads()).toBe(kept);
  const expected = messages.slice(-kept).map(({ streamId }) => streamId);
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(expected);
  expect(replay.earlier).toBeString();
  expect(reads()).toBe(kept);
});

test.each(["batch", "restore"] as const)(
  "T17 %s walks past 200 hidden notes to the visible row",
  (path) => {
    const stream = publisher(AGENT_STREAM_RING_BYTES ?? 2 * 1024 * 1024);
    const transcript = [
      row("visible", 1, "kept"),
      ...Array.from({ length: 200 }, (_, index) => ({
        content: "",
        hiddenWhenEmpty: true,
        role: "event",
        timestamp: index + 2,
        id: `note-${index}`,
        note: true,
        origin: "runtime",
      })),
    ];
    start(stream, transcript);
    if (path === "batch") stream.commitBatch(SUBJECT, transcript, () => undefined);
    else stream.restore(transcript);
    expect(ids(stream.replay(SESSION).frames)).toEqual(["visible"]);
  }
);

test("T17 a watched batch without history publishes older rows that cannot be paged", () => {
  const published: string[] = [];
  const stream = new agentStream.AgentStreamPublisher({
    now: () => 1_000,
    publish: (_, payload) => published.push(payload),
    transcriptSources: () => ({ kind: "none" }),
  });
  const rows = Array.from({ length: 201 }, (_, index) => row(`batch-${index}`, index + 1, "once"));
  stream.noteViewer();
  stream.commitBatch(SUBJECT, rows, () => undefined);
  expect(published.map((payload) => JSON.parse(payload).message?.id)).toEqual(
    rows.map(({ streamId }) => streamId)
  );
  expect(stream.retained().rows.count).toBe(200);
});

test.each(["batch", "restore", "restoreHistory"] as const)(
  "T4 %s evicts a previously held row older than the first refusal",
  async (mode) => {
    const old = row("old", 1, "was already held");
    const refused = row("refused", 2, "r".repeat(900));
    const newest = row("newest", 3, "new");
    const transcript = [old, refused, newest];
    const budget = replyCharge(refused) + replyCharge(newest) - 1;
    expect(replyCharge(refused)).toBeLessThan(budget);
    const stream = publisher(budget);
    start(stream, transcript);
    journal(stream, old);
    if (mode === "batch") stream.commitBatch(SUBJECT, [refused, newest], () => undefined);
    if (mode === "restore") stream.restore(transcript);
    if (mode === "restoreHistory") {
      await stream.restoreHistory(materializedHistory(transcript), Infinity, () => true);
    }
    const replay = stream.replay(SESSION);
    expect(ids(replay.frames)).toEqual(["newest"]);
    expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["old", "refused"]);
  }
);

test("T4 an unreadable attached history cannot justify evicting an older retained row", () => {
  const failures: string[] = [];
  const stream = new agentStream.AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    failed: (_, kind) => failures.push(kind),
    ringBytes: replyCharge(row("big", 2, "g".repeat(900))) - 1,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, { read: () => undefined });
  stream.noteViewer();
  journal(stream, row("kept", 1, "previous"));
  journal(stream, row("big", 2, "g".repeat(900)));
  expect(ids(stream.replay(SESSION).frames)).toEqual(["kept"]);
  expect(stream.replay(SESSION).earlier).toBeNull();
  expect(failures).toEqual(["row-over-budget"]);
});

test("T17 skips redundant ordinary commits but keeps the last new fixed-key note", () => {
  const prior = row("same", 1, "first accepted content");
  const later = row("same", 2, "repeat with no id");
  const note = (sourceEntryId: string, content: string, timestamp: number) => ({
    content,
    sourceEntryId,
    id: "omp:dispatch-first",
    role: "event",
    note: true,
    origin: "dispatch",
    timestamp,
  });
  const rows = [prior, later, note("a", "old note", 3), note("b", "new note", 4)];
  const stream = publisher(4 * historyBytes);
  start(stream, rows);
  const visited: unknown[] = [];
  stream.commitBatch(SUBJECT, rows, (raw) => {
    visited.push(raw);
    return raw === prior ? "first-id" : undefined;
  });
  expect(visited).toEqual(rows);
  const [ordinary, instructions] = stream
    .replay(SESSION)
    .frames.filter((frame) => frame.kind === "message");
  expect(ordinary?.message).toMatchObject({
    dispatchMessageId: "first-id",
    parts: [{ type: "text", text: "first accepted content" }],
  });
  expect(instructions?.message.parts).toEqual([
    { type: "text", text: "dispatch:" },
    { type: "text", text: "new note" },
  ]);
});

test.each(["refusal", "byte eviction"] as const)(
  "T4 a late row cannot refill a gap after %s",
  async (reason) => {
    const late = row("late", 100, "reported out of order");
    const lost = row("lost", 101, "x".repeat(reason === "refusal" ? 6_000 : 3_000));
    const kept = row("kept", 102, "y".repeat(2_000));
    const stream = publisher(5_000);
    const transcript = [late, lost, kept];
    start(stream, transcript);
    const record = (message: IdentifiedReply) =>
      stream.record(SUBJECT, message, false, undefined, { at: message.timestamp });
    if (reason === "refusal") {
      record(kept);
      record(lost);
    } else {
      record(lost);
      record(kept);
    }
    const initial = stream.replay(SESSION);
    expect(ids(initial.frames)).toEqual(["kept"]);
    expect(ids((await older(stream, initial.earlier)).frames)).toEqual(["late", "lost"]);
    expect(record(late)).toBe(true);
    const replay = stream.replay(SESSION);
    expect(ids(replay.frames)).toEqual(["kept"]);
    expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["late", "lost"]);
  }
);

test("T4 a stored re-encode that no longer fits cuts the rows older than it", () => {
  const messages = [row("a", 1, "first"), row("b", 2, "second"), row("c", 3, "third")];
  const stream = publisher(1_000_000);
  start(stream, messages);
  for (const message of messages) journal(stream, message);
  expect(ids(stream.replay(SESSION).frames)).toEqual(["a", "b", "c"]);
  journal(stream, messages[1], "i".repeat(historyBytes));
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["c"]);
  expect(typeof replay.earlier).toBe("string");
});

test("T4 an async restore that loses ownership cannot cut its current ring", async () => {
  const old = row("held", 1, "retained before the restore");
  const large = row("large", 2, "a".repeat(6_000));
  const stream = publisher(5_000);
  start(stream, [old, large]);
  journal(stream, old);
  const rendered = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  let active = true;
  const operation = stream.restoreHistory(
    {
      messages: [old, large],
      async withMessageBodies(use) {
        const result = await use(async (row) => row);
        rendered.resolve();
        await release.promise;
        return result;
      },
    },
    Infinity,
    () => active
  );
  await rendered.promise;
  const whilePending = ids(stream.replay(SESSION).frames);
  active = false;
  release.resolve();
  expect(await operation).toBe(false);
  expect(whilePending).toEqual(["held"]);
  expect(ids(stream.replay(SESSION).frames)).toEqual(["held"]);
});

test("T4 direct refusal waits for an async source witness before cutting", async () => {
  const old = row("old", 1, "retained before the refusal");
  const refused = row("refused", 2, "r".repeat(6_000));
  const newest = row("newest", 3, "tail");
  const ready = Promise.withResolvers<void>();
  const stream = new agentStream.AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    ringBytes: 5_000,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, {
    read: async () => {
      await ready.promise;
      return materializedHistory([old, refused, newest]);
    },
  });
  stream.noteViewer();
  journal(stream, old);
  journal(stream, refused);
  journal(stream, newest);
  expect(ids(stream.replay(SESSION).frames)).toEqual(["old", "newest"]);
  ready.resolve();
  await setImmediate();
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["newest"]);
  expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["old", "refused"]);
});

test("T4 an async source witness reads the refused row's body before the cut, and keeps the ring if it cannot", async () => {
  const old = row("old", 1, "older source row");
  const refused = row("refused", 2, "r".repeat(6_000));
  const newest = row("newest", 3, "tail");
  for (const supplied of [true, false]) {
    const failures: string[] = [];
    const asked: string[] = [];
    const stream = new agentStream.AgentStreamPublisher({
      failed: (_error, work) => {
        failures.push(work);
      },
      now: () => 1_000,
      publish: () => undefined,
      ringBytes: 5_000,
      transcriptSources: () => ({ kind: "none" }),
    });
    stream.attachHistory(
      SESSION,
      {
        read: async () => ({
          messages: [old, refused, newest],
          withMessageBodies: (use) =>
            use(async (message) => {
              asked.push(message.streamId);
              return supplied || message !== refused ? message : null;
            }),
        }),
      },
      () => false,
      SECRET
    );
    stream.noteViewer();
    journal(stream, old);
    journal(stream, refused);
    journal(stream, newest);
    await setImmediate();
    const replay = stream.replay(SESSION);
    expect(asked, `supplied: ${supplied}`).toEqual(["refused"]);
    if (supplied) {
      expect(ids(replay.frames)).toEqual(["newest"]);
      expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["old", "refused"]);
      expect(failures).toEqual([]);
    } else {
      expect(ids(replay.frames)).toEqual(["old", "newest"]);
      expect(replay.earlier).toBeNull();
      expect(failures).toEqual(["row-over-budget"]);
    }
  }
});

test("T14 a stored re-encode sheds oldest supersedes before cutting the message", () => {
  const stream = publisher(4 * historyBytes);
  stream.noteViewer();
  journal(stream, row("survivor", 1, "preserve this body"));
  const superseded = ["first", "second", "third"].map((head) => head + "a".repeat(175_000));
  for (const [index, id] of superseded.entries()) {
    journal(stream, row(id, index + 2, "superseded"));
    stream.supersede(SUBJECT, "m:survivor", `m:${id}`);
  }
  const frame = stream.replay(SESSION).frames.find((frame) => frame.kind === "message");
  if (frame?.kind !== "message") throw new Error("The survivor was discarded");
  expect(frame.message.id).toBe("survivor");
  expect(frame.supersedes?.map((id) => id.slice(0, 6))).toEqual(["second", "thirda"]);
  expect(frame.message.parts).toEqual([{ text: "preserve this body", type: "text" }]);
});

test("T4 a refused batch does not announce history until its async source witnesses the cut", async () => {
  const old = row("old", 1, "was already held");
  const refused = row("refused", 2, "r".repeat(6_000));
  const newest = row("newest", 3, "tail");
  const ready = Promise.withResolvers<void>();
  const notices: number[] = [];
  const stream = new agentStream.AgentStreamPublisher({
    now: () => 1_000,
    publish: (_subject, payload) => {
      const frame = JSON.parse(payload);
      if (frame.kind === "replay-needed") notices.push(frame.seq);
    },
    ringBytes: 5_000,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, {
    read: async () => {
      await ready.promise;
      return materializedHistory([old, refused, newest]);
    },
  });
  stream.noteViewer();
  stream.publishState(SUBJECT);
  const before = notices.length;
  journal(stream, old);
  stream.commitBatch(SUBJECT, [refused, newest], () => undefined);
  const pendingCursor = stream.replay(SESSION).earlier;
  const pendingNotices = notices.length;
  ready.resolve();
  await setImmediate();
  expect(pendingCursor).toBeNull();
  expect(pendingNotices).toBe(before);
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["newest"]);
  expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["old", "refused"]);
  expect(notices).toHaveLength(before + 1);
});

test("T4 a same-key note refused on replacement is paged from its new journal row", async () => {
  const old = row("old", 1, "retained before the new note");
  const note = (sourceEntryId: string, content: string) => ({
    content,
    id: "omp:dispatch-first",
    note: true,
    origin: "runtime",
    role: "event",
    sourceEntryId,
    timestamp: 2,
  });
  const newest = row("newest", 3, "kept");
  const updated = note("new-journal-entry", "a".repeat(6_000));
  const stream = publisher(5_000);
  start(stream, [old, updated, newest]);
  journal(stream, old);
  journal(stream, note("old-journal-entry", "previous note"));
  journal(stream, updated);
  journal(stream, newest);
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["newest"]);
  const page = await older(stream, replay.earlier);
  expect(ids(page.frames)).toEqual(["old", "e:omp:dispatch-first"]);
  const noteFrame = page.frames.at(-1);
  expect(noteFrame).toMatchObject({
    message: {
      parts: [
        { text: "runtime:", type: "text" },
        { text: updated.content, type: "text" },
      ],
    },
  });
});

test("T4 a refused async source proof restores an older cursor withheld during the read", async () => {
  const old = row("old", 1, "older source row");
  const kept = row("kept", 2, "the held row");
  const refused = row("refused", 3, "r".repeat(6_000));
  const ready = Promise.withResolvers<void>();
  const notices: number[] = [];
  const stream = new agentStream.AgentStreamPublisher({
    now: () => 1_000,
    publish: (_subject, payload) => {
      const frame = JSON.parse(payload);
      if (frame.kind === "replay-needed") notices.push(frame.seq);
    },
    ringBytes: 5_000,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(
    SESSION,
    {
      read: async () => {
        await ready.promise;
        return materializedHistory([old, kept]);
      },
    },
    () => true
  );
  stream.noteViewer();
  journal(stream, kept);
  stream.publishState(SUBJECT);
  expect(stream.replay(SESSION).earlier).toBeString();
  journal(stream, refused);
  expect(stream.replay(SESSION).earlier).toBeNull();
  ready.resolve();
  await setImmediate();
  expect(notices).toHaveLength(2);
  expect(notices[1]).toBeGreaterThan(notices[0] ?? Infinity);
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["kept"]);
  expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["old"]);
});

test("T4 repositioning an older row across the cutoff keeps the refused row reachable", async () => {
  const old = row("old", 10, "older source");
  const refused = row("refused", 20, "x".repeat(6_000));
  const moved = row("moved", 30, "will move");
  const newest = row("newest", 40, "kept");
  const stream = publisher(5_000);
  start(stream, [old, refused, moved, newest]);
  for (const message of [old, refused, moved, newest]) {
    stream.record(SUBJECT, message, false, undefined, { at: message.timestamp });
  }
  stream.reposition(SUBJECT, "m:moved", { at: 15 });
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["newest"]);
  expect(ids((await older(stream, replay.earlier)).frames)).toContain("refused");
});

test("T4 an async restore preserves a newer journal change made during another body's read", async () => {
  const other = row("other", 1, "another body");
  const changed = row("changed", 2, "same body");
  const reading = Promise.withResolvers<void>();
  const ready = Promise.withResolvers<void>();
  const stream = publisher(10_000);
  start(stream, [other, changed]);
  journal(stream, changed, "old-id");
  const restoring = stream.restoreHistory(
    {
      messages: [other, changed],
      withMessageBodies: (use) =>
        use(async (raw) => {
          reading.resolve();
          await ready.promise;
          return raw;
        }),
    },
    Infinity,
    () => true
  );
  await reading.promise;
  journal(stream, changed, "new-id");
  ready.resolve();
  expect(await restoring).toBe(true);
  const updated = stream
    .replay(SESSION)
    .frames.find((frame) => frame.kind === "message" && frame.message.id === "changed");
  expect(updated).toMatchObject({ message: { dispatchMessageId: "new-id" } });
});

test("T4 an async restore does not reinstall a copied row that a proof cut during its read", async () => {
  const [first, second, refused, newest] = [
    row("first", 1, "needs a body read"),
    row("second", 2, "copied from the ring"),
    row("refused", 3, "r".repeat(6_000)),
    row("newest", 4, "copied too"),
  ];
  const reading = Promise.withResolvers<void>();
  const ready = Promise.withResolvers<void>();
  const stream = publisher(5_000);
  stream.attachHistory(
    SESSION,
    { read: async () => materializedHistory([first, second, refused, newest]) },
    () => true,
    SECRET
  );
  stream.noteViewer();
  journal(stream, second);
  journal(stream, newest);
  const restoring = stream.restoreHistory(
    {
      messages: [first, second, newest],
      withMessageBodies: (use) =>
        use(async (raw) => {
          reading.resolve();
          await ready.promise;
          return raw;
        }),
    },
    Infinity,
    () => true
  );
  await reading.promise;
  stream.record(SUBJECT, refused, false, undefined, { at: refused.timestamp });
  await setImmediate();
  ready.resolve();
  expect(await restoring).toBe(true);
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["newest"]);
  expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["first", "second", "refused"]);
});

test("T17 a batch publishes the skipped rows if the source cannot page them", () => {
  const published: string[] = [];
  const stream = new agentStream.AgentStreamPublisher({
    now: () => 1_000,
    publish: (_, payload) => {
      const frame = JSON.parse(payload);
      if (frame.kind === "message") published.push(frame.message.id);
    },
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, { read: () => materializedHistory([]) });
  stream.noteViewer();
  const rows = Array.from({ length: 201 }, (_, index) => row(`row-${index}`, index + 1, "once"));
  stream.commitBatch(SUBJECT, rows, () => undefined);
  expect(published).toEqual(rows.map(({ streamId }) => streamId));
  expect(stream.replay(SESSION).earlier).toBeNull();
});

test("T17 a proven batch cut still publishes each skipped row the source cannot page", async () => {
  const published: string[] = [];
  const stream = new agentStream.AgentStreamPublisher({
    now: () => 1_000,
    publish: (_, payload) => {
      const frame = JSON.parse(payload);
      if (frame.kind === "message") published.push(frame.message.id);
    },
    transcriptSources: () => ({ kind: "none" }),
  });
  const rows = Array.from({ length: 202 }, (_, index) => row(`row-${index}`, index + 1, "once"));
  const at = (raw: IdentifiedReply) => ({ at: raw.timestamp });
  stream.attachHistory(SESSION, {
    read: () => ({ ...materializedHistory(rows.slice(1)), positionOf: at }),
  });
  stream.noteViewer();
  stream.commitBatch(SUBJECT, rows, () => undefined, at);
  expect(published).toEqual(["row-0", ...rows.slice(2).map(({ streamId }) => streamId)]);
  const replay = stream.replay(SESSION);
  expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["row-1"]);
});

test("T4 exception 26: the whole-branch order cuts an older report so a page reaches the row it gave up", async () => {
  let now = 100;
  const stream = new agentStream.AgentStreamPublisher({
    now: () => now,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  const report = row("report", 1, "report outside the branch");
  const pageOnly = row("page-only", 2, "branch row outside the restore window");
  const newest = row("newest", 3, "newest");
  stream.noteViewer();
  stream.record(SUBJECT, report, false, undefined, { at: 1 }, false);
  expect(ids(stream.replay(SESSION).frames)).toEqual(["report"]);
  now += 1_000_000;
  stream.attachHistory(
    SESSION,
    { read: () => materializedHistory([pageOnly, newest]) },
    () => true,
    SECRET
  );
  stream.restore([newest], undefined, () => [pageOnly, newest]);
  stream.noteViewer();
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["newest"]);
  expect(ids((await older(stream, replay.earlier)).frames)).toEqual(["page-only"]);
});

test("T4 exception 26: a live row older than a proven cut does not hide the rows the cut gave up", async () => {
  const live = row("live", 1, "live");
  const old = row("old", 2, "old");
  const refused = row("refused", 3, "r".repeat(6_000));
  const newest = row("newest", 4, "newest");
  const stream = publisher(5_000);
  start(stream, [old, refused, newest]);
  stream.record(SUBJECT, live, true);
  for (const raw of [old, refused, newest])
    stream.record(SUBJECT, raw, false, undefined, "journal");
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(["live", "newest"]);
  expect(ids((await older(stream, replay.earlier)).frames)).toContain("refused");
});

test("T4 a refusal at a key's last position is not proved where the page index places its first", () => {
  const failures: string[] = [];
  const old = row("old", 10, "older source");
  const refused = row("dup", 20, "x".repeat(6_000));
  const transcript = [
    old,
    row("dup", 30, "first copy"),
    refused,
    row("kept", 25, "kept"),
    row("newest", 40, "new"),
  ];
  const stream = new agentStream.AgentStreamPublisher({
    failed: (_error, kind) => failures.push(kind),
    now: () => 1_000,
    publish: () => undefined,
    ringBytes: 5_000,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(
    SESSION,
    {
      read: () => ({
        ...materializedHistory(transcript),
        positionOf: (message) => ({ at: message.timestamp }),
      }),
    },
    () => false,
    SECRET
  );
  stream.noteViewer();
  stream.record(SUBJECT, old, false, undefined, { at: 10 });
  stream.record(SUBJECT, refused, false, undefined, { at: 20 });
  expect(failures).toEqual(["row-over-budget"]);
  expect(ids(stream.replay(SESSION).frames)).toEqual(["old"]);
});

test("T17 a restore that stops at the row limit sets no cursor when the source cannot page the stop", () => {
  const stream = publisher(AGENT_STREAM_RING_BYTES ?? 2 * 1024 * 1024);
  start(stream);
  const rows = Array.from({ length: 201 }, (_, index) =>
    row(`row-${index}`, index + 1, "restored")
  );
  stream.restore(rows);
  const replay = stream.replay(SESSION);
  expect(ids(replay.frames)).toEqual(rows.slice(1).map(({ streamId }) => streamId));
  expect(replay.earlier).toBeNull();
});

test("T4 a source copy at another place cannot prove a refusal's cutoff without a position reader", () => {
  const failures: string[] = [];
  const old = row("old", 1, "older source");
  const refused = row("refused", 2, "r".repeat(6_000));
  const newest = row("newest", 3, "tail");
  const stream = new agentStream.AgentStreamPublisher({
    failed: (_error, kind) => failures.push(kind),
    now: () => 1_000,
    publish: () => undefined,
    ringBytes: 5_000,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(
    SESSION,
    { read: () => materializedHistory([old, newest, { ...refused, timestamp: 10 }]) },
    () => false,
    SECRET
  );
  stream.noteViewer();
  for (const raw of [old, refused, newest])
    stream.record(SUBJECT, raw, false, undefined, "journal");
  expect({ failures, rows: ids(stream.replay(SESSION).frames) }).toEqual({
    failures: ["row-over-budget"],
    rows: ["old", "newest"],
  });
});

const dispatchFirst = (sourceEntryId: string, timestamp: number, content: string) => ({
  content,
  id: "omp:dispatch-first",
  note: true,
  origin: "runtime",
  role: "event",
  sourceEntryId,
  timestamp,
});

interface ProofOutcome {
  readonly failures: string[];
  readonly older: string[];
  readonly rows: string[];
}

test.each<[string, number, ProofOutcome]>([
  [
    "at the held copy's place",
    2,
    { failures: [], older: ["old", "e:omp:dispatch-first"], rows: ["newest"] },
  ],
  ["at another place", 10, { failures: ["row-over-budget"], older: [], rows: ["old", "newest"] }],
])(
  "T4 a refused note replacement proves the cut only where its source copy stands: %s",
  async (_place, at, expected) => {
    const failures: string[] = [];
    const old = row("old", 1, "older source");
    const replacement = dispatchFirst("revised", 2, "r".repeat(6_000));
    const newest = row("newest", 3, "tail");
    const source = { ...replacement, timestamp: at };
    const stream = new agentStream.AgentStreamPublisher({
      failed: (_error, kind) => failures.push(kind),
      now: () => 1_000,
      publish: () => undefined,
      ringBytes: 5_000,
      transcriptSources: () => ({ kind: "none" }),
    });
    stream.attachHistory(
      SESSION,
      { read: () => materializedHistory(at === 2 ? [old, source, newest] : [old, newest, source]) },
      () => false,
      SECRET
    );
    stream.noteViewer();
    stream.record(SUBJECT, old, false, undefined, "journal");
    stream.record(SUBJECT, dispatchFirst("previous", 2, "small"), false, undefined, "journal");
    expect(ids(stream.replay(SESSION).frames)).toEqual(["old", "e:omp:dispatch-first"]);
    stream.record(SUBJECT, replacement, false, undefined, "journal");
    stream.record(SUBJECT, newest, false, undefined, "journal");
    const replay = stream.replay(SESSION);
    const earlier = replay.earlier ? ids((await older(stream, replay.earlier)).frames) : [];
    expect({ failures, older: earlier, rows: ids(replay.frames) }).toEqual(expected);
  }
);

test("T4 exception 24: a refusal's proof reads each source message once", () => {
  let reads = 0;
  const old = row("old", 1, "older source");
  const refused = row("refused", 2, "r".repeat(6_000));
  const messages = new Proxy([old, refused], {
    get(target, property, receiver) {
      if (typeof property === "string" && /^\d+$/u.test(property)) reads += 1;
      return Reflect.get(target, property, receiver);
    },
  });
  const stream = publisher(5_000);
  stream.attachHistory(SESSION, { read: () => materializedHistory(messages) }, () => false, SECRET);
  stream.noteViewer();
  stream.record(SUBJECT, old, false, undefined, "journal");
  reads = 0;
  stream.record(SUBJECT, refused, false, undefined, "journal");
  const proofReads = reads;
  expect({ proofReads, rows: ids(stream.replay(SESSION).frames) }).toEqual({
    proofReads: messages.length,
    rows: [],
  });
});
