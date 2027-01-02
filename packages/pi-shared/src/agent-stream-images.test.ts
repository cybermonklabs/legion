import { describe, expect, spyOn, test } from "bun:test";
import * as nodeCrypto from "node:crypto";
import { randomBytes } from "node:crypto";
import { setImmediate } from "node:timers/promises";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_WATCH_TTL_MS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamImage,
  PICTURE_PLACEHOLDER,
  readAgentStreamImagePiece,
  readAgentStreamImages,
} from "@legion/contracts";
import { assistant, materializedHistory, older, SESSION } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";
import { LOOP_SLICE_MS, LoopSlice } from "./loop-slice";

const SUBJECT = `agentstream.${SESSION}.frames`;
const encoder = new TextEncoder();
const GEMINI_CALL_ID =
  "call_14848288078980613536__thought__AY89a1/GS4F/rlmX9D2Uv7lErwwXWD67CFGRcEuHFVtlwYtapuLA/Qt0a8E3tJeBUwp4i1VMuwO7qISTd1/lEY/rH068IuPxoBTicH9GVHDJ04/UJrit9lc5NzAE5kRGzolCDlXAYSSzAzmwRVjgNJ9alcSzDFZ09t5Ywq9WZVbnWszFrxyiGKhhr4VkFMewYGbEeS0PxWPxjnMuJxB1ijnGJ5lzWWU1735NVcgg0pxm24JZd/uHl7tRMYBVoN25fapIE4RRNPNScD6tP76ifM+otp4RBR/5y4XZfEtJFqMl5BPGjkJHP+LIAnZIoduZBKrXUqCpZAPQlFnoW12xmAtZOvvmbwmBDMXkoSAEZEabLtxxwz046a7doSIHzYpW35APQFFlSa5C+HYcYMKKtRGidxtp2LmnNHAKdntffBaqVUky++eJxLEeM8oaS7A6RlwOMHMAOzmGXEKbifrlARhSMtdKlSY7TwA0gUVXdivyqo2k+CaOfuX9QImpMvgUHF5iNwf0llSq6tHiVZe4dacZ5aXH8JPknIarjJAu9WcxmwgRSfD1PK7R5bpLv1uNKqWjpf6LdK00ubpEk3iSVssxqRH7";

function harness() {
  const published: AgentStreamFrame[] = [];
  let clock = 1_000;
  const stream = new AgentStreamPublisher({
    now: () => clock,
    publish: (_subject, payload) => published.push(JSON.parse(payload) as AgentStreamFrame),
    transcriptSources: () => ({ kind: "none" }),
  });
  return {
    advance: (ms: number) => {
      clock += ms;
    },
    published,
    stream,
  };
}

const png = (bytes: number): string => randomBytes(bytes).toString("base64");

const image = (data: string, mimeType = "image/png") => ({ data, mimeType, type: "image" });

const userWith = (timestamp: number, ...content: unknown[]) => ({
  content: [{ text: "Here is the screen.", type: "text" }, ...content],
  role: "user",
  timestamp,
});

const readResult = (timestamp: number, toolCallId: string, ...content: unknown[]) => ({
  content: [{ text: "Read image file [image/png]", type: "text" }, ...content],
  isError: false,
  role: "toolResult",
  timestamp,
  toolCallId,
  toolName: "read",
});

const shellEvent = (timestamp: number, ...content: unknown[]) => ({
  content: [{ text: "!open screen.png", type: "text" }, ...content],
  id: `e${timestamp}`,
  origin: "Oh My Pi shell command",
  role: "event",
  timestamp,
});

const generatedResult = (timestamp: number, toolCallId: string, ...images: unknown[]) => ({
  content: [{ text: "Generated 1 image(s):\n  /tmp/picture.png", type: "text" }],
  details: { imageCount: images.length, images, model: "image-1" },
  isError: false,
  role: "toolResult",
  timestamp,
  toolCallId,
  toolName: "generate_image",
});

const deviceResult = (timestamp: number, toolCallId: string, ...images: unknown[]) => ({
  content: [{ text: "Generated 1 image(s):\n  /tmp/picture.png", type: "text" }],
  details: { xdev: { device: "generate_image", inner: { imageCount: images.length, images } } },
  isError: false,
  role: "toolResult",
  timestamp,
  toolCallId,
  toolName: "write",
});

function listed(frames: readonly AgentStreamFrame[]): readonly AgentStreamImage[] {
  for (const frame of frames.toReversed()) {
    if (frame.kind === "message" && frame.message.images !== undefined) return frame.message.images;
    if (frame.kind === "tool-result" && frame.result.images !== undefined) {
      return frame.result.images;
    }
  }
  throw new Error("no frame lists an image");
}

async function joined(
  stream: AgentStreamPublisher,
  cursor: string
): Promise<{ data: string; pages: AgentStreamHistoryPage[] }> {
  const pages: AgentStreamHistoryPage[] = [];
  let next: string | undefined = cursor;
  while (next !== undefined) {
    const page = await stream.history(SESSION, next);
    const piece = readAgentStreamImagePiece(page, SESSION);
    if (piece === undefined) throw new Error(`no piece answers ${next}`);
    pages.push(piece);
    next = piece.image.next;
  }
  return { data: pages.map((page) => page.image?.data ?? "").join(""), pages };
}

function attached(stream: AgentStreamPublisher): void {
  stream.attachHistory(SESSION, { read: () => materializedHistory([]) });
  stream.noteViewer();
}

describe("an image in an Oh My Pi conversation", () => {
  test("a person's message lists its image's type, size and cursor, and keeps its [image] text", () => {
    const { published, stream } = harness();
    attached(stream);
    const data = png(68);
    stream.record(SUBJECT, userWith(10, image(data)), false);

    const frame = published.at(-1);
    expect(frame?.kind === "message" && frame.message.parts).toContainEqual({
      text: PICTURE_PLACEHOLDER,
      type: "text",
    });
    const [only] = listed(published);
    expect(only).toMatchObject({ bytes: 68, mimeType: "image/png" });
    expect(encoder.encode(only?.cursor ?? "").length).toBeLessThanOrEqual(
      AGENT_STREAM_HISTORY_CURSOR_BYTES
    );
    expect(frame?.kind === "message" && frame.message.imagesOmitted).toBeUndefined();
  });

  test("its bytes come back through the history request in pieces, each a page within the budget", async () => {
    const { published, stream } = harness();
    attached(stream);
    const data = png(1_000_000);
    stream.record(SUBJECT, userWith(10, image(data)), false);
    const [only] = listed(published);

    const { data: whole, pages } = await joined(stream, only?.cursor ?? "");
    expect(whole).toBe(data);
    expect(pages.length).toBe(3);
    for (const page of pages) {
      expect(page.frames).toEqual([]);
      expect(encoder.encode(JSON.stringify(page)).length).toBeLessThanOrEqual(
        AGENT_STREAM_LIMITS.historyBytes
      );
      expect(page.image?.data.length ?? 1).toBeGreaterThan(0);
      expect((page.image?.data.length ?? 1) % 4).toBe(0);
    }
  });

  test("a tool result lists its image on its own tool-result frame", async () => {
    const { published, stream } = harness();
    attached(stream);
    const data = png(300);
    stream.record(SUBJECT, assistant(10, "reading"), false);
    stream.record(SUBJECT, readResult(11, "read-1", image(data)), false);

    const frame = published.at(-1);
    expect(frame?.kind).toBe("tool-result");
    expect(frame?.kind === "tool-result" && frame.result.output).toContain(PICTURE_PLACEHOLDER);
    const [only] = listed(published);
    expect(only).toMatchObject({ bytes: 300, mimeType: "image/png" });
    expect((await joined(stream, only?.cursor ?? "")).data).toBe(data);
  });

  test("a message lists at most the image limit and counts each image it leaves out", () => {
    const { published, stream } = harness();
    attached(stream);
    const images = Array.from({ length: AGENT_STREAM_LIMITS.images + 2 }, () => image(png(8)));
    stream.record(SUBJECT, userWith(10, ...images, image("blob:sha256:0000")), false);

    const frame = published.at(-1);
    expect(listed(published)).toHaveLength(AGENT_STREAM_LIMITS.images);
    expect(frame?.kind === "message" && frame.message.imagesOmitted).toBe(3);
  });

  test("a picture part that holds no bytes, as a host that sends none passes it, is neither listed nor counted, and keeps its [image] text", () => {
    const { published, stream } = harness();
    attached(stream);
    stream.record(SUBJECT, userWith(10, { type: "image" }, image("")), false);

    const frame = published.at(-1);
    expect(frame?.kind === "message" && frame.message.parts).toContainEqual({
      text: PICTURE_PLACEHOLDER,
      type: "text",
    });
    expect(frame?.kind === "message" && frame.message.images).toBeUndefined();
    expect(frame?.kind === "message" && frame.message.imagesOmitted).toBeUndefined();
  });

  test("a picture whose type is longer than the wire carries is counted, and the pictures beside it stay listed", () => {
    const { published, stream } = harness();
    attached(stream);
    const longType = `image/${"x".repeat(AGENT_STREAM_LIMITS.imageTypeChars)}`;
    stream.record(SUBJECT, userWith(10, image(png(8), longType), image(png(8))), false);

    const frame = published.at(-1);
    const images = frame?.kind === "message" ? frame.message.images : undefined;
    expect(readAgentStreamImages(images)).toEqual([
      expect.objectContaining({ mimeType: "image/png" }),
    ]);
    expect(frame?.kind === "message" && frame.message.imagesOmitted).toBe(1);
  });

  test("a tool result whose call id carries a Gemini thought signature lists its picture, and each cursor of its pieces fits the cursor limit", async () => {
    const { published, stream } = harness();
    attached(stream);
    const data = png(1_000_000);
    stream.record(SUBJECT, assistant(10, "reading"), false);
    stream.record(SUBJECT, readResult(11, GEMINI_CALL_ID, image(data)), false);

    const frame = published.at(-1);
    expect(frame?.kind === "tool-result" && frame.result.imagesOmitted).toBeUndefined();
    const [only] = listed(published);
    const { data: whole, pages } = await joined(stream, only?.cursor ?? "");
    expect(whole).toBe(data);
    const cursors = [only?.cursor, ...pages.map((page) => page.image?.next)].filter(
      (cursor) => cursor !== undefined
    );
    expect(cursors).toHaveLength(3);
    for (const cursor of cursors) {
      expect(encoder.encode(cursor).length).toBeLessThanOrEqual(AGENT_STREAM_HISTORY_CURSOR_BYTES);
    }
  });

  test("a Gemini tool result's picture on an earlier page comes back from the transcript", async () => {
    const { stream } = harness();
    const data = png(600_000);
    const transcript = [readResult(1, GEMINI_CALL_ID, image(data)), assistant(2, "seen")];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    stream.noteViewer();
    stream.record(SUBJECT, assistant(3, "next"), false);

    const page = await older(stream, stream.replay(SESSION).earlier);
    const [fromTranscript] = listed(page.frames);
    expect((await joined(stream, fromTranscript?.cursor ?? "")).data).toBe(data);
  });

  test("a picture on a row the transcript gains after an earlier picture was read from it comes back too", async () => {
    const { stream } = harness();
    const first = png(40);
    const second = png(48);
    const transcript: unknown[] = [readResult(1, "read-1", image(first)), assistant(2, "seen")];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    stream.noteViewer();
    stream.record(SUBJECT, assistant(5, "next"), false);
    const before = await older(stream, stream.replay(SESSION).earlier);
    expect((await joined(stream, listed(before.frames)[0]?.cursor ?? "")).data).toBe(first);

    transcript.push(readResult(3, "read-2", image(second)), assistant(4, "seen again"));
    const after = await older(stream, stream.replay(SESSION).earlier);
    expect((await joined(stream, listed(after.frames)[0]?.cursor ?? "")).data).toBe(second);
  });

  test("a cursor answers its own picture after a text block before it is dropped, and nothing once the picture is gone", async () => {
    const { stream } = harness();
    const first = png(40);
    const second = png(48);
    const said = { text: "Read image file [image/png]", type: "text" };
    const row = readResult(
      1,
      "read-1",
      { text: "Second line", type: "text" },
      image(first),
      image(second)
    );
    const transcript: unknown[] = [row, assistant(2, "seen")];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    stream.noteViewer();
    stream.record(SUBJECT, assistant(3, "next"), false);
    const page = await older(stream, stream.replay(SESSION).earlier);
    const [firstCursor, secondCursor] = listed(page.frames).map(({ cursor }) => cursor);

    transcript[0] = { ...row, content: [said, image(first), image(second)] };
    expect((await joined(stream, firstCursor ?? "")).data).toBe(first);
    expect((await joined(stream, secondCursor ?? "")).data).toBe(second);
    transcript[0] = { ...row, content: [said, image(second)] };
    expect(await stream.history(SESSION, firstCursor ?? "")).toBeUndefined();
  });

  test("a picture whose base64 comes unpadded or wrapped is listed and read back padded, and one that is not base64 is counted", async () => {
    const { published, stream } = harness();
    attached(stream);
    const padded = randomBytes(301).toString("base64");
    const unpadded = padded.replace(/=+$/u, "");
    const wrapped = padded.replace(/.{76}/gu, "$&\n");
    stream.record(
      SUBJECT,
      userWith(10, image(unpadded), image(wrapped), image("not base64!")),
      false
    );

    const frame = published.at(-1);
    const images = listed(published);
    expect(images.map(({ bytes }) => bytes)).toEqual([301, 301]);
    for (const { cursor } of images) expect((await joined(stream, cursor)).data).toBe(padded);
    expect(frame?.kind === "message" && frame.message.imagesOmitted).toBe(1);
  });

  test("a replay and an earlier page list the image too", async () => {
    const { stream } = harness();
    const data = png(100);
    const transcript = [userWith(1, image(data)), assistant(2, "seen")];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    stream.noteViewer();
    stream.record(SUBJECT, readResult(3, "read-2", image(data)), false);

    expect(listed(stream.replay(SESSION).frames)).toHaveLength(1);
    const page = await older(stream, stream.replay(SESSION).earlier);
    const [fromTranscript] = listed(page.frames);
    expect((await joined(stream, fromTranscript?.cursor ?? "")).data).toBe(data);
  });

  test("no image is listed while the session has no history to answer from", () => {
    const { published, stream } = harness();
    stream.noteViewer();
    stream.record(SUBJECT, userWith(10, image(png(8))), false);
    const frame = published.at(-1);
    expect(frame?.kind === "message" && frame.message.images).toBeUndefined();
    expect(frame?.kind === "message" && frame.message.imagesOmitted).toBe(1);
  });

  test("an altered, foreign or unwatched cursor gets no answer", async () => {
    const { advance, published, stream } = harness();
    attached(stream);
    stream.record(SUBJECT, userWith(10, image(png(40))), false);
    const cursor = listed(published)[0]?.cursor ?? "";
    const other = harness();
    attached(other.stream);
    other.stream.record(SUBJECT, userWith(10, image(png(40))), false);

    expect(await stream.history(SESSION, `${cursor}x`)).toBeUndefined();
    expect(await stream.history(SESSION, cursor.replace("~0:", "~4:"))).toBeUndefined();
    expect(await other.stream.history(SESSION, cursor)).toBeUndefined();
    expect(await stream.history("another-session", cursor)).toBeUndefined();
    expect(await stream.history(SESSION, cursor)).toBeDefined();
    advance(AGENT_STREAM_WATCH_TTL_MS);
    expect(await stream.history(SESSION, cursor)).toBeUndefined();
  });

  test("a picture is decoded and hashed once however many replays and reads name it, and its old cursor answers nothing once its data changes", async () => {
    const { stream } = harness();
    attached(stream);
    const part = image(png(3_000));
    const first = part.data;
    stream.record(SUBJECT, readResult(10, "read-1", part), false);
    const decoded = spyOn(Buffer, "from");
    const hashed = spyOn(nodeCrypto, "createHash");
    const decodes = () =>
      decoded.mock.calls.filter((call) => (call as unknown[])[1] === "base64").length;
    try {
      stream.replay(SESSION);
      const [listedOnce] = listed(stream.replay(SESSION).frames);
      expect((await joined(stream, listedOnce?.cursor ?? "")).data).toBe(first);
      expect([decodes(), hashed.mock.calls.length]).toEqual([0, 0]);

      part.data = png(3_000);
      const [listedAgain] = listed(stream.replay(SESSION).frames);
      expect(listedAgain?.cursor).not.toBe(listedOnce?.cursor);
      expect(await stream.history(SESSION, listedOnce?.cursor ?? "")).toBeUndefined();
      expect((await joined(stream, listedAgain?.cursor ?? "")).data).toBe(part.data);
      expect([decodes(), hashed.mock.calls.length]).toEqual([1, 1]);
    } finally {
      decoded.mockRestore();
      hashed.mockRestore();
    }
  });

  test("the first read of an older picture hashes the transcript's rows in slices, not in one pass", async () => {
    const { stream } = harness();
    const data = png(40);
    const rows = 40;
    const transcript = [
      readResult(1, "read-1", image(data)),
      ...Array.from({ length: rows - 1 }, (_, at) => assistant(2 + at, "seen")),
    ];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    stream.noteViewer();
    stream.record(SUBJECT, assistant(1_000, "next"), false);
    const [picture] = listed((await older(stream, stream.replay(SESSION).earlier)).frames);
    let clock = 0;
    const now = spyOn(performance, "now").mockImplementation(() => {
      clock += LOOP_SLICE_MS;
      return clock;
    });
    const yielded = spyOn(LoopSlice.prototype, "next");
    try {
      expect(await stream.history(SESSION, picture?.cursor ?? "")).toBeDefined();
      expect(yielded.mock.calls.length).toBeGreaterThanOrEqual(rows - 1);
    } finally {
      now.mockRestore();
      yielded.mockRestore();
    }
  });

  test("a picture of a row the session keeps outside a message is listed on that row and read from the transcript", async () => {
    const { published, stream } = harness();
    const data = png(400);
    const row = shellEvent(10, image(data));
    const transcript: unknown[] = [row];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) });
    stream.noteViewer();
    stream.record(SUBJECT, row, false, undefined, "journal");

    const frame = published.at(-1);
    expect(frame?.kind === "message" && frame.message.parts).toContainEqual({
      text: PICTURE_PLACEHOLDER,
      type: "text",
    });
    const [only] = listed(published);
    expect(only).toMatchObject({ bytes: 400, mimeType: "image/png" });
    expect((await joined(stream, only?.cursor ?? "")).data).toBe(data);
  });

  test("the facts of a tool result are read once for the listing", () => {
    const { published, stream } = harness();
    attached(stream);
    const { details, ...row } = generatedResult(10, "cold-1", image(png(40)));
    let reads = 0;
    const cold = {
      ...row,
      get details() {
        reads += 1;
        return details;
      },
    };
    stream.record(SUBJECT, cold, false);

    expect(listed(published)).toHaveLength(1);
    expect(reads).toBe(1);
  });

  async function settledHeap(): Promise<number> {
    for (let turn = 0; turn < 3; turn += 1) {
      await setImmediate();
      Bun.gc(true);
    }
    return process.memoryUsage().heapUsed;
  }

  test("the event ring releases the rest of a long text after it keeps the prefix", async () => {
    const { stream, published } = harness();
    attached(stream);
    const before = await settledHeap();
    const record = (at: number) => {
      const content = `event-${at} ${randomBytes(6_000_000).toString("base64")}`;
      stream.record(SUBJECT, { ...shellEvent(at), content }, false, undefined, "journal");
    };
    for (const at of [1, 2, 3, 4]) record(at);
    const retained = (await settledHeap()) - before;
    const messages = published.filter((frame) => frame.kind === "message");
    expect(messages).toHaveLength(4);
    for (const [index, frame] of messages.entries()) {
      const prefix = `event-${index + 1} `;
      expect(
        frame.message.parts.some((part) => part.type === "text" && part.text.startsWith(prefix))
      ).toBe(true);
    }
    expect(retained).toBeLessThan(16_000_000);
  });

  const publishers: AgentStreamPublisher[] = [];

  const madeRow = (at: number, data: string) =>
    generatedResult(at, `made-${at}`, { data, mimeType: "image/png" });
  const deviceRow = (at: number, data: string) =>
    deviceResult(at, `made-${at}`, { data, mimeType: "image/png" });
  const cardRow = (at: number, data: string) => ({
    content: [{ text: "A peer sent a picture.", type: "text" }, image(data)],
    customType: "envoy-message",
    details: { event_id: `card-${at}` },
    display: true,
    role: "custom",
    timestamp: at,
  });

  test.each([
    ["a tool made", madeRow],
    ["on a card", cardRow],
  ] as const)(
    "a picture %s is read from the host's own row before the transcript holds it",
    async (_, rowOf) => {
      const { published, stream } = harness();
      attached(stream);
      const data = png(500);
      const row = rowOf(10, data);
      stream.record(SUBJECT, row, false);

      const [only] = listed(published);
      expect((await joined(stream, only?.cursor ?? "")).data).toBe(data);
      expect(row.content.length).toBeGreaterThan(0);
    }
  );

  test.each([
    ["a tool made", "reports", madeRow],
    ["a tool made on a device", "reports", deviceRow],
    ["a tool made", "commits", madeRow],
    ["a tool made", "restores", madeRow],
    ["on a card", "reports", cardRow],
    ["on a card", "commits", cardRow],
    ["on a card", "restores", cardRow],
    ["of a command's output", "commits", (at: number, data: string) => shellEvent(at, image(data))],
  ] as const)("the ring keeps no bytes of a picture %s in a row it %s", async (_, way, rowOf) => {
    const picture = { bytes: 4_500_000, encoded: 6_000_000 };
    const rowsKept = async () => {
      const { stream } = harness();
      attached(stream);
      publishers.push(stream);
      const keep = () => {
        const rows = [1, 2, 3, 4].map((at) =>
          rowOf(at, randomBytes(picture.bytes).toString("base64"))
        );
        if (way === "restores") stream.restore(rows);
        else {
          const source = way === "commits" ? "journal" : undefined;
          for (const row of rows) stream.record(SUBJECT, row, false, undefined, source);
        }
      };
      const before = await settledHeap();
      keep();
      const kept = (await settledHeap()) - before;
      const listedSizes = stream
        .replay(SESSION)
        .frames.flatMap((frame) => {
          if (frame.kind === "tool-result") return frame.result.images ?? [];
          return frame.kind === "message" ? (frame.message.images ?? []) : [];
        })
        .map((listedImage) => listedImage.bytes);
      expect(listedSizes).toEqual(Array.from({ length: 4 }, () => picture.bytes));
      return kept;
    };
    let least = await rowsKept();
    for (let again = 0; again < 3 && least >= picture.encoded / 2; again += 1) {
      least = Math.min(least, await rowsKept());
    }
    expect(least).toBeLessThan(picture.encoded / 2);
  });

  test("a row outside a message lists the first 16 pictures and counts every one past them", () => {
    const { published, stream } = harness();
    attached(stream);
    const pictures = Array.from({ length: AGENT_STREAM_LIMITS.images + 1 }, () => image(png(8)));
    stream.record(SUBJECT, shellEvent(10, ...pictures), false, undefined, "journal");

    const frame = published.at(-1);
    expect(listed(published)).toHaveLength(AGENT_STREAM_LIMITS.images);
    expect(frame?.kind === "message" && frame.message.imagesOmitted).toBe(1);
  });

  test("a picture of a row outside a message is listed after picture parts that hold no bytes", () => {
    const { published, stream } = harness();
    attached(stream);
    const empty = Array.from({ length: AGENT_STREAM_LIMITS.images }, () => ({ type: "image" }));
    stream.record(SUBJECT, shellEvent(10, ...empty, image(png(40))), false, undefined, "journal");

    const frame = published.at(-1);
    expect(listed(published)).toHaveLength(1);
    expect(frame?.kind === "message" && frame.message.imagesOmitted).toBeUndefined();
  });

  test("a row outside a message with background facts and a picture stays within the page budget", () => {
    const { published, stream } = harness();
    attached(stream);
    const size = (frame: AgentStreamFrame) => encoder.encode(JSON.stringify(frame)).length;
    stream.record(
      SUBJECT,
      {
        content: [
          ...Array.from({ length: 32 }, () => ({
            text: "x".repeat(AGENT_STREAM_LIMITS.partChars),
            type: "text",
          })),
          { text: "y".repeat(10_900), type: "text" },
          image(png(600)),
        ],
        id: "e10",
        origin: "Oh My Pi shell execution",
        readBackgroundJobs: () => [
          { durationMs: 4_739, jobId: "bg_42", status: "failed", toolName: "bash" },
        ],
        role: "event",
        timestamp: 10,
      },
      false,
      undefined,
      "journal"
    );

    const replay = stream.replay(SESSION).frames;
    const rows = (frames: readonly AgentStreamFrame[]) =>
      frames.filter((frame) => frame.kind === "message" && frame.message.id.endsWith("e10"));
    expect(rows(published)).toHaveLength(1);
    expect(rows(replay)).toHaveLength(1);
    for (const frame of [...published, ...replay]) {
      expect(size(frame)).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyBytes);
    }
  });

  test("a picture of an earlier row outside a message comes back from the transcript", async () => {
    const { stream } = harness();
    const data = png(600_000);
    const transcript = [shellEvent(1, image(data)), assistant(2, "seen")];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    stream.noteViewer();
    stream.record(SUBJECT, assistant(3, "next"), false);

    const page = await older(stream, stream.replay(SESSION).earlier);
    const [fromTranscript] = listed(page.frames);
    expect(fromTranscript).toMatchObject({ mimeType: "image/png" });
    expect((await joined(stream, fromTranscript?.cursor ?? "")).data).toBe(data);
  });

  test("a tool result lists the picture its own facts carry, live and from the transcript", async () => {
    const { published, stream } = harness();
    const data = png(500);
    const made = { data, mimeType: "image/png", size: "1024x1024" };
    const row = generatedResult(10, "gen-2", made);
    const transcript = [generatedResult(1, "gen-1", made), assistant(2, "seen"), row];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    stream.noteViewer();
    stream.record(SUBJECT, row, false);

    const live = published.at(-1);
    expect(live?.kind).toBe("tool-result");
    const [listedLive] = listed(published);
    expect(listedLive).toMatchObject({ bytes: 500, mimeType: "image/png" });
    expect((await joined(stream, listedLive?.cursor ?? "")).data).toBe(data);
    const page = await older(stream, stream.replay(SESSION).earlier);
    const [fromTranscript] = listed(page.frames);
    expect((await joined(stream, fromTranscript?.cursor ?? "")).data).toBe(data);
  });

  test("an earlier page reads the body of a row outside a message once while it lists its picture", async () => {
    const { stream } = harness();
    const data = png(400);
    let reads = 0;
    const row = {
      get content() {
        reads += 1;
        return [{ text: "!open screen.png", type: "text" }, image(data)];
      },
      id: "e1",
      origin: "Oh My Pi shell command",
      role: "event",
      timestamp: 1,
    };
    const transcript = [row, assistant(2, "seen")];
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) }, () => true);
    stream.noteViewer();
    stream.record(SUBJECT, assistant(3, "next"), false);

    const page = await older(stream, stream.replay(SESSION).earlier);
    expect(listed(page.frames)).toHaveLength(1);
    expect(reads).toBe(1);
  });

  test("a picture a tool result nests under the device that made it is listed and read back", async () => {
    const { published, stream } = harness();
    const data = png(700);
    const row = deviceResult(10, "write-1", { data, mimeType: "image/png" });
    stream.attachHistory(SESSION, { read: () => materializedHistory([row]) });
    stream.noteViewer();
    stream.record(SUBJECT, row, false);

    const [only] = listed(published);
    expect(only).toMatchObject({ bytes: 700, mimeType: "image/png" });
    expect((await joined(stream, only?.cursor ?? "")).data).toBe(data);
  });
});
