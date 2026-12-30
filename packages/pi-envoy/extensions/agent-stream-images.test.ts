import { describe, expect, spyOn, test } from "bun:test";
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

function controlReads(session: string, prefix: string) {
  let asked = 0;
  const ask = async (before: string) => {
    asked += 1;
    const inbox = `${prefix}-${asked}`;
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
  const framesOf = (page: unknown): Record<string, unknown>[] =>
    typeof page === "object" && page !== null && "frames" in page && Array.isArray(page.frames)
      ? page.frames
      : [];
  return { ask, bytesOf, framesOf };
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
        getEntries: () => [...branch, ...fixture.lines],
      },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      const { ask, bytesOf } = controlReads(session, "inbox-images");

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

  test("sent with a typed /skill: command is listed after the command, one with no type is counted, and its bytes come back from the stream and from an earlier page", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?agent-stream-images");
    const fixture = createPi();
    const session = "ses_skill_images";
    const base = sessionContext(session);
    const first = randomBytes(600_000).toString("base64");
    const second = randomBytes(120).toString("base64");
    const skill = (id: string, parentId: string | null, at: number, ...pictures: unknown[]) => ({
      attribution: "user",
      content: [
        { text: "Expanded skill context is not the typed command.", type: "text" },
        ...pictures,
      ],
      customType: "skill-prompt",
      details: { prompt: `/skill:review look at ${id}` },
      display: true,
      id,
      parentId,
      timestamp: new Date(at).toISOString(),
      type: "custom_message",
    });
    const reply = (id: string, parentId: string, at: number) => ({
      id,
      message: { content: [{ text: "seen", type: "text" }], role: "assistant", timestamp: at },
      parentId,
      type: "message",
    });
    const branch = [
      skill("skill-1", null, 10, { data: first, mimeType: "image/png", type: "image" }),
      reply("reply-1", "skill-1", 20),
      { firstKeptEntryId: "skill-2", id: "compaction", parentId: "reply-1", type: "compaction" },
      skill(
        "skill-2",
        "compaction",
        30,
        { data: second, mimeType: "image/png", type: "image" },
        { data: second, type: "image" }
      ),
      reply("reply-2", "skill-2", 40),
    ];
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getBranch: () => branch,
        getEntries: () => [...branch, ...fixture.lines],
      },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      const { ask, bytesOf, framesOf } = controlReads(session, "inbox-skill");
      const replay = await replayAnswer(session, "inbox-skill-replay");
      const fromReplay = replay.frames.find(
        (frame) => frame.kind === "message" && frame.message.id === "u:omp:skill-2"
      );
      expect(fromReplay?.kind === "message" && fromReplay.message.parts).toEqual([
        { text: "/skill:review look at skill-2", type: "text" },
        { text: "[image]", type: "text" },
        { text: "[image]", type: "text" },
      ]);
      const [streamed] = listedIn(replay.frames);
      expect(streamed).toMatchObject({ bytes: 120, mimeType: "image/png" });
      expect(fromReplay?.kind === "message" && fromReplay.message.imagesOmitted).toBe(1);
      expect(await bytesOf(streamed?.cursor)).toBe(second);

      if (typeof replay.earlier !== "string") throw new Error("Expected an earlier cursor");
      const [fromPage] = listedIn(framesOf(await ask(replay.earlier)));
      expect(fromPage).toMatchObject({ bytes: 600_000, mimeType: "image/png" });
      expect(await bytesOf(fromPage?.cursor)).toBe(first);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  }, 30_000);

  test("of a typed /skill: command is checked once, however often an earlier page or a piece read is answered", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?agent-stream-images");
    const fixture = createPi();
    const session = "ses_skill_image_checks";
    const base = sessionContext(session);
    const shown = randomBytes(600_000).toString("base64");
    const branch = [
      {
        attribution: "user",
        content: [
          { text: "Expanded skill context is not the typed command.", type: "text" },
          { data: shown, mimeType: "image/png", type: "image" },
        ],
        customType: "skill-prompt",
        details: { prompt: "/skill:review look at the screen" },
        display: true,
        id: "skill-1",
        parentId: null,
        timestamp: new Date(10).toISOString(),
        type: "custom_message",
      },
      {
        id: "reply-1",
        message: { content: [{ text: "seen", type: "text" }], role: "assistant", timestamp: 20 },
        parentId: "skill-1",
        type: "message",
      },
      { firstKeptEntryId: "later", id: "compaction", parentId: "reply-1", type: "compaction" },
      {
        id: "later",
        message: { content: [{ text: "after", type: "text" }], role: "assistant", timestamp: 30 },
        parentId: "compaction",
        type: "message",
      },
    ];
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getBranch: () => branch,
        getEntries: () => [...branch, ...fixture.lines],
      },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const decode = spyOn(Buffer, "from");
    const decoded = () => decode.mock.calls.filter(([value]) => value === shown).length;
    try {
      const { ask, bytesOf, framesOf } = controlReads(session, "inbox-skill-checks");
      const replay = await replayAnswer(session, "inbox-skill-checks-replay");
      if (typeof replay.earlier !== "string") throw new Error("Expected an earlier cursor");
      const [listed] = listedIn(framesOf(await ask(replay.earlier)));
      expect(listed).toMatchObject({ bytes: 600_000, mimeType: "image/png" });
      expect(await bytesOf(listed?.cursor)).toBe(shown);
      const afterFirst = decoded();
      const [again] = listedIn(framesOf(await ask(replay.earlier)));
      expect(again?.cursor).toBe(listed?.cursor ?? "");
      expect(await bytesOf(again?.cursor)).toBe(shown);

      expect(afterFirst).toBe(1);
      expect(decoded()).toBe(1);
    } finally {
      decode.mockRestore();
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  }, 30_000);
});
