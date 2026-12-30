import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { setImmediate } from "node:timers/promises";
import { readAgentStreamImagePiece } from "@legion/contracts";
import { materializedHistory, publisher, SESSION } from "../test/history-pages";
import type { AgentStreamPublisher } from "./agent-stream";

const SUBJECT = `agentstream.${SESSION}.frames`;
const PAYLOAD = "picture pending a transcript read";

function toolResult() {
  return {
    content: [{ text: "Generated a picture", type: "text" }],
    details: {
      images: [{ data: Buffer.from(PAYLOAD).toString("base64"), mimeType: "image/png" }],
    },
    isError: false,
    role: "toolResult",
    timestamp: 1,
    toolCallId: "pending-picture",
    toolName: "generate_image",
  };
}

function recordPicture(stream: AgentStreamPublisher) {
  const raw = toolResult();
  expect(stream.record(SUBJECT, raw, false)).toBe(true);
  const frame = stream.replay(SESSION).frames.find((frame) => frame.kind === "tool-result");
  if (frame?.kind !== "tool-result") throw new Error("Replay has no tool result");
  const cursor = frame.result.images?.[0]?.cursor;
  if (cursor === undefined) throw new Error("Replay has no picture cursor");
  return { cursor, source: new WeakRef(raw) };
}

async function pictureDigest(stream: AgentStreamPublisher, cursor: string) {
  const piece = readAgentStreamImagePiece(await stream.history(SESSION, cursor), SESSION);
  return piece === undefined
    ? undefined
    : createHash("sha256").update(Buffer.from(piece.image.data, "base64")).digest("hex");
}

test("a committed picture stays readable until the transcript source can serve it", async () => {
  const stream = publisher();
  let transcript: readonly unknown[] | undefined;
  let readsOfAvailableTranscript = 0;
  stream.attachHistory(SESSION, {
    read: () => {
      if (transcript === undefined) return undefined;
      readsOfAvailableTranscript += 1;
      return materializedHistory(transcript);
    },
  });
  stream.noteViewer();
  const { cursor, source } = recordPicture(stream);
  const digest = createHash("sha256").update(PAYLOAD).digest("hex");

  for (let turn = 0; turn < 3; turn += 1) {
    await setImmediate();
    Bun.gc(true);
  }
  expect(source.deref()).toBeUndefined();
  expect(await pictureDigest(stream, cursor)).toBe(digest);

  const copy = toolResult();
  stream.record(SUBJECT, copy, false, undefined, "journal");
  expect(await pictureDigest(stream, cursor)).toBe(digest);

  transcript = [copy];
  expect(await pictureDigest(stream, cursor)).toBe(digest);
  expect(readsOfAvailableTranscript).toBeGreaterThan(0);
  let holdBytes = stream.retainedBytes;
  for (const { charge } of stream.retainedRows()) holdBytes -= charge;
  expect(holdBytes).toBe(0);
});
