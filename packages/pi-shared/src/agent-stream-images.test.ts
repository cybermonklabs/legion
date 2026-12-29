import { describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_WATCH_TTL_MS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamImage,
  PICTURE_PLACEHOLDER,
  readAgentStreamImagePiece,
} from "@legion/contracts";
import { assistant, materializedHistory, older, SESSION } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";

const SUBJECT = `agentstream.${SESSION}.frames`;
const encoder = new TextEncoder();

function harness() {
  const published: AgentStreamFrame[] = [];
  let clock = 1_000;
  const stream = new AgentStreamPublisher({
    now: () => clock,
    publish: (_subject, payload) => published.push(JSON.parse(payload) as AgentStreamFrame),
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

  test("an image is left out when the cursor of its last piece would pass the cursor limit", () => {
    const { published, stream } = harness();
    attached(stream);
    const data = png(1_000_000);
    stream.record(SUBJECT, assistant(10, "reading"), false);
    stream.record(SUBJECT, readResult(11, "r".repeat(199), image(data)), false);

    const frame = published.at(-1);
    expect(frame?.kind === "tool-result" && frame.result.images).toBeUndefined();
    expect(frame?.kind === "tool-result" && frame.result.imagesOmitted).toBe(1);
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
});
