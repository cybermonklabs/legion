import { describe, expect, spyOn, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import type { AsyncJob } from "@legion/pi-shared/pi-types";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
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

type Entry = Readonly<Record<string, unknown>> & { readonly id: string };
type SubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;
const TASK_CALL = "toolu_0139ELP6Uw79tYSxqVy41nYw";
const at = (time: string) => Date.parse(`2026-12-18T${time}Z`);
const recorded = (name: string, leaf = "session.jsonl") => {
  const file = path.join(import.meta.dir, "../test/fixtures", name, leaf);
  const entries = readFileSync(file, "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line) as Entry);
  const upTo = (id: string) => entries.slice(0, entries.findIndex((entry) => entry.id === id) + 1);
  return { entries, file, folder: file.slice(0, -".jsonl".length), upTo };
};
const hostChild = (folder: string, id: string, status: string) => ({
  createdAt: at("08:47:03.000"),
  id,
  kind: "sub" as const,
  session: { sessionManager: { getSessionId: () => `ses_${id}` } },
  sessionFile: `${folder}/${id}.jsonl`,
  status,
});
const recordedContext = (
  session: string,
  file: string | undefined,
  branch: () => readonly unknown[]
): SessionContext => {
  const context = storedContext(session, new Map());
  Object.assign(context.sessionManager, {
    getBranch: branch,
    getSessionFile: () => file,
    getStorage: () => ({ readText: (key: string) => readFile(key, "utf8") }),
  });
  return context;
};
const rows = (session: string, from = 0) =>
  natsState.published
    .slice(from)
    .filter(({ subject }) => subject === agentStreamFramesSubject(session))
    .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame)
    .findLast((frame): frame is SubagentsFrame => frame.kind === "subagents")?.subagents;
const states = (session: string, from = 0) =>
  rows(session, from)?.map(({ id, state }) => `${id}:${state}`);
const watched = async (session: string) => {
  const from = natsState.published.length;
  const replay = await replayAnswer(session, `inbox-${session}-${from}`);
  await until(`${session}'s subagents`, () => rows(session, from));
  return { from, replay };
};

describe("subagents read again from the session's records", () => {
  const after = (parent: Entry | undefined, id: string, entry: Record<string, unknown>): Entry => ({
    id,
    parentId: parent?.id ?? null,
    timestamp: "2026-12-18T09:00:00.000Z",
    ...entry,
  });
  const person = { type: "message", message: { content: "Next.", role: "user", timestamp: 1 } };
  const started = async (
    query: string,
    session: string,
    file: string,
    branch: () => readonly unknown[]
  ) => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
    const context = recordedContext(session, file, branch);
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    return { context, fixture };
  };
  const callChildren = (frames: readonly Readonly<Record<string, unknown>>[]) => {
    const call = (frames as readonly AgentStreamFrame[]).find(
      (frame): frame is Extract<AgentStreamFrame, { kind: "tool-result" }> =>
        frame.kind === "tool-result" && frame.result.toolCallId === TASK_CALL
    );
    return call?.result.view?.kind === "subagent" ? call.result.view.children : undefined;
  };
  const opens = async (session: string, cursor: string | undefined) => {
    const inbox = `inbox-${session}-page-${natsState.published.length}`;
    ask(session, cursor ?? "", inbox);
    const answered = await until("the child's page", () => answerOn(inbox));
    const page = JSON.parse(decoder.decode(answered.data)) as AgentStreamHistoryPage;
    return page.frames.flatMap((frame) => (frame.kind === "message" ? [frame.message.role] : []));
  };

  test("after a restart, a child that ended shows its end, one that runs shows running, one whose process is gone reads incomplete, and each opens its transcript", async () => {
    const { file, folder, upTo } = recorded("omp-subagents");
    const branch = upTo("c0f90880");
    for (const [host, state] of [
      ["running", "running"],
      ["idle", "incomplete"],
      [undefined, "incomplete"],
    ] as const) {
      const session = `ses_restart_${host ?? "unknown"}`;
      testAgentRoster().length = 0;
      if (host !== undefined) testAgentRoster().push(hostChild(folder, "DefiniteSparrow", host));
      const { context, fixture } = await started(session, session, file, () => branch);
      try {
        const { from, replay } = await watched(session);
        expect(
          rows(session, from)?.map(({ endedAt, id, startedAt, state, toolCallId }) => ({
            endedAt,
            id,
            startedAt,
            state,
            toolCallId,
          }))
        ).toEqual([
          {
            endedAt: at("08:47:02.406") + 4396,
            id: "ChronicPerch",
            startedAt: at("08:47:02.406"),
            state: "completed",
            toolCallId: TASK_CALL,
          },
          {
            endedAt: state === "running" ? undefined : expect.any(Number),
            id: "DefiniteSparrow",
            startedAt: at("08:47:02.406"),
            state,
            toolCallId: TASK_CALL,
          },
        ]);
        expect(
          callChildren(replay.frames)?.map(({ id, state, transcriptCursor }) => [
            id,
            state,
            transcriptCursor === rows(session)?.find((row) => row.id === id)?.transcriptCursor,
          ])
        ).toEqual([
          ["ChronicPerch", "completed", true],
          ["DefiniteSparrow", state, true],
        ]);
        for (const row of rows(session) ?? []) {
          expect(await opens(session, row.transcriptCursor)).toContain("user");
        }
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    }
  });

  test("a resume back to a session lists its children again, and the session between lists none", async () => {
    const { entries, file } = recorded("omp-subagents");
    const session = "ses_resumed";
    const { context, fixture } = await started("resumed", session, file, () => entries);
    try {
      const { from } = await watched(session);
      expect(states(session, from)).toEqual([
        "ChronicPerch:completed",
        "DefiniteSparrow:completed",
      ]);
      expect(
        rows(session, from)?.map(({ endedAt, startedAt }) => (endedAt ?? 0) - (startedAt ?? 0))
      ).toEqual([4396, 4711]);
      await fixture.handlers.get("session_switch")?.(
        { reason: "new" },
        recordedContext("ses_between", undefined, () => [])
      );
      expect(states("ses_between", (await watched("ses_between")).from)).toEqual([]);

      await fixture.handlers.get("session_switch")?.({ reason: "resume" }, context);
      expect(states(session, (await watched(session)).from)).toEqual([
        "ChronicPerch:completed",
        "DefiniteSparrow:completed",
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a move within the session keeps the list as it is, and draws the children of a task call the list did not hold", async () => {
    const { entries, file, folder, upTo } = recorded("omp-subagents");
    let branch: readonly unknown[] = upTo("a8df3019");
    const session = "ses_moved";
    const { context, fixture } = await started("moved", session, file, () => branch);
    try {
      await watched(session);
      expect(states(session)).toEqual([]);
      fixture.pi.events.emit("task:subagent:lifecycle", {
        id: "Scout",
        sessionFile: `${folder}/Scout.jsonl`,
        status: "started",
      });
      branch = entries;
      await fixture.handlers.get("session_tree")?.({}, context);
      expect(states(session)).toEqual(["Scout:running"]);
      const { replay } = await watched(session);
      expect(callChildren(replay.frames)?.map(({ id, state }) => `${id}:${state}`)).toEqual([
        "ChronicPerch:completed",
        "DefiniteSparrow:completed",
      ]);

      testAgentRoster().push(hostChild(folder, "Scout", "idle"));
      branch = upTo("a8df3019");
      await fixture.handlers.get("session_tree")?.({}, context);
      expect(states(session)).toEqual(["Scout:running"]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("after a plugin restart, a running child's own running subagent is listed from the host's agent list and opens its transcript, and another session's is not listed", async () => {
    const { file, folder, upTo } = recorded("omp-nested");
    testAgentRoster().push(
      hostChild(folder, "BadCaterpillar", "running"),
      hostChild(`${folder}/BadCaterpillar`, "BadCaterpillar.UpsetTahr", "running"),
      hostChild(`${path.dirname(folder)}/other-session`, "Stranger", "running")
    );
    const session = "ses_nested_restart";
    const { context, fixture } = await started(session, session, file, () => upTo("008623bb"));
    try {
      const { from } = await watched(session);
      expect(
        rows(session, from)?.map(({ id, startedAt, state, toolCallId }) => ({
          id,
          startedAt,
          state,
          toolCallId,
        }))
      ).toEqual([
        {
          id: "BadCaterpillar",
          startedAt: Date.parse("2026-12-19T22:19:27.873Z"),
          state: "running",
          toolCallId: "toolu_012DTiLYzYSfeqm19gwjXm6g",
        },
        {
          id: "BadCaterpillar.UpsetTahr",
          startedAt: at("08:47:03.000"),
          state: "running",
          toolCallId: undefined,
        },
      ]);
      expect(await opens(session, rows(session)?.[1]?.transcriptCursor)).toContain("user");
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a running child's own subagent reaches the pinned list live through the child's instance, with its progress, its transcript and its end", async () => {
    const { file, folder, upTo } = recorded("omp-nested");
    testAgentRoster().push(hostChild(folder, "BadCaterpillar", "running"));
    const session = "ses_nested_live";
    const { context, fixture } = await started(session, session, file, () => upTo("008623bb"));
    const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${session}`);
    const child = createPi();
    await envoyExtension(child.pi);
    const childContext = recordedContext("ses_child", `${folder}/BadCaterpillar.jsonl`, () => []);
    await child.handlers.get("session_start")?.({}, childContext);
    const grandchild = {
      agent: "task",
      id: "BadCaterpillar.UpsetTahr",
      parentToolCallId: "toolu_child_task",
      sessionFile: `${folder}/BadCaterpillar/BadCaterpillar.UpsetTahr.jsonl`,
    };
    try {
      await watched(session);
      expect(states(session)).toEqual(["BadCaterpillar:running"]);
      child.pi.events.emit("task:subagent:lifecycle", { ...grandchild, status: "started" });
      expect(states(session)).toEqual([
        "BadCaterpillar:running",
        "BadCaterpillar.UpsetTahr:running",
      ]);
      child.pi.events.emit("task:subagent:progress", {
        progress: {
          currentTool: "bash",
          currentToolArgs: "sleep 90",
          id: grandchild.id,
          toolCount: 1,
        },
      });
      await until("the grandchild's progress", () => rows(session)?.[1]?.toolCount === 1);
      expect(rows(session)?.[1]?.activity).toBe("bash: sleep 90");
      expect(await opens(session, rows(session)?.[1]?.transcriptCursor)).toContain("user");
      child.pi.events.emit("task:subagent:lifecycle", { ...grandchild, status: "completed" });
      expect(states(session)).toEqual([
        "BadCaterpillar:running",
        "BadCaterpillar.UpsetTahr:completed",
      ]);
    } finally {
      await child.handlers.get("session_shutdown")?.({}, childContext);
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a child an earlier process left running reads incomplete from the next process's start, and leaves when a later turn starts", async () => {
    const { file, upTo } = recorded("omp-subagents");
    const base = upTo("c0f90880");
    const activation = after(base.at(-1), "activation", {
      customType: "session_activation",
      data: {},
      type: "custom",
    });
    for (const [name, branch, expected] of [
      [
        "activated",
        [...base, activation],
        ["ChronicPerch:completed", "DefiniteSparrow:incomplete"],
      ],
      ["activated-turn", [...base, activation, after(activation, "next", person)], []],
      ["turn", [...base, after(base.at(-1), "next", person)], ["DefiniteSparrow:incomplete"]],
    ] as const) {
      const session = `ses_process_${name}`;
      const { context, fixture } = await started(session, session, file, () => branch);
      try {
        expect(states(session, (await watched(session)).from)).toEqual([...expected]);
        if (name === "activated") {
          expect(rows(session)?.[1]?.endedAt).toBe(at("09:00:00.000"));
        }
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    }
  });

  test("a plugin loaded again in the middle of a turn lists the children that still run as running and the one whose process is gone as incomplete, then follows their ends", async () => {
    const { file, folder, upTo } = recorded("omp-subagents");
    testAgentRoster().push(
      hostChild(folder, "ChronicPerch", "running"),
      hostChild(folder, "DefiniteSparrow", "aborted"),
      hostChild(folder, "Wren", "running")
    );
    const session = "ses_reloaded_mid_turn";
    const { context, fixture } = await started(session, session, file, () => upTo("2ce596cc"));
    try {
      expect(states(session, (await watched(session)).from)).toEqual([
        "ChronicPerch:running",
        "DefiniteSparrow:incomplete",
        "Wren:running",
      ]);
      for (const [id, status] of [
        ["ChronicPerch", "completed"],
        ["Wren", "failed"],
      ]) {
        fixture.pi.events.emit("task:subagent:lifecycle", {
          id,
          sessionFile: `${folder}/${id}.jsonl`,
          status,
        });
      }
      expect(states(session)).toEqual([
        "ChronicPerch:completed",
        "DefiniteSparrow:incomplete",
        "Wren:failed",
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });
});

describe("a call whose work runs on in the background", () => {
  const BASH_CALL = "toolu_015qrVFXymijfbsA919oL6Ti";
  const BASH_ANSWERED = 1797718847938;
  const stored = (session: string) => `/stored-sessions/2026-12-19T22-19-40-000Z_${session}.jsonl`;
  const running = (id: string, startTime: number, type = "bash"): AsyncJob => ({
    id,
    label: id,
    startTime,
    status: "running",
    type,
    ...(type === "task" && { agentId: id }),
  });
  const ended = (job: AsyncJob, status: AsyncJob["status"], endTime?: number): AsyncJob => ({
    ...job,
    status,
    ...(endTime !== undefined && { endTime }),
  });
  const booted = async (
    query: string,
    session: string,
    file: string,
    branch: () => readonly unknown[],
    jobs: readonly AsyncJob[]
  ) => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    testAgentRoster().length = 0;
    const agents = new Map<string, "idle" | "running">();
    for (const { agentId, id, status, type } of jobs) {
      if (type !== "task") continue;
      const agent = agentId ?? id;
      if (status === "running" || !agents.has(agent)) {
        agents.set(agent, status === "running" ? "running" : "idle");
      }
    }
    for (const [id, state] of agents) {
      testAgentRoster().push(hostChild(file.replace(/\.jsonl$/, ""), id, state));
    }
    const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
    const host = {
      recent: jobs.filter((job) => job.status !== "running"),
      running: jobs.filter((job) => job.status === "running"),
    };
    const context = Object.assign(recordedContext(session, file, branch), {
      getAsyncJobSnapshot: () => ({
        delivery: { delivering: false, pendingJobIds: [], queued: 0 },
        ...host,
      }),
      isIdle: () => true,
    });
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    return { context, fixture, host };
  };
  const result = (frames: readonly unknown[], id: string) => {
    const frame = (frames as readonly AgentStreamFrame[]).findLast(
      (each) => each.kind === "tool-result" && each.result.toolCallId === id
    );
    return frame?.kind === "tool-result" ? frame.result : undefined;
  };
  const status = (frames: readonly unknown[], id: string) => result(frames, id)?.status ?? "none";
  const published = (session: string) =>
    natsState.published
      .filter(({ subject }) => subject === agentStreamFramesSubject(session))
      .map(({ data }) => JSON.parse(decoder.decode(data)));
  const live = (session: string, id: string) => status(published(session), id);
  const sameEnd = (session: string, call: string) =>
    until(`${call}'s end as the subagents list shows it`, () => {
      const listed = (rows(session) ?? []).filter(({ toolCallId }) => toolCallId === call);
      const end = Math.max(...listed.map(({ endedAt }) => endedAt ?? Number.NaN));
      return listed.length > 0 && result(published(session), call)?.endedAt === end
        ? end
        : undefined;
    });
  const through = (entries: readonly Entry[], branch: Entry[], id: string) => {
    branch.push(...entries.slice(branch.length, entries.findIndex((each) => each.id === id) + 1));
    return branch.at(-1);
  };

  test("a task whose subagents run on reads running until the last one ends, whose ends an async result and a wait result bring, live and in a replay", async () => {
    const { entries, file, upTo } = recorded("omp-subagents");
    const branch = [...upTo("52f9fadb")];
    const session = "ses_background_task";
    const started = at("08:47:02.400");
    const { context, fixture } = await booted("background-task", session, file, () => branch, [
      running("ChronicPerch", started, "task"),
      running("DefiniteSparrow", started, "task"),
    ]);
    try {
      expect(status((await watched(session)).replay.frames, TASK_CALL)).toBe("in_progress");
      const delivered = through(entries, branch, "c0f90880");
      const message = {
        ...delivered,
        role: "custom",
        timestamp: Date.parse(`${delivered?.timestamp}`),
      };
      await fixture.handlers.get("message_end")?.({ message }, context);
      expect(live(session, TASK_CALL)).not.toBe("completed");
      expect(status((await watched(session)).replay.frames, TASK_CALL)).toBe("in_progress");

      const waited = through(entries, branch, "c54a8429");
      await fixture.handlers.get("message_end")?.({ message: waited?.message }, context);
      await until("the task call ends live", () => live(session, TASK_CALL) === "completed");
      const replayed = (await watched(session)).replay.frames;
      expect(status(replayed, TASK_CALL)).toBe("completed");
      expect(result(replayed, TASK_CALL)?.endedAt).toBe(Date.parse("2026-12-18T08:47:07.115Z"));
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a task call ends live with the host's end of its last subagent, as the subagents list does", async () => {
    const { file, upTo } = recorded("omp-subagents");
    const session = "ses_background_lifecycle";
    const started = at("08:47:02.400");
    const branch = upTo("52f9fadb");
    const { context, fixture } = await booted("background-lifecycle", session, file, () => branch, [
      running("ChronicPerch", started, "task"),
      running("DefiniteSparrow", started, "task"),
    ]);
    try {
      await watched(session);
      for (const [id, status] of [
        ["ChronicPerch", "started"],
        ["DefiniteSparrow", "started"],
        ["ChronicPerch", "completed"],
        ["DefiniteSparrow", "aborted"],
      ]) {
        expect(live(session, TASK_CALL)).not.toBe("incomplete");
        fixture.pi.events.emit("task:subagent:lifecycle", {
          id,
          parentToolCallId: TASK_CALL,
          status,
        });
      }
      await until("the task call ends live", () => live(session, TASK_CALL) === "incomplete");
      expect(states(session)).toEqual(["ChronicPerch:completed", "DefiniteSparrow:incomplete"]);
      await sameEnd(session, TASK_CALL);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a task call ends live when the async result of its one subagent reaches the view, with no wait after it", async () => {
    const call = "toolu_012DTiLYzYSfeqm19gwjXm6g";
    const { entries, file, upTo } = recorded("omp-nested");
    const branch = [...upTo("008623bb")];
    const session = "ses_background_result";
    const { context, fixture } = await booted("background-result", session, file, () => branch, [
      running("BadCaterpillar", 1797718767000, "task"),
    ]);
    try {
      expect(status((await watched(session)).replay.frames, call)).toBe("in_progress");
      const delivered = through(entries, branch, "20d0c758");
      const message = {
        ...delivered,
        role: "custom",
        timestamp: Date.parse(`${delivered?.timestamp}`),
      };
      await fixture.handlers.get("message_end")?.({ message }, context);
      await until("the task call ends live", () => live(session, call) === "completed");
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a command the host still runs reads running after a reload, though two waits found it running, and ends live by the wait that took its end", async () => {
    const { entries, upTo } = recorded(
      "omp-nested/session/BadCaterpillar",
      "BadCaterpillar.UpsetTahr.jsonl"
    );
    const branch = [...upTo("a7ec86b4")];
    const session = "ses_background_reloaded";
    const file = stored(session);
    const { context, fixture } = await booted("background-reloaded", session, file, () => branch, [
      running("bg_3", BASH_ANSWERED - 5),
    ]);
    try {
      const replay = await replayAnswer(session, "inbox-background-reloaded");
      expect(status(replay.frames, BASH_CALL)).toBe("in_progress");
      const waited = through(entries, branch, "ef65f397");
      await fixture.handlers.get("message_end")?.({ message: waited?.message }, context);
      await until("the command ends live", () => live(session, BASH_CALL) === "completed");
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("after a restart a command with no recorded end reads incomplete, also when a later job took its id, and one whose end the branch holds reads that end", async () => {
    const { entries, upTo } = recorded(
      "omp-nested/session/BadCaterpillar",
      "BadCaterpillar.UpsetTahr.jsonl"
    );
    const read = [];
    for (const [name, branch, jobs] of [
      ["gone", upTo("a7ec86b4"), []],
      ["reused", upTo("a7ec86b4"), [running("bg_3", BASH_ANSWERED + 60_000)]],
      ["ended", entries, []],
    ] as const) {
      const session = `ses_background_${name}`;
      const { context, fixture } = await booted(
        `background-${name}`,
        session,
        stored(session),
        () => branch,
        jobs
      );
      try {
        const replay = await replayAnswer(session, `inbox-background-${name}`);
        read.push([name, status(replay.frames, BASH_CALL)]);
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    }
    expect(read).toEqual([
      ["gone", "incomplete"],
      ["reused", "incomplete"],
      ["ended", "completed"],
    ]);
  });

  test("after a restart, a task call older than the replay reads the end its async result recorded when a page back reaches it", async () => {
    const call = "toolu_012DTiLYzYSfeqm19gwjXm6g";
    const { entries, file } = recorded("omp-nested");
    const branch: Entry[] = [...entries];
    for (let index = 0; index < 210; index += 1) {
      const time = Date.parse("2026-12-19T22:30:00.000Z") + index * 1_000;
      branch.push({
        id: `later${index}`,
        message: said("user", `note ${index}`, time),
        parentId: branch.at(-1)?.id ?? null,
        timestamp: new Date(time).toISOString(),
        type: "message",
      });
    }
    const session = "ses_background_paged";
    const { context, fixture } = await booted("background-paged", session, file, () => branch, []);
    try {
      const replay = await replayAnswer(session, "inbox-background-paged");
      expect(status(replay.frames, call)).toBe("none");
      const read: string[] = [];
      let cursor = replay.earlier;
      while (typeof cursor === "string" && read.length < 3) {
        const inbox = `inbox-background-paged-${read.length}`;
        ask(session, cursor, inbox);
        const answered = await until("the earlier page", () => answerOn(inbox));
        const page = JSON.parse(decoder.decode(answered.data)) as AgentStreamHistoryPage;
        read.push(status(page.frames, call));
        cursor = page.earlier;
      }
      expect(read.filter((each) => each !== "none")).toEqual(["completed"]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  const bashRecord = () =>
    recorded("omp-nested/session/BadCaterpillar", "BadCaterpillar.UpsetTahr.jsonl");
  const toolEnd = (name: string) => ({
    message: {
      content: [{ text: "Done.", type: "text" }],
      isError: false,
      role: "toolResult",
      timestamp: Date.now(),
      toolCallId: `toolu_${name}`,
      toolName: "write",
    },
  });
  const endsLive = (session: string, call: string) =>
    until(`${call} ends live`, () => {
      const shown = result(published(session), call);
      return shown === undefined || shown.status === "in_progress" ? undefined : shown;
    });

  test("a command killed through proc:// after more than five later jobs settled reads the end the kill recorded, live, in a replay and after a restart", async () => {
    const { upTo } = bashRecord();
    const killedAt = BASH_ANSWERED + 60_000;
    const later = Array.from({ length: 6 }, (_, index) =>
      ended(running(`bg_${index + 4}`, BASH_ANSWERED + index + 1), "completed", killedAt - 1)
    );
    const killRecord = (name: string, jobs: unknown[], cancelled: unknown[]): Entry[] => {
      const call = `toolu_kill_${name}`;
      const at = new Date(killedAt).toISOString();
      const toolCall = { arguments: { content: "", path: "proc://bg_3/kill" }, id: call };
      return [
        {
          id: `ask-${name}`,
          message: {
            content: [{ ...toolCall, name: "write", type: "toolCall" }],
            role: "assistant",
            timestamp: killedAt - 1,
          },
          parentId: "a7ec86b4",
          timestamp: at,
          type: "message",
        },
        {
          id: `kill-${name}`,
          message: {
            content: [{ text: "Cancelled.", type: "text" }],
            details: { proc: { cancelled, jobs, op: "cancel" } },
            isError: false,
            role: "toolResult",
            timestamp: killedAt,
            toolCallId: call,
            toolName: "write",
          },
          parentId: `ask-${name}`,
          timestamp: at,
          type: "message",
        },
      ];
    };
    const shownAs = (shown: { endedAt?: number; status: string } | undefined) => [
      shown?.status ?? "none",
      shown?.endedAt,
    ];
    const read: unknown[] = [];
    for (const [name, jobs, cancelled] of [
      [
        "killed",
        [{ durationMs: 40_000, id: "bg_3", label: "sleep 90", status: "cancelled", type: "bash" }],
        [{ id: "bg_3", status: "cancelled" }],
      ],
      [
        "settled",
        [
          {
            durationMs: 30_000,
            id: "bg_3",
            label: "sleep 90",
            settledAtMs: BASH_ANSWERED + 30_000,
            status: "completed",
            type: "bash",
          },
        ],
        [{ id: "bg_3", status: "already_completed" }],
      ],
      ["cancelled-only", [], [{ id: "bg_3", status: "cancelled" }]],
      ["not-found", [], [{ id: "bg_3", status: "not_found" }]],
    ] as const) {
      const record = killRecord(name, [...jobs], [...cancelled]);
      const branch: Entry[] = [...upTo("a7ec86b4")];
      const session = `ses_background_kill_${name}`;
      const { context, fixture, host } = await booted(
        `background-kill-${name}`,
        session,
        stored(session),
        () => branch,
        [running("bg_3", BASH_ANSWERED - 5)]
      );
      const shown: unknown[] = [name];
      try {
        await replayAnswer(session, `inbox-kill-${name}`);
        host.running = [];
        host.recent = later;
        branch.push(...record);
        await fixture.handlers.get("message_end")?.({ message: record[1]?.message }, context);
        if (name !== "not-found") await endsLive(session, BASH_CALL);
        const replay = await replayAnswer(session, `inbox-kill-${name}-replay`);
        shown.push(shownAs(result(published(session), BASH_CALL)));
        shown.push(shownAs(result(replay.frames, BASH_CALL)));
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
      const restarted = `${session}_restarted`;
      const again = await booted(
        `background-kill-${name}-restarted`,
        restarted,
        stored(restarted),
        () => branch,
        []
      );
      try {
        const replay = await replayAnswer(restarted, `inbox-kill-${name}-restarted`);
        shown.push(shownAs(result(replay.frames, BASH_CALL)));
      } finally {
        await again.fixture.handlers.get("session_shutdown")?.({}, again.context);
      }
      read.push(shown);
    }
    const killed = ["incomplete", BASH_ANSWERED + 40_000];
    const settled = ["completed", BASH_ANSWERED + 30_000];
    expect(read).toEqual([
      ["killed", killed, killed, killed],
      ["settled", settled, settled, settled],
      ["cancelled-only", ...Array(3).fill(["incomplete", killedAt])],
      [
        "not-found",
        ["none", undefined],
        ["in_progress", BASH_ANSWERED],
        ["incomplete", BASH_ANSWERED],
      ],
    ]);
  });

  test("a command that ends with no async result reads how the host's list says it ended: killed through proc:// at that tool's end, killed while no turn runs at the next turn's start, silent at the turn's end", async () => {
    const { upTo } = bashRecord();
    const job = running("bg_3", BASH_ANSWERED - 5);
    const endTime = BASH_ANSWERED + 30_000;
    const read: unknown[] = [];
    for (const [name, hook, event, settled] of [
      ["killed", "message_end", toolEnd("kill"), ended(job, "cancelled")],
      ["idle-killed", "turn_start", {}, ended(job, "cancelled", endTime)],
      ["silent", "agent_end", { messages: [] }, ended(job, "completed", endTime)],
    ] as const) {
      const session = `ses_background_${name}`;
      const { context, fixture, host } = await booted(
        `background-${name}`,
        session,
        stored(session),
        () => upTo("a7ec86b4"),
        [job]
      );
      try {
        const replay = await replayAnswer(session, `inbox-background-${name}`);
        expect(status(replay.frames, BASH_CALL)).toBe("in_progress");
        host.running = [];
        host.recent = [settled];
        const before = Date.now();
        await fixture.handlers.get(hook)?.(event, context);
        const { endedAt, status: shown } = await endsLive(session, BASH_CALL);
        const when = endedAt === endTime ? "host's end" : (endedAt ?? 0) >= before && "read";
        read.push([name, shown, when]);
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    }
    expect(read).toEqual([
      ["killed", "incomplete", "read"],
      ["idle-killed", "incomplete", "host's end"],
      ["silent", "completed", "host's end"],
    ]);
  });

  test("a call whose work runs on reads incomplete at the session's end, as Oh My Pi cancels the work then, or the end its host list records for a job that settled just before; a restart reads the job as the host lists it then", async () => {
    const { upTo } = bashRecord();
    const job = running("bg_3", BASH_ANSWERED - 5);
    const read: unknown[] = [];
    for (const name of ["runs", "settled", "ends-later"] as const) {
      const session = `ses_background_stop_${name}`;
      const boot = (query: string, jobs: readonly AsyncJob[]) =>
        booted(query, session, stored(session), () => upTo("a7ec86b4"), jobs);
      const first = await boot(`background-stop-${name}`, [job]);
      const replay = await replayAnswer(session, `inbox-background-stop-${name}`);
      const live = status(replay.frames, BASH_CALL);
      const hostEnd = Date.now() - 1;
      if (name === "settled") {
        first.host.running = [];
        first.host.recent = [ended(job, "completed", hostEnd)];
      }
      const before = Date.now();
      await first.fixture.handlers.get("session_shutdown")?.({}, first.context);
      const after = Date.now();
      const listedEnd = name === "settled" ? hostEnd : Date.now();
      const when = (shown: { endedAt?: number; status: string } | undefined, hostSays: number) => {
        const endedAt = shown?.endedAt ?? Number.NaN;
        const at =
          endedAt === hostSays
            ? "its end"
            : endedAt >= before && endedAt <= after
              ? "at the stop"
              : endedAt;
        return shown?.status === "in_progress" ? [shown.status] : [shown?.status ?? "none", at];
      };
      const stopped = when(result([...replay.frames, ...published(session)], BASH_CALL), hostEnd);
      const listed = name === "runs" ? [job] : [ended(job, "completed", listedEnd)];
      const again = await boot(`background-stop-${name}-again`, listed);
      try {
        const next = await replayAnswer(session, `inbox-background-stop-${name}-again`);
        read.push([name, live, stopped, when(result(next.frames, BASH_CALL), listedEnd)]);
      } finally {
        await again.fixture.handlers.get("session_shutdown")?.({}, again.context);
      }
    }
    expect(read).toEqual([
      ["runs", "in_progress", ["incomplete", "at the stop"], ["in_progress"]],
      ["settled", "in_progress", ["completed", "its end"], ["completed", "its end"]],
      ["ends-later", "in_progress", ["incomplete", "at the stop"], ["completed", "its end"]],
    ]);
  });

  test("after a restart each task call of one subagent ends with its own job, whatever order the host lists the jobs in, and the later call runs on while its job does", async () => {
    const start = Date.parse("2026-12-20T10:00:00.000Z");
    const entry = (
      id: string,
      time: number,
      fields: Readonly<Record<string, unknown>> | undefined,
      message?: Readonly<Record<string, unknown>>
    ) => ({
      id,
      timestamp: new Date(time).toISOString(),
      ...(message === undefined
        ? { type: "custom", ...fields }
        : { message: { ...message, timestamp: time }, type: "message" }),
    });
    const turn = (call: string, jobId: string, time: number) => [
      entry(`ask-${call}`, time, undefined, {
        content: [{ arguments: {}, id: call, name: "task", type: "toolCall" }],
        role: "assistant",
      }),
      entry(`start-${call}`, time + 1_000, {
        customType: "tool_execution_start",
        data: { startedAt: new Date(time + 1_000).toISOString(), toolCallId: call },
      }),
      entry(`answer-${call}`, time + 4_000, undefined, {
        content: [{ text: "Started", type: "text" }],
        details: {
          async: { jobId, state: "running", type: "task" },
          progress: [{ id: "Scout", status: "running" }],
        },
        isError: false,
        role: "toolResult",
        toolCallId: call,
        toolName: "task",
      }),
    ];
    const branch = [...turn("first", "Scout", start), ...turn("second", "Scout-2", start + 40_000)];
    const scout = (id: string, from: number) => ({
      ...running(id, start + from, "task"),
      agentId: "Scout",
    });
    const first = ended(scout("Scout", 2_000), "completed", start + 31_000);
    const second = scout("Scout-2", 42_000);
    const failed = ended(second, "failed", start + 62_000);
    const ends = {
      first: ["completed", start + 31_000],
      lost: ["incomplete", start + 4_000],
      runs: ["in_progress", start + 44_000],
      second: ["failed", start + 62_000],
    };
    const read: unknown[] = [];
    for (const [name, jobs] of [
      ["newest-first", [failed, first]],
      ["oldest-first", [first, failed]],
      ["runs", [first, second]],
      ["first-gone", [failed]],
    ] as const) {
      const session = `ses_background_twice_${name}`;
      const { context, fixture } = await booted(
        `background-twice-${name}`,
        session,
        stored(session),
        () => branch,
        jobs
      );
      try {
        const { frames } = await replayAnswer(session, `inbox-background-twice-${name}`);
        const shown = ["first", "second"].map((id) => result(frames, id));
        read.push([name, ...shown.map((row) => [row?.status, row?.endedAt])]);
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    }
    expect(read).toEqual([
      ["newest-first", ends.first, ends.second],
      ["oldest-first", ends.first, ends.second],
      ["runs", ends.first, ends.runs],
      ["first-gone", ends.lost, ends.second],
    ]);
  });

  test("a task call whose two subagents are killed reads incomplete, by their lifecycle events or by the host's list alone", async () => {
    const { file, upTo } = recorded("omp-subagents");
    const jobs = [
      running("ChronicPerch", at("08:47:02.400"), "task"),
      running("DefiniteSparrow", at("08:47:02.400"), "task"),
    ];
    const read: unknown[] = [];
    for (const by of ["lifecycle", "list"] as const) {
      const session = `ses_background_killed_${by}`;
      const { context, fixture, host } = await booted(
        `background-killed-${by}`,
        session,
        file,
        () => upTo("52f9fadb"),
        jobs
      );
      try {
        await watched(session);
        if (by === "list") {
          host.running = [];
          host.recent = jobs.map((job) => ended(job, "cancelled"));
          await fixture.handlers.get("message_end")?.(toolEnd("kill_task"), context);
        } else {
          for (const status of ["started", "aborted"]) {
            for (const { id } of jobs) {
              fixture.pi.events.emit("task:subagent:lifecycle", {
                id,
                parentToolCallId: TASK_CALL,
                status,
              });
            }
          }
        }
        read.push([by, (await endsLive(session, TASK_CALL)).status]);
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    }
    expect(read).toEqual([
      ["lifecycle", "incomplete"],
      ["list", "incomplete"],
    ]);
  });

  test("a task call stays running while the host's list no longer holds its settled subagent, and ends by the async result that comes later", async () => {
    const call = "toolu_012DTiLYzYSfeqm19gwjXm6g";
    const { entries, file, upTo } = recorded("omp-nested");
    const branch = [...upTo("008623bb")];
    const session = "ses_background_unlisted";
    const { context, fixture, host } = await booted(
      "background-unlisted",
      session,
      file,
      () => branch,
      [running("BadCaterpillar", 1797718767000, "task")]
    );
    try {
      expect(status((await watched(session)).replay.frames, call)).toBe("in_progress");
      host.running = [];
      await fixture.handlers.get("turn_start")?.({}, context);
      await fixture.handlers.get("message_end")?.(toolEnd("other"), context);
      await fixture.handlers.get("agent_end")?.({ messages: [] }, context);
      const delivered = through(entries, branch, "20d0c758");
      const message = {
        ...delivered,
        role: "custom",
        timestamp: Date.parse(`${delivered?.timestamp}`),
      };
      await fixture.handlers.get("message_end")?.({ message }, context);
      await endsLive(session, call);
      const shown = (published(session) as AgentStreamFrame[]).flatMap((frame) =>
        frame.kind === "tool-result" && frame.result.toolCallId === call
          ? [frame.result.status]
          : []
      );
      expect(shown.at(-1)).toBe("completed");
      expect(shown).not.toContain("incomplete");
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a command the host still runs stays running through many reads of its list, and no frame of its call goes out again", async () => {
    const { upTo } = bashRecord();
    const session = "ses_background_read_often";
    const { context, fixture } = await booted(
      "background-read-often",
      session,
      stored(session),
      () => upTo("a7ec86b4"),
      [running("bg_3", BASH_ANSWERED - 5)]
    );
    try {
      await replayAnswer(session, "inbox-background-read-often");
      const list = context.getAsyncJobSnapshot;
      let reads = 0;
      Object.assign(context, {
        getAsyncJobSnapshot: () => {
          reads += 1;
          return list();
        },
      });
      const sent = () =>
        published(session).filter(
          (frame) => frame.kind === "tool-result" && frame.result.toolCallId === BASH_CALL
        ).length;
      const before = sent();
      for (let index = 0; index < 3; index += 1) {
        await fixture.handlers.get("turn_start")?.({}, context);
        await fixture.handlers.get("message_end")?.(toolEnd(`read${index}`), context);
      }
      await fixture.handlers.get("agent_end")?.({ messages: [] }, context);
      expect(reads).toBeGreaterThanOrEqual(7);
      expect(sent()).toBe(before);
      expect(status((await replayAnswer(session, "inbox-read-often-2")).frames, BASH_CALL)).toBe(
        "in_progress"
      );
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("after a restart, a command's call keeps its end when a new job under its id ends live", async () => {
    const { upTo } = bashRecord();
    const read: unknown[] = [];
    for (const [name, jobs] of [
      ["gone-later", []],
      ["reused-later", [running("bg_3", BASH_ANSWERED + 60_000)]],
    ] as const) {
      const session = `ses_background_${name}`;
      const { context, fixture, host } = await booted(
        `background-${name}`,
        session,
        stored(session),
        () => upTo("a7ec86b4"),
        jobs
      );
      try {
        const replay = await replayAnswer(session, `inbox-background-${name}`);
        host.running = [];
        host.recent = [ended(running("bg_3", Date.now()), "completed", Date.now())];
        await fixture.handlers.get("turn_start")?.({}, context);
        await fixture.handlers.get("message_end")?.(toolEnd(name), context);
        const again = await replayAnswer(session, `inbox-background-${name}-again`);
        read.push([
          name,
          status(replay.frames, BASH_CALL),
          status(published(session), BASH_CALL),
          status(again.frames, BASH_CALL),
        ]);
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    }
    expect(read).toEqual([
      ["gone-later", "incomplete", "none", "incomplete"],
      ["reused-later", "incomplete", "none", "incomplete"],
    ]);
  });

  test("a subagent's page reads its call whose work runs on as running while the host runs the subagent, and incomplete once it no longer does", async () => {
    const nested = "toolu_01S1qn7kTzywbHTawEPnrXpV";
    const { entries } = recorded("omp-nested");
    const child = recorded("omp-nested/session", "BadCaterpillar.jsonl");
    const folder = await mkdtemp(path.join(os.tmpdir(), "background-child-"));
    const file = path.join(folder, "session.jsonl");
    const lines = (rows: readonly Entry[]) =>
      `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`;
    await writeFile(file, lines(entries));
    await Bun.write(
      path.join(folder, "session", "BadCaterpillar.jsonl"),
      lines(child.upTo("82ad495c"))
    );
    const session = "ses_background_child_page";
    const { context, fixture } = await booted(
      "background-child-page",
      session,
      file,
      () => entries,
      [running("BadCaterpillar", 1797718767000, "task")]
    );
    try {
      await watched(session);
      fixture.pi.events.emit("task:subagent:lifecycle", {
        id: "BadCaterpillar",
        parentToolCallId: "toolu_012DTiLYzYSfeqm19gwjXm6g",
        sessionFile: path.join(folder, "session", "BadCaterpillar.jsonl"),
        status: "started",
      });
      const cursor = rows(session)?.find(({ id }) => id === "BadCaterpillar")?.transcriptCursor;
      const read = async () => {
        const inbox = `inbox-child-page-${natsState.published.length}`;
        ask(session, cursor ?? "", inbox);
        const answered = await until("the subagent's page", () => answerOn(inbox));
        const page = JSON.parse(decoder.decode(answered.data)) as AgentStreamHistoryPage;
        return status(page.frames, nested);
      };
      const shown = [await read()];
      testAgentRoster().splice(
        0,
        1,
        hostChild(file.replace(/\.jsonl$/, ""), "BadCaterpillar", "idle")
      );
      shown.push(await read());
      expect(shown).toEqual(["in_progress", "incomplete"]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
      await rm(folder, { force: true, recursive: true });
    }
  });

  test("a call whose work runs on reads one end for each source of it, in the ring or out of it, seen from the kickoff or only after the end, live, in a replay with its earlier pages and after a restart", async () => {
    const START = Date.parse("2026-12-20T10:00:00.000Z");
    const ENDED = START + 32_000;
    const READ_AT = START + 40_000;
    const LATER = START + 600_000;
    const CALL = "toolu_table";
    const iso = (time: number) => new Date(time).toISOString();
    const entry = (id: string, message: Readonly<Record<string, unknown>>): Entry => ({
      id,
      message,
      timestamp: iso(Number(message.timestamp)),
      type: "message",
    });
    const asked = (id: string, name: string, args: unknown, timestamp: number) =>
      entry(`ask-${id}`, {
        content: [{ arguments: args, id, name, type: "toolCall" }],
        role: "assistant",
        timestamp,
      });
    const answered = (id: string, name: string, details: unknown, timestamp: number) =>
      entry(`answer-${id}`, {
        content: [{ text: "Done.", type: "text" }],
        details,
        isError: false,
        role: "toolResult",
        timestamp,
        toolCallId: id,
        toolName: name,
      });
    const during = async (now: number | undefined, act: () => Promise<unknown>) => {
      const clock = now === undefined ? undefined : spyOn(Date, "now").mockReturnValue(now);
      try {
        return await act();
      } finally {
        clock?.mockRestore();
      }
    };
    const bash = running("bg_1", START + 1_500);
    const scout = running("Scout", START + 1_500, "task");
    const kickoff = (tool: string, id: string) => ({
      async: { jobId: id, state: "running", type: tool },
      ...(tool === "task" && { progress: [{ id, status: "running" }] }),
    });
    type Source = {
      readonly name: string;
      readonly job: AsyncJob;
      readonly recorded?: readonly Entry[];
      readonly listed?: readonly AsyncJob[];
      readonly readAt?: number;
      readonly restart: readonly AsyncJob[];
      readonly end: readonly [string, number];
    };
    const sources: readonly Source[] = [
      {
        end: ["completed", ENDED],
        job: bash,
        name: "async result",
        recorded: [
          {
            content: "Background job bg_1 has completed.",
            customType: "async-result",
            details: { jobs: [{ durationMs: 30_000, id: "bg_1", status: "completed" }] },
            display: true,
            id: "async-end",
            timestamp: iso(LATER),
            type: "custom_message",
          },
        ],
        restart: [],
      },
      {
        end: ["completed", ENDED],
        job: bash,
        name: "wait",
        recorded: [
          asked("toolu_wait", "wait", { jobs: ["bg_1"] }, LATER - 1),
          answered(
            "toolu_wait",
            "wait",
            { jobs: [{ id: "bg_1", settledAtMs: ENDED, status: "completed" }], op: "wait" },
            LATER
          ),
        ],
        restart: [],
      },
      {
        end: ["incomplete", ENDED],
        job: bash,
        name: "kill",
        recorded: [
          asked("toolu_kill", "write", { content: "", path: "proc://bg_1/kill" }, LATER - 1),
          answered(
            "toolu_kill",
            "write",
            {
              proc: {
                cancelled: [{ id: "bg_1", status: "cancelled" }],
                jobs: [{ durationMs: 30_000, id: "bg_1", status: "cancelled" }],
                op: "cancel",
              },
            },
            LATER
          ),
        ],
        restart: [ended(bash, "cancelled")],
      },
      {
        end: ["completed", ENDED],
        job: scout,
        name: "subagent's end",
        restart: [ended(scout, "completed", ENDED)],
      },
      {
        end: ["completed", ENDED],
        job: bash,
        listed: [ended(bash, "completed", ENDED)],
        name: "host's list with a time",
        restart: [ended(bash, "completed", ENDED)],
      },
      {
        end: ["incomplete", READ_AT],
        job: bash,
        listed: [ended(bash, "cancelled")],
        name: "host's list without a time",
        readAt: READ_AT,
        restart: [ended(bash, "cancelled")],
      },
    ];
    const sent = (frames: readonly unknown[]) =>
      (frames as readonly AgentStreamFrame[]).flatMap((frame) =>
        frame.kind === "tool-result" && frame.result.toolCallId === CALL ? [frame] : []
      );
    const walk = async (session: string, name: string) => {
      const replay = await replayAnswer(session, `inbox-${name}`);
      const frames = [...replay.frames];
      let cursor = replay.earlier;
      for (let page = 0; typeof cursor === "string"; page += 1) {
        const inbox = `inbox-${name}-${page}`;
        ask(session, cursor, inbox);
        const answer = await until(`${name}'s page ${page}`, () => answerOn(inbox));
        const earlier = JSON.parse(decoder.decode(answer.data)) as AgentStreamHistoryPage;
        frames.push(...earlier.frames);
        cursor = earlier.earlier;
      }
      return frames;
    };
    const once = (frames: readonly unknown[]) => {
      const shown = sent(frames);
      const [only] = shown;
      return shown.length === 1 && only !== undefined
        ? [only.result.status, only.result.endedAt]
        : [`${shown.length} rows`];
    };
    const newest = (frames: readonly unknown[]) => {
      const last = sent(frames)
        .sort((left, right) => left.seq - right.seq)
        .at(-1);
      return [last?.result.status ?? "none", last?.result.endedAt];
    };
    const read: unknown[] = [];
    const expected: unknown[] = [];
    for (const source of sources) {
      for (const dropped of [false, true]) {
        for (const watching of [true, false]) {
          const tool = source.job.type === "task" ? "task" : "bash";
          const name = `table-${sources.indexOf(source)}-${dropped}-${watching}`;
          const session = `ses_${name.replaceAll("-", "_")}`;
          const branch: Entry[] = [
            entry("ask", said("user", "Run it in the background.", START)),
            asked(CALL, tool, { command: "sleep 30" }, START + 1_000),
          ];
          const { context, fixture, host } = await booted(
            name,
            session,
            stored(session),
            () => branch,
            [source.job]
          );
          const live = async (rows: readonly Entry[]) => {
            for (const row of rows) {
              branch.push(row);
              const message =
                row.type === "message"
                  ? row.message
                  : { ...row, role: "custom", timestamp: Date.parse(`${row.timestamp}`) };
              await fixture.handlers.get("message_end")?.({ message }, context);
            }
          };
          const cells: Record<string, unknown> = {};
          try {
            if (watching) await replayAnswer(session, `inbox-${name}-first`);
            await live([answered(CALL, tool, kickoff(tool, source.job.id), START + 2_000)]);
            const lifecycle = (status: string) =>
              fixture.pi.events.emit("task:subagent:lifecycle", {
                id: "Scout",
                parentToolCallId: CALL,
                status,
              });
            if (tool === "task") lifecycle("started");
            if (dropped) {
              await live(
                Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
                  entry(`note-${index}`, said("user", `Note ${index}`, START + 3_000 + index))
                )
              );
            }
            await live(source.recorded ?? []);
            if (tool === "task") await during(ENDED, async () => lifecycle("completed"));
            if (source.listed !== undefined) {
              host.running = [];
              host.recent = [...source.listed];
              await during(source.readAt, async () =>
                fixture.handlers.get("turn_start")?.({}, context)
              );
            }
            const first = watching ? [] : await walk(session, `${name}-attach`);
            const replay = await walk(session, `${name}-replay`);
            cells.live = newest([...first, ...published(session)]);
            cells.replay = once(replay);
          } finally {
            await fixture.handlers.get("session_shutdown")?.({}, context);
          }
          const restarted = `${session}_restarted`;
          const again = await during(source.readAt, () =>
            booted(`${name}-restarted`, restarted, stored(restarted), () => branch, source.restart)
          );
          try {
            cells.restart = once(await walk(restarted, `${name}-restarted`));
          } finally {
            await again.fixture.handlers.get("session_shutdown")?.({}, again.context);
          }
          const where = [source.name, dropped ? "dropped" : "in ring", watching ? "seen" : "cold"];
          read.push([...where, cells]);
          expected.push([...where, { live: source.end, replay: source.end, restart: source.end }]);
        }
      }
    }
    expect(read).toEqual(expected);
  });
});
