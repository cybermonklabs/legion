import { describe, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import path from "node:path";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { replayAnswer } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import { createPi, sessionContext, settle, useExtensionHarness } from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

const decoder = new TextDecoder();

const said = (role: "user" | "assistant", text: string, at: number) => ({
  content: [{ text, type: "text" }],
  role,
  timestamp: at,
});

describe("envoy OMP extension", () => {
  test("a subagent's row carries a cursor whose history request reads the subagent's own record through the session's store, and a path reads nothing", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-children"
    );
    const session = "ses_children";
    const parentFile = `/stored-sessions/2026-12-28T20-00-00-000Z_${session}.jsonl`;
    const childFile = path.join(parentFile.replace(/\.jsonl$/u, ""), "Scout.jsonl");
    expect(existsSync(childFile)).toBe(false);
    const stored = new Map<string, string>();
    stored.set(
      childFile,
      [
        { cwd: "/work", id: "child", timestamp: "2026-12-28T20:00:00.000Z", type: "session" },
        { id: "c1", message: said("user", "Read the relay", 10), parentId: null, type: "message" },
        { id: "c2", message: said("assistant", "It relays.", 20), parentId: "c1", type: "message" },
      ]
        .map((entry) => `${JSON.stringify(entry)}\n`)
        .join("")
    );
    const base = sessionContext(session);
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getBranch: () => [],
        getEntries: () => [],
        getEntry: () => undefined,
        getLeafId: () => null,
        getSessionFile: () => parentFile,
        getStorage: () => ({
          readText: async (key: string) => {
            const text = stored.get(key);
            if (text === undefined) throw new Error(`ENOENT: ${key}`);
            return text;
          },
        }),
      },
    };
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const ask = (before: string, inbox: string) =>
      natsState.controls
        .get(agentStreamControlSubject(session))
        ?.push(JSON.stringify({ before, type: "history", v: AGENT_STREAM_PROTOCOL }), inbox);
    const answerOn = (inbox: string) =>
      natsState.published.find(({ subject }) => subject === inbox);
    try {
      await replayAnswer(session, "inbox-children-watch");
      fixture.pi.events.emit("task:subagent:lifecycle", {
        agent: "task",
        description: "Read the relay",
        id: "Scout",
        sessionFile: childFile,
        status: "started",
      });
      const rows = natsState.published
        .filter(({ subject }) => subject === agentStreamFramesSubject(session))
        .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame)
        .findLast((frame) => frame.kind === "subagents");
      const cursor = rows?.kind === "subagents" ? rows.subagents[0]?.transcriptCursor : undefined;
      if (cursor === undefined) throw new Error("Expected the subagent's transcript cursor");

      ask(cursor, "inbox-children-page");
      const answered = await until("the subagent's newest page", () =>
        answerOn("inbox-children-page")
      );
      const page = JSON.parse(decoder.decode(answered.data)) as AgentStreamHistoryPage;
      expect(page).toMatchObject({ kind: "history", session_id: session, v: 1 });
      expect(
        page.frames.flatMap((frame) =>
          frame.kind === "message" ? [[frame.message.role, frame.message.parts]] : []
        )
      ).toEqual([
        ["user", [{ text: "Read the relay", type: "text" }]],
        ["assistant", [{ text: "It relays.", type: "text" }]],
      ]);

      ask(childFile, "inbox-children-path");
      ask(`child.${childFile}`, "inbox-children-made-up");
      await settle();
      expect(answerOn("inbox-children-path")).toBeUndefined();
      expect(answerOn("inbox-children-made-up")).toBeUndefined();
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });
});
