import { describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamImage,
  readAgentStreamImagePiece,
} from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { replayAnswer } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import { createPi, sessionContext, useExtensionHarness } from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

const decoder = new TextDecoder();

function listedIn(frames: readonly Record<string, unknown>[]): AgentStreamImage[] {
  return frames.flatMap((frame) => {
    const holder = frame.kind === "tool-result" ? frame.result : frame.message;
    const images =
      typeof holder === "object" && holder !== null && "images" in holder ? holder.images : [];
    return Array.isArray(images) ? images : [];
  });
}

describe("an image in an Oh My Pi session", () => {
  test("is listed in the replay and in an earlier page, and its bytes come back through the control subject", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?agent-stream-images");
    const fixture = createPi();
    const session = "ses_images";
    const base = sessionContext(session);
    const shown = randomBytes(700_000).toString("base64");
    const read = randomBytes(90).toString("base64");
    const branch = [
      {
        id: "shown",
        message: {
          content: [
            { text: "look", type: "text" },
            { data: shown, mimeType: "image/png", type: "image" },
          ],
          role: "user",
          timestamp: 10,
        },
        parentId: null,
        type: "message",
      },
      {
        id: "reply",
        message: { content: [{ text: "seen", type: "text" }], role: "assistant", timestamp: 20 },
        parentId: "shown",
        type: "message",
      },
      {
        id: "read",
        message: {
          content: [
            { text: "Read image file [image/jpeg]", type: "text" },
            { data: read, mimeType: "image/jpeg", type: "image" },
          ],
          isError: false,
          role: "toolResult",
          timestamp: 30,
          toolCallId: "call-read",
          toolName: "read",
        },
        parentId: "reply",
        type: "message",
      },
      { firstKeptEntryId: "read", id: "compaction", parentId: "read", type: "compaction" },
    ];
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getBranch: () => branch,
        getEntries: () => branch,
      },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      let asked = 0;
      const ask = async (before: string) => {
        asked += 1;
        const inbox = `inbox-images-${asked}`;
        natsState.controls
          .get(`agentstream.${session}.control`)
          ?.push(JSON.stringify({ before, type: "history", v: AGENT_STREAM_PROTOCOL }), inbox);
        const answer = await until(`the answer on ${inbox}`, () =>
          natsState.published.find(({ subject }) => subject === inbox)
        );
        return JSON.parse(decoder.decode(answer.data)) as unknown;
      };
      const bytesOf = async (cursor: string | undefined) => {
        let data = "";
        let next = cursor;
        while (next !== undefined) {
          const piece = readAgentStreamImagePiece(await ask(next), session);
          if (piece === undefined) throw new Error(`no piece answers ${next}`);
          data += piece.image.data;
          next = piece.image.next;
        }
        return data;
      };

      const replay = await replayAnswer(session, "inbox-images-replay");
      const [fromReplay] = listedIn(replay.frames);
      expect(fromReplay).toMatchObject({ bytes: 90, mimeType: "image/jpeg" });
      expect(await bytesOf(fromReplay?.cursor)).toBe(read);

      if (typeof replay.earlier !== "string") throw new Error("Expected an earlier cursor");
      const page = await ask(replay.earlier);
      const frames =
        typeof page === "object" && page !== null && "frames" in page && Array.isArray(page.frames)
          ? page.frames
          : [];
      const [fromPage] = listedIn(frames);
      expect(fromPage).toMatchObject({ bytes: 700_000, mimeType: "image/png" });
      expect(await bytesOf(fromPage?.cursor)).toBe(shown);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  }, 30_000);
});
