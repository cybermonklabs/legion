import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { readFile } from "node:fs/promises";
import path from "node:path";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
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

describe("subagents read again from the session's records", () => {
  type Entry = Readonly<Record<string, unknown>> & { readonly id: string };
  type SubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;
  const TASK_CALL = "toolu_0139ELP6Uw79tYSxqVy41nYw";
  const at = (time: string) => Date.parse(`2026-12-18T${time}Z`);
  const recorded = (name: string) => {
    const file = path.join(import.meta.dir, "../test/fixtures", name, "session.jsonl");
    const entries = readFileSync(file, "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as Entry);
    const upTo = (id: string) =>
      entries.slice(0, entries.findIndex((entry) => entry.id === id) + 1);
    return { entries, file, folder: file.slice(0, -".jsonl".length), upTo };
  };
  const after = (parent: Entry | undefined, id: string, entry: Record<string, unknown>): Entry => ({
    id,
    parentId: parent?.id ?? null,
    timestamp: "2026-12-18T09:00:00.000Z",
    ...entry,
  });
  const person = { type: "message", message: { content: "Next.", role: "user", timestamp: 1 } };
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
      expect(states(session, (await watched(session)).from)).toEqual([
        "ChronicPerch:completed",
        "DefiniteSparrow:completed",
      ]);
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

  test("a move back along the tree to where children ended lists them again, and a move past a later turn lists none", async () => {
    const { entries, file } = recorded("omp-subagents");
    const later = [...entries, after(entries.at(-1), "later-person", person)];
    let branch: readonly unknown[] = later;
    const session = "ses_moved_back";
    const { context, fixture } = await started("moved-back", session, file, () => branch);
    try {
      const { replay } = await watched(session);
      expect(states(session)).toEqual([]);
      expect(callChildren(replay.frames)?.map(({ id, state }) => `${id}:${state}`)).toEqual([
        "ChronicPerch:completed",
        "DefiniteSparrow:completed",
      ]);
      branch = entries;
      await fixture.handlers.get("session_tree")?.({}, context);
      expect(states(session)).toEqual(["ChronicPerch:completed", "DefiniteSparrow:completed"]);
      await fixture.handlers.get("agent_start")?.({}, context);
      expect(states(session)).toEqual([]);
      branch = later;
      await fixture.handlers.get("session_tree")?.({}, context);
      expect(states(session)).toEqual([]);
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

  test("a child this process heard start stays running across a move within the session, and reads incomplete once the host says its process is gone", async () => {
    const { entries, file, folder } = recorded("omp-subagents");
    const session = "ses_heard_then_gone";
    const { context, fixture } = await started(session, session, file, () => entries);
    try {
      await watched(session);
      fixture.pi.events.emit("task:subagent:lifecycle", {
        id: "Scout",
        sessionFile: `${folder}/Scout.jsonl`,
        status: "started",
      });
      await fixture.handlers.get("session_tree")?.({}, context);
      const before = ["ChronicPerch:completed", "DefiniteSparrow:completed"];
      expect(states(session)).toEqual([...before, "Scout:running"]);

      testAgentRoster().push(hostChild(folder, "Scout", "idle"));
      await fixture.handlers.get("session_tree")?.({}, context);
      expect(states(session)).toEqual([...before, "Scout:incomplete"]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });
});
