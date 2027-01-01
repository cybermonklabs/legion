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

const storedChild = (childFile: string, parentSession?: string) =>
  new Map([
    [
      childFile,
      [
        {
          cwd: "/work",
          id: "child",
          parentSession,
          timestamp: "2026-12-28T20:00:00.000Z",
          type: "session",
        },
        { id: "c1", message: said("user", "Read the relay", 10), parentId: null, type: "message" },
        { id: "c2", message: said("assistant", "It relays.", 20), parentId: "c1", type: "message" },
      ]
        .map((entry) => `${JSON.stringify(entry)}\n`)
        .join(""),
    ],
  ]);

function storedContext(session: string, stored: ReadonlyMap<string, string>): SessionContext {
  const base = sessionContext(session);
  return {
    ...base,
    sessionManager: {
      ...base.sessionManager,
      getBranch: () => [],
      getEntries: () => [],
      getEntry: () => undefined,
      getHeader: () => ({ id: session, type: "session" }),
      getLeafId: () => null,
      getSessionFile: () => `/stored-sessions/2026-12-28T20-00-00-000Z_${session}.jsonl`,
      getStorage: () => ({
        readText: async (key: string) => {
          const text = stored.get(key);
          if (text === undefined) {
            throw Object.assign(new Error(`ENOENT: ${key}`), { code: "ENOENT" });
          }
          return text;
        },
      }),
    },
  };
}

const ask = (session: string, before: string, inbox: string) =>
  natsState.controls
    .get(agentStreamControlSubject(session))
    ?.push(JSON.stringify({ before, type: "history", v: AGENT_STREAM_PROTOCOL }), inbox);

const answerOn = (inbox: string) => natsState.published.find(({ subject }) => subject === inbox);

function newestCursor(session: string): string {
  const rows = natsState.published
    .filter(({ subject }) => subject === agentStreamFramesSubject(session))
    .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame)
    .findLast((frame) => frame.kind === "subagents");
  const cursor = rows?.kind === "subagents" ? rows.subagents[0]?.transcriptCursor : undefined;
  if (cursor === undefined) throw new Error("Expected the subagent's transcript cursor");
  return cursor;
}

describe("envoy OMP extension", () => {
  test("a subagent's row carries a cursor whose history request reads the subagent's own record through the session's store, also after the session's files move, and a path reads nothing", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-children"
    );
    const session = "ses_children";
    const parentFile = `/stored-sessions/2026-12-28T20-00-00-000Z_${session}.jsonl`;
    const childFile = path.join(parentFile.replace(/\.jsonl$/u, ""), "Scout.jsonl");
    expect(existsSync(childFile)).toBe(false);
    const stored = storedChild(childFile, parentFile);
    const context = storedContext(session, stored);
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      await replayAnswer(session, "inbox-children-watch");
      fixture.pi.events.emit("task:subagent:lifecycle", {
        agent: "task",
        description: "Read the relay",
        id: "Scout",
        sessionFile: childFile,
        status: "started",
      });
      const cursor = newestCursor(session);

      ask(session, cursor, "inbox-children-page");
      const answered = await until("the subagent's newest page", () =>
        answerOn("inbox-children-page")
      );
      const page = JSON.parse(decoder.decode(answered.data)) as AgentStreamHistoryPage;
      expect(page).toMatchObject({
        kind: "history",
        session_id: session,
        transcriptSources: { kind: "none" },
        v: 1,
      });
      expect(
        page.frames.flatMap((frame) =>
          frame.kind === "message" ? [[frame.message.role, frame.message.parts]] : []
        )
      ).toEqual([
        ["user", [{ text: "Read the relay", type: "text" }]],
        ["assistant", [{ text: "It relays.", type: "text" }]],
      ]);

      ask(session, childFile, "inbox-children-path");
      ask(session, `child.${childFile}`, "inbox-children-made-up");
      await settle();
      expect(answerOn("inbox-children-path")).toBeUndefined();
      expect(answerOn("inbox-children-made-up")).toBeUndefined();

      const movedFile = `/stored-sessions/elsewhere/${path.basename(parentFile)}`;
      Object.assign(context.sessionManager, { getSessionFile: () => movedFile });
      stored.set(
        path.join(movedFile.replace(/\.jsonl$/u, ""), "Scout.jsonl"),
        stored.get(childFile) ?? ""
      );
      stored.delete(childFile);
      ask(session, cursor, "inbox-children-moved");
      const moved = await until("the page after the session's files moved", () =>
        answerOn("inbox-children-moved")
      );
      expect(JSON.parse(decoder.decode(moved.data))).toMatchObject({ frames: page.frames });
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  for (const reason of ["fork", "new"] as const) {
    test(`a subagent's cursor ${reason === "fork" ? "still reads its record after a fork" : "reads nothing after a move to a new session"}`, async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        `./envoy.ts?agent-stream-children-${reason}`
      );
      const session = `ses_children_${reason}`;
      const moved = `ses_children_${reason}_next`;
      const childFile = `/stored-sessions/2026-12-28T20-00-00-000Z_${session}/Scout.jsonl`;
      const stored = storedChild(childFile);
      const context = storedContext(session, stored);
      const next = storedContext(moved, stored);
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      try {
        await replayAnswer(session, `inbox-${reason}-watch`);
        fixture.pi.events.emit("task:subagent:lifecycle", {
          agent: "task",
          description: "Read the relay",
          id: "Scout",
          sessionFile: childFile,
          status: "started",
        });
        const cursor = newestCursor(session);

        await fixture.handlers.get("session_before_switch")?.({ reason }, context);
        await fixture.handlers.get("session_switch")?.({ reason }, next);
        await replayAnswer(moved, `inbox-${reason}-moved-watch`);
        ask(moved, cursor, `inbox-${reason}-page`);
        if (reason === "fork") {
          const answered = await until("the subagent's page after the fork", () =>
            answerOn(`inbox-${reason}-page`)
          );
          expect(JSON.parse(decoder.decode(answered.data))).toMatchObject({
            kind: "history",
            session_id: moved,
          });
        } else {
          await settle();
          expect(answerOn(`inbox-${reason}-page`)).toBeUndefined();
        }
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, next);
      }
    });
  }

  test("a subagent's failed reply says so in its own row on the subagent's page", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-children-failed"
    );
    const session = "ses_children_failed";
    const childFile = `/stored-sessions/2026-12-28T20-00-00-000Z_${session}/Scout.jsonl`;
    const entries = [
      { cwd: "/work", id: "child", timestamp: "2026-12-28T20:00:00.000Z", type: "session" },
      { id: "c1", message: said("user", "Read the relay", 10), parentId: null, type: "message" },
      {
        id: "c2",
        message: {
          content: [],
          errorMessage: "429 Too Many Requests",
          role: "assistant",
          stopReason: "error",
          timestamp: 20,
        },
        parentId: "c1",
        type: "message",
      },
    ];
    const stored = new Map([
      [childFile, entries.map((entry) => `${JSON.stringify(entry)}\n`).join("")],
    ]);
    const context = storedContext(session, stored);
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      await replayAnswer(session, "inbox-failed-watch");
      fixture.pi.events.emit("task:subagent:lifecycle", {
        agent: "task",
        description: "Read the relay",
        id: "Scout",
        sessionFile: childFile,
        status: "started",
      });
      ask(session, newestCursor(session), "inbox-failed-page");
      const answered = await until("the subagent's page", () => answerOn("inbox-failed-page"));
      const { frames } = JSON.parse(decoder.decode(answered.data)) as AgentStreamHistoryPage;
      expect(
        frames.flatMap((frame) =>
          frame.kind === "message" ? [[frame.message.role, frame.message.failure]] : []
        )
      ).toEqual([
        ["user", undefined],
        ["assistant", { title: "Oh My Pi reply failed", words: "429 Too Many Requests" }],
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a subagent's page describes its tool calls from its own record, with no start time or to-do changes from the parent", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-children-described"
    );
    const session = "ses_children_described";
    const childFile = `/stored-sessions/2026-12-28T20-00-00-000Z_${session}/Scout.jsonl`;
    const tasks = (status: string) => [{ name: "Ship", tasks: [{ content: "Write", status }] }];
    const entries = [
      { cwd: "/work", id: "child", timestamp: "2026-12-28T20:00:00.000Z", type: "session" },
      { id: "c1", message: said("user", "Read the relay", 10), parentId: null, type: "message" },
      ...[
        ["run-1", "bash", { command: "ls" }, { exitCode: 2 }],
        ["plan-1", "todo", { op: "init" }, { op: "init", phases: tasks("completed") }],
      ].flatMap(([id, name, args, details], index) => [
        {
          id: `call-${index}`,
          message: {
            content: [{ arguments: args, id, name, type: "toolCall" }],
            role: "assistant",
            timestamp: 20 + index * 10,
          },
          parentId: index === 0 ? "c1" : `result-${index - 1}`,
          type: "message",
        },
        {
          id: `result-${index}`,
          message: {
            content: [{ text: "done", type: "text" }],
            details,
            isError: false,
            role: "toolResult",
            timestamp: 25 + index * 10,
            toolCallId: id,
            toolName: name,
          },
          parentId: `call-${index}`,
          type: "message",
        },
      ]),
    ];
    const stored = new Map([
      [childFile, entries.map((entry) => `${JSON.stringify(entry)}\n`).join("")],
    ]);
    const context = storedContext(session, stored);
    Object.assign(context.sessionManager, {
      getBranch: () => [
        {
          customType: "tool_execution_start",
          data: { startedAt: "2026-12-28T20:00:01.000Z", toolCallId: "run-1", toolName: "bash" },
          id: "parent-start",
          type: "custom",
        },
        {
          id: "parent-plan",
          message: {
            details: { op: "init", phases: tasks("pending") },
            role: "toolResult",
            toolCallId: "plan-0",
            toolName: "todo",
          },
          type: "message",
        },
      ],
    });
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      await replayAnswer(session, "inbox-described-watch");
      fixture.pi.events.emit("task:subagent:lifecycle", {
        agent: "task",
        description: "Read the relay",
        id: "Scout",
        sessionFile: childFile,
        status: "started",
      });
      ask(session, newestCursor(session), "inbox-described-page");
      const answered = await until("the subagent's described page", () =>
        answerOn("inbox-described-page")
      );
      const { frames } = JSON.parse(decoder.decode(answered.data)) as AgentStreamHistoryPage;
      expect(
        frames.flatMap((frame) =>
          frame.kind === "message"
            ? frame.message.parts.flatMap((part) => (part.type === "tool-call" ? [part] : []))
            : []
        )
      ).toEqual([
        expect.objectContaining({
          kind: "execute",
          toolCallId: "run-1",
          view: { command: "ls", kind: "execute" },
        }),
        expect.objectContaining({ kind: "plan", toolCallId: "plan-1", view: { kind: "plan" } }),
      ]);
      expect(
        frames.some(
          (frame) =>
            frame.kind === "message" &&
            frame.message.parts.some((part) => part.type === "tool-call" && "startedAt" in part)
        )
      ).toBe(false);
      expect(
        frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame.result] : []))
      ).toEqual([
        expect.objectContaining({
          endedAt: 25,
          status: "completed",
          view: { exitCode: 2, kind: "execute" },
        }),
        expect.objectContaining({
          endedAt: 35,
          status: "completed",
          view: {
            kind: "plan",
            plan: { entries: [{ content: "Write", phase: "Ship", status: "completed" }] },
          },
        }),
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a subagent names the task call that started it, and that call's result names the subagent as it starts and ends", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-children-call"
    );
    const session = "ses_children_call";
    const childFile = `/stored-sessions/2026-12-28T20-00-00-000Z_${session}/Scout.jsonl`;
    const context = storedContext(session, storedChild(childFile));
    const task = { description: "Read the relay", id: "Scout", agent: "scout" };
    Object.assign(context.sessionManager, {
      getBranch: () => [
        {
          id: "call",
          message: {
            content: [
              { arguments: { tasks: [task] }, id: "call-task", name: "task", type: "toolCall" },
            ],
            role: "assistant",
            timestamp: 10,
          },
          parentId: null,
          type: "message",
        },
        {
          id: "result",
          message: {
            content: [{ text: "Started 1 subagent", type: "text" }],
            isError: false,
            role: "toolResult",
            timestamp: 20,
            toolCallId: "call-task",
            toolName: "task",
          },
          parentId: "call",
          type: "message",
        },
      ],
    });
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const frames = () =>
      natsState.published
        .filter(({ subject }) => subject === agentStreamFramesSubject(session))
        .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame);
    const children = () =>
      frames().flatMap((frame) =>
        frame.kind === "tool-result" &&
        frame.result.toolCallId === "call-task" &&
        frame.result.view?.kind === "subagent"
          ? [frame.result.view.children.map(({ id, state }) => [id, state])]
          : []
      );
    try {
      await replayAnswer(session, "inbox-call-watch");
      const payload = {
        agent: "scout",
        agentSource: "bundled",
        description: "Read the relay",
        detached: true,
        id: "Scout",
        index: 0,
        parentToolCallId: "call-task",
        sessionFile: childFile,
      };
      fixture.pi.events.emit("task:subagent:lifecycle", { ...payload, status: "started" });
      fixture.pi.events.emit("task:subagent:lifecycle", { ...payload, status: "completed" });
      const rows = frames().flatMap((frame) => (frame.kind === "subagents" ? frame.subagents : []));
      expect(rows.map(({ state, toolCallId }) => [state, toolCallId])).toEqual([
        ["running", "call-task"],
        ["completed", "call-task"],
      ]);
      expect(children()).toEqual([[["Scout", "running"]], [["Scout", "completed"]]]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });
});
