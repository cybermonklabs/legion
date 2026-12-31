import { expect, spyOn, test } from "bun:test";
import { createHash } from "node:crypto";
import { setImmediate } from "node:timers/promises";
import { readAgentStreamImagePiece } from "@legion/contracts";
import { collectGarbage } from "@legion/test-fixtures/collect-garbage";
import { materializedHistory, SESSION } from "../test/history-pages";
import { AgentStreamPublisher, agentStreamKey } from "./agent-stream";
import { PICTURE_HOLD_BYTES } from "./agent-stream-images";

const SUBJECT = `agentstream.${SESSION}.frames`;

function pictureBytes(index: number, size: number): Buffer {
  const bytes = Buffer.alloc(size);
  bytes.writeUInt32LE(index);
  return bytes;
}

function toolResult(index: number, size: number, pictures = [index]) {
  return {
    content: [{ text: "Generated a picture", type: "text" }],
    details: {
      images: pictures.map((picture) => ({
        data: pictureBytes(picture, size).toString("base64"),
        mimeType: "image/png",
      })),
    },
    isError: false,
    role: "toolResult",
    timestamp: index,
    toolCallId: `picture-${index}`,
    toolName: "generate_image",
  };
}

function harness() {
  let transcript: readonly unknown[] = [];
  let reads = 0;
  const stream = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, {
    read: () => {
      reads += 1;
      return materializedHistory(transcript);
    },
  });
  stream.noteViewer();
  return {
    stream,
    get transcriptReads() {
      return reads;
    },
    commit(index: number, size: number) {
      const copy = toolResult(index, size);
      transcript = [...transcript, copy];
      stream.record(SUBJECT, copy, false, undefined, "journal");
    },
  };
}

function replayToolResult(stream: AgentStreamPublisher, toolCallId: string) {
  const frame = stream
    .replay(SESSION)
    .frames.find((frame) => frame.kind === "tool-result" && frame.result.toolCallId === toolCallId);
  if (frame?.kind !== "tool-result") {
    throw new Error(`Replay has no tool result for ${toolCallId}`);
  }
  return frame;
}

function recordPicture(stream: AgentStreamPublisher, index: number, size: number) {
  const raw = toolResult(index, size);
  expect(stream.record(SUBJECT, raw, false)).toBe(true);
  const frame = replayToolResult(stream, raw.toolCallId);
  const images = frame.result.images ?? [];
  expect(images).toHaveLength(1);
  const [picture] = images;
  if (picture === undefined) throw new Error(`Replay has no picture for ${raw.toolCallId}`);
  expect(picture.bytes).toBe(size);
  return { cursor: picture.cursor, source: new WeakRef(raw) };
}

function expectedDigest(index: number, size: number): string {
  return createHash("sha256").update(pictureBytes(index, size)).digest("hex");
}

async function pictureDigest(
  stream: AgentStreamPublisher,
  cursor: string
): Promise<string | undefined> {
  const hash = createHash("sha256");
  const seen = new Set<string>();
  let next: string | undefined = cursor;
  while (next !== undefined) {
    expect(seen.has(next)).toBe(false);
    seen.add(next);
    const piece = readAgentStreamImagePiece(await stream.history(SESSION, next), SESSION);
    if (piece === undefined) return undefined;
    hash.update(Buffer.from(piece.image.data, "base64"));
    next = piece.image.next;
  }
  return hash.digest("hex");
}

function holdBytes(stream: AgentStreamPublisher): number {
  let bytes = stream.retainedBytes;
  for (const { charge } of stream.retainedRows()) bytes -= charge;
  return bytes;
}

test("one picture cursor answers after source collection and after transcript commit", async () => {
  const fixture = harness();
  const { stream } = fixture;
  const size = 900_001;
  const digest = expectedDigest(1, size);
  const { cursor, source } = recordPicture(stream, 1, size);

  await collectGarbage();
  expect(source.deref()).toBeUndefined();
  expect(await pictureDigest(stream, cursor)).toBe(digest);
  expect(fixture.transcriptReads).toBe(0);
  expect(holdBytes(stream)).toBe(size);

  fixture.commit(1, size);
  expect(await pictureDigest(stream, cursor)).toBe(digest);
  expect(holdBytes(stream)).toBe(0);
  expect(fixture.transcriptReads).toBe(4);
});

test.each([
  ["32-picture count", 32, 48],
  ["6 MiB decoded-byte", 3, 2 * 1024 * 1024],
] as const)(
  "the %s bound evicts only the oldest picture until its commit",
  async (_, count, size) => {
    const { stream, commit } = harness();
    const oldest = recordPicture(stream, 1, size);
    const second = recordPicture(stream, 2, size);
    for (let index = 3; index <= count; index += 1) recordPicture(stream, index, size);

    await collectGarbage();
    expect(oldest.source.deref()).toBeUndefined();
    expect(await pictureDigest(stream, oldest.cursor)).toBe(expectedDigest(1, size));
    expect(holdBytes(stream)).toBe(count * size);

    const overflowSize = 48;
    const overflow = recordPicture(stream, count + 1, overflowSize);
    expect(await stream.history(SESSION, oldest.cursor)).toBeUndefined();
    expect(await pictureDigest(stream, second.cursor)).toBe(expectedDigest(2, size));
    expect(await pictureDigest(stream, overflow.cursor)).toBe(
      expectedDigest(count + 1, overflowSize)
    );
    expect(holdBytes(stream)).toBe((count - 1) * size + overflowSize);
    expect([...stream.retainedRows()]).toHaveLength(count + 1);

    commit(1, size);
    expect(await pictureDigest(stream, oldest.cursor)).toBe(expectedDigest(1, size));
    expect(holdBytes(stream)).toBe((count - 1) * size + overflowSize);
  }
);

test("a picture larger than 6 MiB skips the hold without evicting a smaller picture", async () => {
  const { stream, commit } = harness();
  const size = 48;
  const kept = recordPicture(stream, 1, size);

  await collectGarbage();
  expect(kept.source.deref()).toBeUndefined();
  expect(await pictureDigest(stream, kept.cursor)).toBe(expectedDigest(1, size));

  const oversized = 6 * 1024 * 1024 + 1;
  const raw = toolResult(2, oversized);
  expect(stream.record(SUBJECT, raw, false)).toBe(true);
  const before = replayToolResult(stream, raw.toolCallId);
  expect(before.result.images).toBeUndefined();
  expect(before.result.imagesOmitted).toBe(1);
  expect(await pictureDigest(stream, kept.cursor)).toBe(expectedDigest(1, size));
  expect(holdBytes(stream)).toBe(size);

  const frozen = performance.now();
  const now = spyOn(performance, "now").mockReturnValue(frozen);
  try {
    commit(2, oversized);
    await setImmediate();
  } finally {
    now.mockRestore();
  }
  const cursor = replayToolResult(stream, raw.toolCallId).result.images?.[0]?.cursor;
  if (cursor === undefined) throw new Error("the committed oversized picture was not listed");
  expect(await pictureDigest(stream, cursor)).toBe(expectedDigest(2, oversized));
  expect(holdBytes(stream)).toBe(size);
});

test("a picture's original cursor survives replacement and repositioning of its row", async () => {
  const { stream } = harness();
  const size = 501;
  const digest = expectedDigest(1, size);
  const { cursor, source } = recordPicture(stream, 1, size);

  await collectGarbage();
  expect(source.deref()).toBeUndefined();
  expect(await pictureDigest(stream, cursor)).toBe(digest);

  const replacement = toolResult(1, size, [2, 1]);
  expect(stream.record(SUBJECT, replacement, false)).toBe(true);
  const frame = replayToolResult(stream, replacement.toolCallId);
  expect(frame.result.images).toHaveLength(2);
  expect(await pictureDigest(stream, cursor)).toBe(digest);

  const key = agentStreamKey(replacement);
  if (key === null) throw new Error("The replacement tool result has no key");
  stream.reposition(SUBJECT, key, { at: 42 });
  expect(replayToolResult(stream, replacement.toolCallId).seq).toBeGreaterThan(frame.seq);
  expect(await pictureDigest(stream, cursor)).toBe(digest);
  expect(holdBytes(stream)).toBe(2 * size);
});

test("T9 verifying one digest does not list a different digest after hold pressure", async () => {
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  const size = 48;
  const raw = toolResult(1, size, [1, 2]);
  const partial = toolResult(1, size, [1]);
  stream.attachHistory(SESSION, { read: () => materializedHistory([partial]) });
  stream.noteViewer();
  stream.record(SUBJECT, raw, false);
  const first = replayToolResult(stream, raw.toolCallId).result.images?.[0];
  if (first === undefined) throw new Error("The first digest was not listed");
  stream.record(SUBJECT, partial, false, undefined, "journal");
  expect(await pictureDigest(stream, first.cursor)).toBe(expectedDigest(1, size));
  for (let index = 3; index <= 34; index++) recordPicture(stream, index, size);
  const result = replayToolResult(stream, raw.toolCallId).result;
  expect(result.images).toHaveLength(1);
  expect(result.imagesOmitted).toBe(1);
});

test("T9 a late transcript read does not release a replacement row's picture", async () => {
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  const entering = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  const size = 48;
  const raw = toolResult(1, size);
  stream.attachHistory(SESSION, {
    read: async () => {
      entering.resolve();
      await released.promise;
      return materializedHistory([raw]);
    },
  });
  stream.noteViewer();
  const { cursor } = recordPicture(stream, 1, size);
  stream.record(SUBJECT, raw, false, undefined, "journal");
  const reading = pictureDigest(stream, cursor);
  await entering.promise;
  for (let index = 2; index <= 201; index++) {
    stream.record(
      SUBJECT,
      {
        role: "assistant",
        timestamp: index,
        content: [{ type: "text", text: "older filler" }],
      },
      false
    );
  }
  stream.record(SUBJECT, { ...raw, timestamp: 202 }, false);
  expect(holdBytes(stream)).toBe(size);
  released.resolve();
  await reading;
  expect(holdBytes(stream)).toBe(size);
});

test("T9 a positioned result owns a hold until the attached source can verify it", async () => {
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  const size = 48;
  const raw = toolResult(1, size);
  const secret = new Uint8Array(32);
  stream.attachHistory(SESSION, { read: () => undefined }, () => false, secret);
  stream.noteViewer();
  expect(stream.record(SUBJECT, raw, false, undefined, { at: 10 })).toBe(true);
  const cursor = replayToolResult(stream, raw.toolCallId).result.images?.[0]?.cursor;
  if (cursor === undefined) throw new Error("The positioned result did not list a cursor");
  expect(holdBytes(stream)).toBe(size);
  expect(await pictureDigest(stream, cursor)).toBe(expectedDigest(1, size));

  stream.record(SUBJECT, raw, false, undefined, "journal");
  stream.attachHistory(SESSION, { read: () => materializedHistory([raw]) }, () => false, secret);
  expect(await pictureDigest(stream, cursor)).toBe(expectedDigest(1, size));
  expect(holdBytes(stream)).toBe(0);
  stream.attachHistory(SESSION, { read: () => undefined }, () => false, secret);
  const noSource = replayToolResult(stream, raw.toolCallId).result;
  expect(noSource.images).toBeUndefined();
  expect(noSource.imagesOmitted).toBe(1);
});

test("T9 refuses an oversized noncanonical picture before starting a normalization copy", () => {
  const { stream } = harness();
  const size = 6 * 1024 * 1024 + 1;
  const data = pictureBytes(1, size).toString("base64").replace(/=+$/u, "");
  const raw = toolResult(1, 48);
  const result = { ...raw, details: { images: [{ data, mimeType: "image/png" }] } };
  const from = spyOn(Buffer, "from");
  try {
    stream.record(SUBJECT, result, false);
    expect(from.mock.calls.some((args) => args[0] === data)).toBe(false);
    expect(holdBytes(stream)).toBe(0);
    expect(replayToolResult(stream, raw.toolCallId).result.imagesOmitted).toBe(1);
  } finally {
    from.mockRestore();
  }
});

test.each(["restore", "batch"] as const)(
  "T9 %s holds a picture whose source is not yet readable",
  async (path) => {
    const { stream } = harness();
    const raw = toolResult(1, 48);
    if (path === "restore") stream.restore([raw]);
    else stream.commitBatch(SUBJECT, [raw], () => undefined);
    expect(holdBytes(stream)).toBe(48);
    const [picture] = replayToolResult(stream, "picture-1").result.images ?? [];
    if (picture === undefined) throw new Error("The restored picture was not listed");
    expect(await pictureDigest(stream, picture.cursor)).toBe(expectedDigest(1, 48));
  }
);

const LIVE_THEN_READ = "a live row that restoreHistory then reads";

test.each([LIVE_THEN_READ, "a restored row whose source becomes readable"] as const)(
  "T9 without journal order, %s gives up its hold once the source serves its picture",
  async (path) => {
    const raw = toolResult(1, 48);
    let transcript: readonly unknown[] = path === LIVE_THEN_READ ? [raw] : [];
    const source = { read: () => materializedHistory(transcript) };
    const stream = new AgentStreamPublisher({
      journalOrder: false,
      now: () => 1_000,
      publish: () => undefined,
      transcriptSources: () => ({ kind: "none" }),
    });
    stream.attachHistory(SESSION, source);
    stream.noteViewer();
    if (path === LIVE_THEN_READ) {
      expect(stream.record(SUBJECT, raw, false)).toBe(true);
      expect(holdBytes(stream)).toBe(48);
      const read = materializedHistory(transcript);
      expect(await stream.restoreHistory(read, Number.POSITIVE_INFINITY, () => true)).toBe(true);
    } else {
      stream.restore([raw]);
      expect(holdBytes(stream)).toBe(48);
      transcript = [raw];
      stream.attachHistory(SESSION, source);
    }
    await collectGarbage();
    expect(holdBytes(stream)).toBe(0);
    const [picture] = replayToolResult(stream, raw.toolCallId).result.images ?? [];
    if (picture === undefined) throw new Error("The picture was not listed");
    expect(await pictureDigest(stream, picture.cursor)).toBe(expectedDigest(1, 48));
  }
);

test("T9 a longer Dispatch ID releases only the picture removed by recutting the stored parts", async () => {
  const { stream } = harness();
  const image = (index: number) => ({
    data: pictureBytes(index, 48).toString("base64"),
    mimeType: "image/png",
    type: "image",
  });
  const raw = {
    role: "assistant",
    timestamp: 1,
    content: [
      image(1),
      ...Array.from({ length: 32 }, () => ({ text: "x".repeat(16_000), type: "text" })),
      image(2),
    ],
  };
  stream.record(SUBJECT, raw, false);
  expect(holdBytes(stream)).toBe(96);
  stream.record(SUBJECT, raw, false, "d".repeat(30_000), "journal");
  const frame = stream.replay(SESSION).frames.find((frame) => frame.kind === "message");
  if (frame?.kind !== "message") throw new Error("The recut message was discarded");
  expect(
    frame.message.parts.filter((part) => part.type === "text" && part.text === "[image]")
  ).toHaveLength(1);
  expect(holdBytes(stream)).toBe(48);
  const [first] = frame.message.images ?? [];
  expect(frame.message.images).toHaveLength(1);
  if (first === undefined) throw new Error("The surviving picture was not listed");
  expect(await pictureDigest(stream, first.cursor)).toBe(expectedDigest(1, 48));
});

test("T9 a rejected source read still serves an owned digest", async () => {
  const { stream } = harness();
  const raw = toolResult(1, 48);
  stream.attachHistory(SESSION, {
    read: async () => {
      throw new Error("source unavailable");
    },
  });
  stream.record(SUBJECT, raw, false);
  const cursor = replayToolResult(stream, "picture-1").result.images?.[0]?.cursor;
  if (cursor === undefined) throw new Error("The uncommitted picture was not listed");
  expect(await pictureDigest(stream, cursor)).toBe(expectedDigest(1, 48));
  stream.record(SUBJECT, raw, false, undefined, "journal");
  expect(await pictureDigest(stream, cursor)).toBe(expectedDigest(1, 48));
  expect(holdBytes(stream)).toBe(48);
});

test("T9 a later source entry with the same tie cannot vouch for an earlier entry's picture", async () => {
  const { stream } = harness();
  const raw = toolResult(1, 48);
  const later = { ...raw, details: { images: [] } };
  stream.attachHistory(SESSION, { read: () => materializedHistory([raw, later]) });
  stream.record(SUBJECT, raw, false, undefined, { at: 1 });
  const cursor = replayToolResult(stream, "picture-1").result.images?.[0]?.cursor;
  if (cursor === undefined) throw new Error("The positioned picture was not listed");
  expect(holdBytes(stream)).toBe(48);
  expect(await pictureDigest(stream, cursor)).toBe(expectedDigest(1, 48));
});

test.each(["restore", "batch"] as const)(
  "T9 %s keeps an older report's hold and decodes only the newest pictures that fit",
  (path) => {
    const { stream } = harness();
    stream.record(SUBJECT, toolResult(1, 48), false, undefined, undefined, false);
    const rows = Array.from({ length: 40 }, (_, index) => toolResult(index + 2, 48));
    const write = spyOn(Buffer.prototype, "write");
    try {
      if (path === "restore") stream.restore(rows);
      else stream.commitBatch(SUBJECT, rows, () => undefined);
      expect(write.mock.calls.filter(([, encoding]) => encoding === "base64")).toHaveLength(31);
      expect(stream.retained().pictures.entries).toBe(32);
      const listed = stream
        .replay(SESSION)
        .frames.flatMap((frame) =>
          frame.kind === "tool-result" && frame.result.images?.length
            ? [frame.result.toolCallId]
            : []
        );
      expect(new Set(listed)).toEqual(
        new Set(["picture-1", ...Array.from({ length: 31 }, (_, index) => `picture-${index + 11}`)])
      );
    } finally {
      write.mockRestore();
    }
  }
);

test.each(["restore", "batch"] as const)(
  "T9 %s plans pictures against the room the hold still has",
  (path) => {
    const { stream } = harness();
    const held = (2 * PICTURE_HOLD_BYTES) / 3;
    const small = PICTURE_HOLD_BYTES / 6;
    stream.record(SUBJECT, toolResult(1, held), false, undefined, undefined, false);
    const rows = [toolResult(2, small), toolResult(3, PICTURE_HOLD_BYTES)];
    if (path === "restore") stream.restore(rows);
    else stream.commitBatch(SUBJECT, rows, () => undefined);
    expect(holdBytes(stream)).toBe(held + small);
    expect(replayToolResult(stream, "picture-2").result.images).toHaveLength(1);
  }
);

test("T17 a batch keeps the first picture of an ordinary duplicate and takes the later Dispatch id", async () => {
  const { stream } = harness();
  const reply = (index: number) => ({
    content: [
      { data: pictureBytes(index, 48).toString("base64"), mimeType: "image/png", type: "image" },
    ],
    role: "assistant",
    streamId: "same-reply",
    timestamp: 1,
  });
  const ids = new Map<unknown, string>();
  const [first, second] = [reply(1), reply(2)];
  ids.set(first, "first-id");
  ids.set(second, "second-id");
  stream.commitBatch(SUBJECT, [first, second], (raw) => ids.get(raw));
  const frame = stream.replay(SESSION).frames.find((candidate) => candidate.kind === "message");
  if (frame?.kind !== "message") throw new Error("The batch row was not replayed");
  expect(frame.message.dispatchMessageId).toBe("second-id");
  const [picture] = frame.message.images ?? [];
  expect(frame.message.images).toHaveLength(1);
  if (picture === undefined) throw new Error("The batch row listed no picture");
  expect(await pictureDigest(stream, picture.cursor)).toBe(expectedDigest(1, 48));
});

test("T9 a batch that commits a live row does not evict another row's picture", () => {
  const { stream } = harness();
  stream.record(SUBJECT, toolResult(1, PICTURE_HOLD_BYTES), false, undefined, undefined, false);
  const live = {
    content: [
      { data: pictureBytes(2, 48).toString("base64"), mimeType: "image/png", type: "image" },
    ],
    role: "assistant",
    timestamp: 2,
  };
  stream.record(SUBJECT, live, true);
  stream.commitBatch(SUBJECT, [live], () => undefined);
  expect(holdBytes(stream)).toBe(PICTURE_HOLD_BYTES);
  expect(replayToolResult(stream, "picture-1").result.images).toHaveLength(1);
});

test.each(["restore", "batch"] as const)(
  "T9 a %s reads each source message once, and each row's own copy once more, for the picture evidence of all its rows",
  (path) => {
    let reads = 0;
    const rows = Array.from({ length: 150 }, (_, index) => toolResult(index + 1, 48));
    const source = new Proxy([...rows], {
      get(target, property, receiver) {
        if (typeof property === "string" && /^\d+$/u.test(property)) reads += 1;
        return Reflect.get(target, property, receiver);
      },
    });
    const stream = new AgentStreamPublisher({
      journalOrder: true,
      now: () => 1_000,
      publish: () => undefined,
      transcriptSources: () => ({ kind: "none" }),
    });
    stream.attachHistory(SESSION, { read: () => materializedHistory(source) });
    stream.noteViewer();
    if (path === "restore") stream.restore(rows);
    else stream.commitBatch(SUBJECT, rows, () => undefined);
    expect({ held: holdBytes(stream), reads }).toEqual({ held: 0, reads: 2 * rows.length });
    expect(replayToolResult(stream, "picture-150").result.images).toHaveLength(1);
  }
);

test("T9 a live commit with a picture reads only the source messages added since the last one", () => {
  let reads = 0;
  const rows = Array.from({ length: 150 }, (_, index) => toolResult(index + 1, 48));
  const messages: unknown[] = [...rows];
  const source = new Proxy(messages, {
    get(target, property, receiver) {
      if (typeof property === "string" && /^\d+$/u.test(property)) reads += 1;
      return Reflect.get(target, property, receiver);
    },
  });
  const stream = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, { read: () => materializedHistory(source) });
  stream.noteViewer();
  stream.restore(rows);
  const perCommit: number[] = [];
  for (let index = rows.length + 1; index <= rows.length + 10; index += 1) {
    const row = toolResult(index, 48);
    messages.push(row);
    reads = 0;
    stream.record(SUBJECT, row, false, undefined, "journal");
    perCommit.push(reads);
  }
  expect({ held: holdBytes(stream), perCommit }).toEqual({
    held: 0,
    perCommit: Array.from({ length: 10 }, () => 2),
  });
  expect(replayToolResult(stream, "picture-160").result.images).toHaveLength(1);
});
