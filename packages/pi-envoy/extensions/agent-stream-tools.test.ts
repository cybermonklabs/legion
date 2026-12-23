import { describe, expect, spyOn, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamStateFrameName,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import * as sessionFile from "../src/omp-session-file";
import type { EnvoyModule } from "../test/envoy-module";
import { createPi, sessionContext, useExtensionHarness } from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";
import { RowSessionStorage } from "../test/session-storage";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

// Cut from a recorded Oh My Pi 18.18.6 session (see src/agent-stream-tools.test.ts).
const SESSION_FILE = path.join(import.meta.dir, "../test/fixtures/omp-subagents/session.jsonl");
const TASK = "toolu_0139ELP6Uw79tYSxqVy41nYw";
const TODO_LAST = "toolu_01V9e2UFJd7RhFog6ZUVxzzX";

const decoder = new TextDecoder();

const scratch = temporaryDirectories("omp-ended-child");

function answerOn(inbox: string): Promise<unknown> {
  return until(`the answer on ${inbox}`, () => {
    const answer = natsState.published.find(({ subject }) => subject === inbox);
    return answer === undefined ? undefined : JSON.parse(decoder.decode(answer.data));
  });
}

/** Arms `session` and asks for its replay, naming `frames` as a viewer that reads them does. */
async function replay(
  session: string,
  inbox: string,
  frames?: readonly AgentStreamStateFrameName[]
): Promise<readonly AgentStreamFrame[]> {
  const control = natsState.controls.get(agentStreamControlSubject(session));
  if (control === undefined) throw new Error("no control subscription");
  control.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
  control.push(
    JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL, ...(frames && { frames }) }),
    inbox
  );
  const answer = (await answerOn(inbox)) as { readonly frames: readonly AgentStreamFrame[] };
  return answer.frames;
}

function published(session: string): AgentStreamFrame[] {
  return natsState.published
    .filter(({ subject }) => subject === agentStreamFramesSubject(session))
    .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame);
}

/** A journal entry as a test's host holds it. */
interface BranchEntry {
  readonly id: string;
  readonly [field: string]: unknown;
}

function managed(
  session: string,
  read: () => readonly BranchEntry[],
  file = SESSION_FILE
): SessionContext {
  const base = sessionContext(session);
  return {
    ...base,
    sessionManager: {
      ...base.sessionManager,
      getBranch: read,
      getEntries: read,
      getEntry: (id: string) => read().find((entry) => entry.id === id),
      getLeafId: () => read().at(-1)?.id ?? null,
      getSessionFile: () => file,
    },
  };
}

/** `message` as the journal entry that holds it, under `parentId`. */
function journaled(
  id: string,
  parentId: string | null,
  message: { readonly timestamp: number }
): BranchEntry {
  const timestamp = new Date(message.timestamp).toISOString();
  return { id, message, parentId, timestamp, type: "message" };
}

function prompt(text: string, timestamp: number) {
  return { content: [{ text, type: "text" }], role: "user", timestamp };
}

/** An assistant message holding one `bash` call. */
function bashCall(toolCallId: string, timestamp: number) {
  return {
    content: [
      {
        arguments: { command: "make" },
        id: toolCallId,
        intent: "Building",
        name: "bash",
        type: "toolCall",
      },
    ],
    role: "assistant",
    timestamp,
  };
}

/** The journal entry Oh My Pi appends as the call `toolCallId` starts. */
function callStarted(id: string, parentId: string, toolCallId: string, at: number): BranchEntry {
  const startedAt = new Date(at).toISOString();
  return {
    customType: "tool_execution_start",
    data: { startedAt, toolCallId, toolName: "bash" },
    id,
    parentId,
    timestamp: startedAt,
    type: "custom",
  };
}

/** The status the newest of `frames` that holds the call `toolCallId` gives it. */
function callStatus(frames: readonly AgentStreamFrame[], toolCallId: string) {
  return frames
    .flatMap((frame) => (frame.kind === "message" ? frame.message.parts : []))
    .flatMap((part) =>
      part.type === "tool-call" && part.toolCallId === toolCallId ? [part.status] : []
    )
    .at(-1);
}

describe("envoy OMP extension", () => {
  test("a resumed session's to-do list and subagents ride a replay that names them, and a child's cursor pages its own file", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-restored"
    );
    const fixture = createPi();
    const session = "ses_tools_restored";
    const branch = readFileSync(SESSION_FILE, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as BranchEntry);
    const context = managed(session, () => branch);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      const plain = await replay(session, "inbox-tools-plain");
      expect(plain.some(({ kind }) => kind === "plan" || kind === "subagents")).toBe(false);
      const parts = plain.flatMap((frame) =>
        frame.kind === "message"
          ? frame.message.parts.filter((part) => part.type === "tool-call")
          : []
      );
      expect(parts.find((part) => part.toolCallId === TASK)).toMatchObject({
        kind: "subagent",
        status: "completed",
        title: "Running parallel subagents for date and hostname",
      });

      const named = await replay(session, "inbox-tools-named", ["plan", "subagents"]);
      expect(named.filter(({ kind }) => kind === "plan")).toMatchObject([
        {
          plan: {
            entries: [
              { content: "read a.txt", phase: "Tasks", status: "completed" },
              { content: "count its letters", phase: "Tasks", status: "completed" },
              { content: "report", phase: "Tasks", status: "completed" },
            ],
          },
          toolCallId: TODO_LAST,
        },
      ]);
      const children = named.flatMap((frame) =>
        frame.kind === "subagents" ? frame.subagents : []
      );
      expect(children.map(({ id, state, toolCallId }) => [id, state, toolCallId])).toEqual([
        ["ChronicPerch", "completed", TASK],
        ["DefiniteSparrow", "completed", TASK],
      ]);

      const transcript = children[0]?.transcript;
      if (transcript === undefined) throw new Error("the child carries no transcript cursor");
      natsState.controls
        .get(agentStreamControlSubject(session))
        ?.push(
          JSON.stringify({ before: transcript, type: "history", v: AGENT_STREAM_PROTOCOL }),
          "inbox-tools-child"
        );
      const page = (await answerOn("inbox-tools-child")) as AgentStreamHistoryPage;
      expect(
        page.frames.map((frame) => (frame.kind === "message" ? frame.message.role : frame.kind))
      ).toEqual(["user", "assistant", "tool-result", "assistant"]);
      expect(JSON.stringify(page.frames.at(-1))).toContain("Current date");
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  // Dispatch reads this to show a person's message to the session as its card's own row, not as a
  // Send waiting at its stored place.
  test("a session's replay says its Dispatch cards ride its message frames", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-dispatch-cards"
    );
    const fixture = createPi();
    const session = "ses_dispatch_cards";
    const context = managed(session, () => []);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      natsState.controls
        .get(agentStreamControlSubject(session))
        ?.push(JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }), "inbox-cards");
      expect(await answerOn("inbox-cards")).toMatchObject({ dispatchCards: true });
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a resumed session whose task's children the host still runs keeps the task call and its result in progress, and each child running", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-running"
    );
    const fixture = createPi();
    const session = "ses_tools_running";
    const lines = readFileSync(SESSION_FILE, "utf8")
      .split("\n")
      .filter((line) => line !== "");
    const recorded = lines.map((line) => JSON.parse(line) as BranchEntry);
    const delivered = recorded.findIndex((entry) => entry["customType"] === "async-result");
    const branch = recorded.slice(0, delivered);
    const running = ["ChronicPerch", "DefiniteSparrow"].map((id) => ({
      agentId: id,
      id,
      label: id,
      startTime: 0,
      status: "running",
      type: "task",
    }));
    // The session's own file and each child's hold only what they wrote while the host still runs
    // the children: the recorded ones go on to each child's last reply and its dispose's exit, and
    // to the exit of the session's process, ends a read of those files gives, which the host's
    // list naming the children running does not outweigh.
    const root = scratch();
    const file = path.join(root, "session.jsonl");
    writeFileSync(file, `${lines.slice(0, delivered).join("\n")}\n`);
    mkdirSync(path.join(root, "session"));
    for (const { id } of running) {
      const recordedOwn = path.join(path.dirname(SESSION_FILE), "session", `${id}.jsonl`);
      const own = readFileSync(recordedOwn, "utf8")
        .split("\n")
        .filter((line) => line !== "");
      const lastReply = own.findLastIndex((line) => JSON.parse(line).message?.role === "assistant");
      const beforeReply = `${own.slice(0, lastReply).join("\n")}\n`;
      writeFileSync(path.join(root, "session", `${id}.jsonl`), beforeReply);
    }
    const context = {
      ...managed(session, () => branch, file),
      getAsyncJobSnapshot: () => ({
        delivery: { delivering: false, pendingJobIds: [], queued: 0 },
        recent: [],
        running,
      }),
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      const frames = await replay(session, "inbox-tools-running", ["subagents"]);
      const task = frames
        .flatMap((frame) => (frame.kind === "message" ? frame.message.parts : []))
        .find((part) => part.type === "tool-call" && part.toolCallId === TASK);
      expect(task).toMatchObject({ status: "in_progress" });
      const result = frames.find(
        (frame) => frame.kind === "tool-result" && frame.result.toolCallId === TASK
      );
      expect(result).toMatchObject({ result: { status: "in_progress" } });
      expect(
        frames
          .flatMap((frame) => (frame.kind === "subagents" ? frame.subagents : []))
          .map(({ id, state }) => [id, state])
      ).toEqual([
        ["ChronicPerch", "running"],
        ["DefiniteSparrow", "running"],
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a live call's start and end give a watching viewer its status and times, a todo's end the plan and a task's progress its children", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-live"
    );
    const fixture = createPi();
    const session = "ses_tools_live";
    let branch: BranchEntry[] = [];
    const context = managed(session, () => branch);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const hook = (name: string, event: unknown) => fixture.handlers.get(name)?.(event, context);
    try {
      await replay(session, "inbox-tools-live-watch", ["plan", "subagents"]);

      const call = {
        content: [
          {
            arguments: { command: "ls", cwd: "/work", i: "Listing files" },
            id: "b1",
            intent: "Listing files",
            name: "bash",
            type: "toolCall",
          },
        ],
        role: "assistant",
        timestamp: 1_000,
      };
      await hook("message_start", { message: call });
      branch = [...branch, { id: "e1", message: call, parentId: null, type: "message" }];
      await hook("message_end", { message: call });
      // Oh My Pi ends the call's message before it runs the call, so the frames a watching viewer
      // gets after the message's own carry the call's start and end.
      const callParts = (from: number) =>
        published(session)
          .slice(from)
          .flatMap((frame) =>
            frame.kind === "message"
              ? frame.message.parts.filter(
                  (part) => part.type === "tool-call" && part.toolCallId === "b1"
                )
              : []
          );
      const before = Date.now();
      const sentBeforeStart = published(session).length;
      await hook("tool_execution_start", {
        args: call.content[0]?.arguments,
        intent: "Listing files",
        toolCallId: "b1",
        toolName: "bash",
      });
      const running = callParts(sentBeforeStart);
      expect(running).toMatchObject([
        {
          kind: "execute",
          status: "in_progress",
          title: "Listing files",
          toolCallId: "b1",
          view: { command: "ls", cwd: "/work", kind: "execute" },
        },
      ]);
      const started = running[0]?.type === "tool-call" ? running[0].startedAt : undefined;
      expect(started).toBeGreaterThanOrEqual(before);

      const sentBeforeEnd = published(session).length;
      await hook("tool_execution_end", {
        isError: true,
        result: { content: [{ text: "ls: no access", type: "text" }], details: { exitCode: 2 } },
        toolCallId: "b1",
        toolName: "bash",
      });
      expect(callParts(sentBeforeEnd)).toMatchObject([{ startedAt: started, status: "failed" }]);
      const failed = {
        content: [{ text: "ls: no access", type: "text" }],
        details: { exitCode: 2 },
        isError: true,
        role: "toolResult",
        timestamp: 1_500,
        toolCallId: "b1",
        toolName: "bash",
      };
      await hook("message_start", { message: failed });
      branch = [...branch, { id: "e2", message: failed, parentId: "e1", type: "message" }];
      await hook("message_end", { message: failed });
      const result = published(session).findLast(
        (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "b1"
      );
      expect(result).toMatchObject({
        result: { status: "failed", toolCallId: "b1", view: { exitCode: 2, kind: "execute" } },
      });
      const ended = result?.kind === "tool-result" ? result.result.endedAt : undefined;
      expect(ended).toBeGreaterThanOrEqual(started ?? Number.POSITIVE_INFINITY);

      // A call that put its job in the background returns with the job running, as Oh My Pi's
      // `details.async` records it, and stays in progress until the job's end comes.
      const sleep = {
        content: [
          {
            arguments: { command: "sleep 2400" },
            id: "b2",
            intent: "Sleeping for 2400 seconds",
            name: "bash",
            type: "toolCall",
          },
        ],
        role: "assistant",
        timestamp: 2_000,
      };
      await hook("message_start", { message: sleep });
      branch = [...branch, { id: "e3", message: sleep, parentId: "e2", type: "message" }];
      await hook("message_end", { message: sleep });
      const background = (state: string) => ({ async: { jobId: "bg_1", state, type: "bash" } });
      const backgrounded = {
        content: [{ text: "Backgrounded as job bg_1", type: "text" }],
        details: background("running"),
        isError: false,
        role: "toolResult",
        timestamp: 2_500,
        toolCallId: "b2",
        toolName: "bash",
      };
      await hook("tool_execution_end", {
        isError: false,
        result: { content: backgrounded.content, details: backgrounded.details },
        toolCallId: "b2",
        toolName: "bash",
      });
      await hook("message_start", { message: backgrounded });
      branch = [...branch, { id: "e4", message: backgrounded, parentId: "e3", type: "message" }];
      await hook("message_end", { message: backgrounded });
      expect(
        (await replay(session, "inbox-tools-live-backgrounded")).find(
          (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "b2"
        )
      ).toMatchObject({ result: { status: "in_progress" } });
      await hook("tool_execution_update", {
        args: {},
        partialResult: { content: [], details: background("completed") },
        toolCallId: "b2",
        toolName: "bash",
      });
      await until("the backgrounded call's result shown again as completed", () =>
        published(session).findLast(
          (frame) =>
            frame.kind === "tool-result" &&
            frame.result.toolCallId === "b2" &&
            frame.result.status === "completed"
        )
      );

      await hook("tool_execution_end", {
        isError: false,
        result: {
          content: [],
          details: {
            op: "init",
            phases: [{ name: "Tasks", tasks: [{ content: "one", status: "in_progress" }] }],
          },
        },
        toolCallId: "t1",
        toolName: "todo",
      });
      const plan = await until("the plan frame the todo wrote", () =>
        published(session).findLast((frame) => frame.kind === "plan" && frame.toolCallId === "t1")
      );
      expect(plan).toMatchObject({
        plan: { entries: [{ content: "one", phase: "Tasks", status: "in_progress" }] },
      });

      // Each child reports its progress about every 150 ms; the subagents frame goes out at
      // most once in each of the extension's intervals, the newest progress last.
      const progress = (toolCount: number) => ({
        args: {},
        partialResult: {
          details: {
            progress: [
              { agent: "task", assignment: "Do it", id: "Kid", status: "running", toolCount },
            ],
          },
        },
        toolCallId: "k1",
        toolName: "task",
      });
      const sentBefore = published(session).length;
      const updates = 20;
      for (let count = 1; count <= updates; count += 1) {
        await hook("tool_execution_update", progress(count));
      }
      const subagents = await until("the subagents frame of the newest progress", () =>
        published(session).findLast(
          (frame) =>
            frame.kind === "subagents" &&
            frame.subagents.some((child) => child.toolCount === updates)
        )
      );
      expect(subagents).toMatchObject({
        subagents: [
          { id: "Kid", state: "running", title: "Do it", toolCallId: "k1", toolCount: updates },
        ],
      });
      expect(
        published(session)
          .slice(sentBefore)
          .filter((frame) => frame.kind === "subagents").length
      ).toBeLessThan(updates / 2);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a to-do update's result says what it changed in its first live frame, as a replay says it", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-todo"
    );
    const fixture = createPi();
    const session = "ses_tools_todo";
    let branch: BranchEntry[] = [];
    const context = managed(session, () => branch);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const hook = (name: string, event: unknown) => fixture.handlers.get(name)?.(event, context);
    const journal = async (message: { readonly timestamp: number }) => {
      await hook("message_start", { message });
      const parentId = branch.at(-1)?.id ?? null;
      branch = [...branch, journaled(`e${message.timestamp}`, parentId, message)];
      await hook("message_end", { message });
    };
    const update = async (toolCallId: string, at: number, first: string, second: string) => {
      const args = { op: "update" };
      await journal({
        content: [
          { arguments: args, id: toolCallId, intent: "Updating", name: "todo", type: "toolCall" },
        ],
        role: "assistant",
        timestamp: at,
      });
      await hook("tool_execution_start", { args, toolCallId, toolName: "todo" });
      const details = {
        op: "update",
        phases: [
          {
            name: "Work",
            tasks: [
              { content: "Read the notes", status: first },
              { content: "Count the files", status: second },
            ],
          },
        ],
      };
      const content = [{ text: "Updated.", type: "text" }];
      await hook("tool_execution_end", {
        isError: false,
        result: { content, details },
        toolCallId,
        toolName: "todo",
      });
      await journal({
        content,
        details,
        isError: false,
        role: "toolResult",
        timestamp: at + 100,
        toolCallId,
        toolName: "todo",
      });
    };
    const viewOf = (frames: readonly AgentStreamFrame[]) => {
      const frame = frames.find(
        (each) => each.kind === "tool-result" && each.result.toolCallId === "t2"
      );
      return frame?.kind === "tool-result" ? frame.result.view : undefined;
    };
    try {
      await replay(session, "inbox-tools-todo-watch");
      await update("t1", 1_000, "in_progress", "pending");
      const from = published(session).length;
      await update("t2", 2_000, "completed", "in_progress");
      const live = viewOf(published(session).slice(from));
      expect(live).toEqual({
        changes: [
          { content: "Read the notes", from: "in_progress", to: "completed" },
          { content: "Count the files", from: "pending", to: "in_progress" },
        ],
        kind: "plan",
        plan: {
          entries: [
            { content: "Read the notes", phase: "Work", status: "completed" },
            { content: "Count the files", phase: "Work", status: "in_progress" },
          ],
        },
      });
      expect(viewOf(await replay(session, "inbox-tools-todo-replay"))).toEqual(live);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a call whose process ended before its result reads incomplete once the session is taken up, and stays so through a branch move while a turn runs, whose own call stays open", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-ended"
    );
    const fixture = createPi();
    const session = "ses_tools_ended";
    const ran = [
      journaled("u1", null, prompt("Build it", 1_000)),
      journaled("a1", "u1", bashCall("x1", 1_100)),
      callStarted("s1", "a1", "x1", 1_200),
    ];
    const exitedAt = new Date(1_300).toISOString();
    const exited: BranchEntry = {
      customType: "session_exit",
      data: { kind: "signal", reason: "SIGTERM", recordedAt: exitedAt },
      id: "x",
      parentId: "s1",
      timestamp: exitedAt,
      type: "custom",
    };
    let branch: readonly BranchEntry[] = [...ran, exited];
    const context = managed(session, () => branch);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const hook = (name: string, event: unknown) => fixture.handlers.get(name)?.(event, context);
    try {
      expect(callStatus(await replay(session, "inbox-tools-ended-taken-up"), "x1")).toBe(
        "incomplete"
      );

      // A turn runs on a branch the host moved to, which leaves the end's record behind; the move
      // shows as its first message starts.
      await hook("agent_start", {});
      const sentBefore = published(session).length;
      const next = journaled("a2", "u2", bashCall("y1", 2_100));
      branch = [...ran, journaled("u2", "s1", prompt("Build it again", 2_000)), next];
      await hook("message_start", { message: next.message });
      await hook("message_end", { message: next.message });
      await hook("tool_execution_start", { args: {}, toolCallId: "y1", toolName: "bash" });
      const sent = published(session).slice(sentBefore);
      expect(sent.some((frame) => frame.kind === "conversation-cleared")).toBe(true);
      expect([callStatus(sent, "x1"), callStatus(sent, "y1")]).toEqual([
        "incomplete",
        "in_progress",
      ]);
      const frames = await replay(session, "inbox-tools-ended-moved");
      expect([callStatus(frames, "x1"), callStatus(frames, "y1")]).toEqual([
        "incomplete",
        "in_progress",
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a steer journaled as a user message while a call runs leaves the call running", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-steered"
    );
    const fixture = createPi();
    const session = "ses_tools_steered";
    let branch: readonly BranchEntry[] = [];
    const context = managed(session, () => branch);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const hook = (name: string, event: unknown) => fixture.handlers.get(name)?.(event, context);
    const write = async (entry: BranchEntry) => {
      await hook("message_start", { message: entry.message });
      branch = [...branch, entry];
      await hook("message_end", { message: entry.message });
    };
    try {
      await replay(session, "inbox-tools-steered-watch");
      await hook("agent_start", {});
      await write(journaled("u1", null, prompt("Build it", 1_000)));
      await write(journaled("a1", "u1", bashCall("x1", 1_100)));
      await hook("tool_execution_start", { args: {}, toolCallId: "x1", toolName: "bash" });
      branch = [...branch, callStarted("s1", "a1", "x1", 1_200)];
      await write(journaled("u2", "s1", prompt("Also run the tests", 1_300)));
      expect(callStatus(published(session), "x1")).toBe("in_progress");
      expect(callStatus(await replay(session, "inbox-tools-steered"), "x1")).toBe("in_progress");
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a call left with no result when Oh My Pi's turn ends reads incomplete, live and in the replay", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-turn-end"
    );
    const fixture = createPi();
    const session = "ses_tools_turn_end";
    let branch: readonly BranchEntry[] = [];
    const context = managed(session, () => branch);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const hook = (name: string, event: unknown) => fixture.handlers.get(name)?.(event, context);
    const write = async (entry: BranchEntry) => {
      await hook("message_start", { message: entry.message });
      branch = [...branch, entry];
      await hook("message_end", { message: entry.message });
    };
    try {
      await replay(session, "inbox-tools-turn-end-watch");
      await hook("agent_start", {});
      await write(journaled("u1", null, prompt("Build it", 1_000)));
      const called = journaled("a1", "u1", bashCall("x1", 1_100));
      await write(called);
      expect(callStatus(published(session), "x1")).not.toBe("incomplete");
      await hook("agent_end", { messages: [called.message] });
      expect(callStatus(published(session), "x1")).toBe("incomplete");
      expect(callStatus(await replay(session, "inbox-tools-turn-end"), "x1")).toBe("incomplete");
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a session taken up while no turn of this process runs reads a call with no result incomplete, though no session_exit ended it", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-idle-take-up"
    );
    const fixture = createPi();
    const session = "ses_tools_idle_take_up";
    const branch = [
      journaled("u1", null, prompt("Build it", 1_000)),
      journaled("a1", "u1", bashCall("x1", 1_100)),
      callStarted("s1", "a1", "x1", 1_200),
    ];
    const context = managed(session, () => branch);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      expect(callStatus(await replay(session, "inbox-tools-idle-take-up"), "x1")).toBe(
        "incomplete"
      );
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a page of an ended child's own file reads its call with no result incomplete", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-ended-child"
    );
    const fixture = createPi();
    const session = "ses_tools_ended_child";
    // The recorded session, its first child's file cut before its call's result.
    const directory = scratch();
    const file = path.join(directory, "session.jsonl");
    writeFileSync(file, readFileSync(SESSION_FILE));
    mkdirSync(path.join(directory, "session"));
    const childFile = path.join(path.dirname(SESSION_FILE), "session", "ChronicPerch.jsonl");
    const cut = readFileSync(childFile, "utf8").split("\n").slice(0, 3);
    writeFileSync(path.join(directory, "session", "ChronicPerch.jsonl"), `${cut.join("\n")}\n`);
    const branch = readFileSync(SESSION_FILE, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as BranchEntry);
    const base = managed(session, () => branch);
    const context = {
      ...base,
      sessionManager: { ...base.sessionManager, getSessionFile: () => file },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      const named = await replay(session, "inbox-tools-ended-child-named", ["subagents"]);
      const child = named
        .flatMap((frame) => (frame.kind === "subagents" ? frame.subagents : []))
        .find(({ id }) => id === "ChronicPerch");
      expect(child?.state).toBe("completed");
      if (child?.transcript === undefined) throw new Error("the child carries no transcript");
      natsState.controls
        .get(agentStreamControlSubject(session))
        ?.push(
          JSON.stringify({ before: child.transcript, type: "history", v: AGENT_STREAM_PROTOCOL }),
          "inbox-tools-ended-child"
        );
      const page = (await answerOn("inbox-tools-ended-child")) as AgentStreamHistoryPage;
      const call = page.frames
        .flatMap((frame) => (frame.kind === "message" ? frame.message.parts : []))
        .find((part) => part.type === "tool-call");
      expect(call).toMatchObject({ status: "incomplete" });
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a child's own subagent rides the subagents frame under the child's task call while it runs and once it ended, at its own last reply's end, live and in a replay alike", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-nested"
    );
    const fixture = createPi();
    const session = "ses_tools_nested";
    // The recorded nested fixture: the session's records up to before the child's end, then the
    // child's file as it grows, with no later record of the session's.
    const nested = path.join(import.meta.dir, "../test/fixtures/omp-nested");
    const grandchild = "BadCaterpillar.UpsetTahr";
    const childTask = "toolu_01S1qn7kTzywbHTawEPnrXpV";
    const lines = (file: string) =>
      readFileSync(path.join(nested, file), "utf8")
        .split("\n")
        .filter((line) => line !== "");
    const directory = scratch();
    const file = path.join(directory, "session.jsonl");
    const childFile = path.join(directory, "session", "BadCaterpillar.jsonl");
    mkdirSync(path.join(directory, "session", "BadCaterpillar"), { recursive: true });
    writeFileSync(
      path.join(directory, "session", "BadCaterpillar", `${grandchild}.jsonl`),
      readFileSync(path.join(nested, "session", "BadCaterpillar", `${grandchild}.jsonl`))
    );
    const childLines = lines("session/BadCaterpillar.jsonl");
    const branch = lines("session.jsonl")
      .slice(0, 5)
      .map((line) => JSON.parse(line) as BranchEntry);
    const base = managed(session, () => branch);
    const context = {
      ...base,
      sessionManager: { ...base.sessionManager, getSessionFile: () => file },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const listed = (state: string) =>
      until(`the grandchild ${state} in a subagents frame`, () =>
        published(session).findLast(
          (frame) =>
            frame.kind === "subagents" &&
            frame.subagents.some(
              (child) =>
                child.id === grandchild && child.state === state && child.toolCallId === childTask
            )
        )
      );
    try {
      await replay(session, "inbox-tools-nested-watch", ["subagents"]);
      writeFileSync(childFile, `${childLines.slice(0, 7).join("\n")}\n`);
      expect(await listed("running")).toBeDefined();

      writeFileSync(childFile, `${childLines.join("\n")}\n`);
      expect(await listed("completed")).toBeDefined();
      // Live, as in a replay, the grandchild ends at its own last reply's end, as its `agent_end`
      // dates it, not at the settle time its job's record gives 70 ms later.
      const drawn = await until("the grandchild's own end drawn live", () => {
        const frame = published(session).findLast((each) => each.kind === "subagents");
        const shown =
          frame?.kind === "subagents"
            ? frame.subagents.find((child) => child.id === grandchild)
            : undefined;
        return shown?.endedAt === 1797718883806 ? shown : undefined;
      });
      const replayed = await replay(session, "inbox-tools-nested-ended", ["subagents"]);
      const frame = replayed.findLast((each) => each.kind === "subagents");
      const shown =
        frame?.kind === "subagents"
          ? frame.subagents.find((child) => child.id === grandchild)
          : undefined;
      expect([drawn.state, shown?.state, shown?.endedAt]).toEqual([
        "completed",
        "completed",
        1797718883806,
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a session taken up after its process was killed reads a child's own running subagent incomplete, read after the child left the host's list", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-nested-taken-up"
    );
    const fixture = createPi();
    const session = "ses_tools_nested_taken_up";
    const nested = path.join(import.meta.dir, "../test/fixtures/omp-nested");
    const grandchild = "BadCaterpillar.UpsetTahr";
    const lines = (file: string) =>
      readFileSync(path.join(nested, file), "utf8")
        .split("\n")
        .filter((line) => line !== "");
    const directory = scratch();
    const file = path.join(directory, "session.jsonl");
    mkdirSync(path.join(directory, "session"));
    // The killed process wrote no `session_exit`: its child's file ends at the `wait` result that
    // lists the grandchild running.
    writeFileSync(
      path.join(directory, "session", "BadCaterpillar.jsonl"),
      `${lines("session/BadCaterpillar.jsonl").slice(0, 7).join("\n")}\n`
    );
    const branch = lines("session.jsonl")
      .slice(0, 5)
      .map((line) => JSON.parse(line) as BranchEntry);
    const base = managed(session, () => branch);
    const context = {
      ...base,
      getAsyncJobSnapshot: () => ({
        delivery: { delivering: false, pendingJobIds: [], queued: 0 },
        recent: [],
        running: [],
      }),
      sessionManager: { ...base.sessionManager, getSessionFile: () => file },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      await replay(session, "inbox-tools-nested-taken-up", ["subagents"]);
      const frame = await until("the grandchild in a subagents frame", () =>
        published(session).findLast(
          (each) => each.kind === "subagents" && each.subagents.some(({ id }) => id === grandchild)
        )
      );
      expect(
        frame.kind === "subagents" ? frame.subagents.map(({ id, state }) => [id, state]) : []
      ).toEqual([
        ["BadCaterpillar", "incomplete"],
        [grandchild, "incomplete"],
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a move to another branch publishes each of its calls with the status that branch's records give it, the recorded session's exit off the branch included, before any read of its stored transcript", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-moved"
    );
    const fixture = createPi();
    const session = "ses_tools_moved";
    const text = readFileSync(SESSION_FILE, "utf8");
    const recorded = text
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as BranchEntry);
    const running = recorded.slice(
      0,
      recorded.findIndex((entry) => entry["customType"] === "async-result")
    );
    let branch: readonly BranchEntry[] = recorded.slice(0, 1);
    // The session's stored transcript answers no read until the move is drawn, so the exit can
    // come only from the entries the host holds, every branch's, as the release's session
    // manager keeps them; each child's own file reads as the fixture holds it.
    const storage = new RowSessionStorage();
    storage.append(SESSION_FILE, text);
    for (const id of ["ChronicPerch", "DefiniteSparrow"]) {
      const child = path.join(path.dirname(SESSION_FILE), "session", `${id}.jsonl`);
      storage.append(child, readFileSync(child, "utf8"));
    }
    const held = Promise.withResolvers<void>();
    storage.held.set(SESSION_FILE, held.promise);
    const base = managed(session, () => branch);
    const context = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getEntries: () => recorded,
        getStorage: () => storage,
      },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      await replay(session, "inbox-tools-moved-watch");
      const sentBefore = published(session).length;
      branch = running;
      await fixture.handlers.get("session_tree")?.({ newLeafId: running.at(-1)?.id }, context);
      const result = await until("the moved branch's task result", () =>
        published(session)
          .slice(sentBefore)
          .find((frame) => frame.kind === "tool-result" && frame.result.toolCallId === TASK)
      );
      // The recorded session's exit, which the moved branch leaves off, ended the work of the
      // process that wrote it, which this process never saw start.
      expect([storage.read.has(SESSION_FILE), result]).toMatchObject([
        false,
        { result: { endedAt: Date.parse("2026-12-18T08:47:14.550Z"), status: "incomplete" } },
      ]);
    } finally {
      held.resolve();
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a session's stop leaves no child's file watched, one a tool event set during the stop's waits included", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-stop-watches"
    );
    const fixture = createPi();
    const session = "ses_tools_stop_watches";
    const file = path.join(scratch(), "session.jsonl");
    const childFile = (id: string) => path.join(path.dirname(file), "session", `${id}.jsonl`);
    const base = managed(session, () => []);
    const context = {
      ...base,
      sessionManager: { ...base.sessionManager, getSessionFile: () => file },
    };
    const watched = new Set<string>();
    const watch = spyOn(sessionFile, "watchChildSession").mockImplementation((_, child) => {
      watched.add(child);
      return () => watched.delete(child);
    });
    const update = (id: string) =>
      fixture.handlers.get("tool_execution_update")?.(
        {
          args: {},
          partialResult: { details: { progress: [{ assignment: id, id, status: "running" }] } },
          toolCallId: `t-${id}`,
          toolName: "task",
        },
        context
      );
    try {
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      await update("First");
      expect([...watched]).toEqual([childFile("First")]);
      const stopping = fixture.handlers.get("session_shutdown")?.({}, context);
      await update("Late");
      expect([...watched]).toEqual([childFile("First"), childFile("Late")]);
      await stopping;
      expect([...watched]).toEqual([]);
    } finally {
      watch.mockRestore();
    }
  });

  // More children run at once than a subagents frame lists, so the session forgets the first
  // while it runs; once the others end, the frame must still count it as running.
  test("a task's child forgotten while it runs stays counted running in the subagents frame until a record ends it", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-forgotten"
    );
    const fixture = createPi();
    const session = "ses_tools_forgotten";
    const context = managed(session, () => []);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const update = (ended: (index: number) => boolean) =>
      fixture.handlers.get("tool_execution_update")?.(
        {
          args: {},
          partialResult: {
            details: {
              progress: Array.from(
                { length: AGENT_STREAM_TOOL_LIMITS.subagents + 1 },
                (_, index) => ({
                  assignment: `Task ${index}`,
                  id: `Kid${index}`,
                  status: ended(index) ? "completed" : "running",
                })
              ),
            },
          },
          toolCallId: "k1",
          toolName: "task",
        },
        context
      );
    const listing = (label: string, running: boolean) =>
      until(label, () =>
        published(session).findLast(
          (frame) =>
            frame.kind === "subagents" &&
            frame.subagents.length > 0 &&
            frame.subagents.every((child) => (child.state === "running") === running)
        )
      );
    try {
      await replay(session, "inbox-tools-forgotten-watch", ["subagents"]);
      await update(() => false);
      expect(await listing("the frame of children all running", true)).toMatchObject({
        omitted: 1,
        runningOmitted: 1,
      });
      await update((index) => index > 0);
      const kept = await listing("the frame of the kept children all ended", false);
      expect(kept).toMatchObject({ omitted: 1, runningOmitted: 1 });
      expect(kept?.kind === "subagents" ? kept.subagents.map(({ id }) => id) : []).not.toContain(
        "Kid0"
      );
      await update(() => true);
      expect(
        await until("the frame that counts no child left out running", () =>
          published(session).findLast(
            (frame) => frame.kind === "subagents" && frame.runningOmitted === 0
          )
        )
      ).toMatchObject({ omitted: 1 });
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  // A task's result can leave the ring while its children run, a viewer holding it from a page.
  // The recorded session holds its process's exit, which this process reads off its branch: that
  // exit ended the children's run, so each ends at its own last reply, and the page holds the
  // result at that end, which the jobs' later records leave as it is.
  test("a task's result that only a page holds ends with its children at their own last replies once the recorded session's exit off the branch is read, and the jobs' later records leave it so", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    // A fresh module reads this test's NATS fixture rather than a prior test's cached module.
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-paged-result"
    );
    const fixture = createPi();
    const session = "ses_tools_paged_result";
    const recorded = readFileSync(SESSION_FILE, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as BranchEntry);
    const endAt = recorded.findIndex((entry) => entry["customType"] === "async-result");
    const running = recorded.slice(0, endAt);
    // The task's two jobs end with the `async-result` message, then with the `wait` result.
    const waited = recorded.findIndex((entry) => entry["id"] === "c54a8429");
    const [first, ...ends] = recorded.slice(endAt, waited + 1);
    const lastEnd = ends.at(-1);
    if (first === undefined || lastEnd === undefined) throw new Error("Expected the jobs' ends");
    const from = Date.parse(String(running.at(-1)?.["timestamp"]));
    const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
      journaled(
        `later-${index}`,
        index === 0 ? String(running.at(-1)?.id) : `later-${index - 1}`,
        prompt(`A later prompt, ${index}.`, from + 1 + index)
      )
    );
    let branch: readonly BranchEntry[] = [...running, ...later];
    // Each child's file as it stands before its job's end. A `task` child that completes is kept
    // alive (`task/executor.ts:5441`), so the release writes its `session_exit` only when it parks
    // the idle child after its run returned and its job ended (`:3950-3957`): the recording's
    // exits come five seconds after the `wait` result.
    const directory = scratch();
    const file = path.join(directory, "session.jsonl");
    writeFileSync(file, readFileSync(SESSION_FILE));
    mkdirSync(path.join(directory, "session"));
    for (const child of ["ChronicPerch", "DefiniteSparrow"]) {
      const own = path.join(path.dirname(SESSION_FILE), "session", `${child}.jsonl`);
      const lines = readFileSync(own, "utf8")
        .split("\n")
        .filter((line) => line !== "" && JSON.parse(line).customType !== "session_exit");
      writeFileSync(path.join(directory, "session", `${child}.jsonl`), `${lines.join("\n")}\n`);
    }
    const base = managed(session, () => branch);
    const context = {
      ...base,
      sessionManager: { ...base.sessionManager, getSessionFile: () => file },
    };
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const results = (frames: readonly AgentStreamFrame[]) =>
      frames.flatMap((frame) =>
        frame.kind === "tool-result" && frame.result.toolCallId === TASK ? [frame.result] : []
      );
    try {
      const control = natsState.controls.get(agentStreamControlSubject(session));
      if (control === undefined) throw new Error("no control subscription");
      control.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
      control.push(
        JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }),
        "inbox-paged-tail"
      );
      const tail = (await answerOn("inbox-paged-tail")) as {
        readonly earlier?: string;
        readonly frames: readonly AgentStreamFrame[];
      };
      expect(results(tail.frames)).toEqual([]);
      await until("each child ended at its own last reply", () => {
        const frame = published(session).findLast((each) => each.kind === "subagents");
        return (
          frame?.kind === "subagents" &&
          frame.subagents.length === 2 &&
          frame.subagents.every((child) => child.state === "completed")
        );
      });
      const paged = async (inbox: string) => {
        control.push(
          JSON.stringify({ before: tail.earlier, type: "history", v: AGENT_STREAM_PROTOCOL }),
          inbox
        );
        const [result] = results(((await answerOn(inbox)) as AgentStreamHistoryPage).frames);
        return [result?.status, result?.endedAt];
      };
      const before = await paged("inbox-paged-page");
      // Oh My Pi appends the jobs' ends to the branch, and the next message the host starts reads
      // the journal through them.
      branch = [...branch, { ...first, parentId: later.at(-1)?.id }, ...ends];
      await fixture.handlers.get("message_start")?.(
        { message: { content: [], role: "assistant", timestamp: from + 1_000_000 } },
        context
      );
      const ended = Date.parse("2026-12-18T08:47:07.077Z");
      expect([before, await paged("inbox-paged-again")]).toEqual([
        ["completed", ended],
        ["completed", ended],
      ]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a call a page reads from behind a compaction's cut draws the start and the intent its start entry records", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-tools-paged-start"
    );
    const fixture = createPi();
    const session = "ses_tools_paged_start";
    const at = (ms: number) => new Date(ms).toISOString();
    const startedAt = 1_700_000_000_500;
    const reply = {
      content: [{ arguments: { command: "make" }, id: "old-call", name: "bash", type: "toolCall" }],
      role: "assistant",
      timestamp: 1_700_000_000_400,
    };
    const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
      journaled(
        `later-${index}`,
        index === 0 ? "t1" : `later-${index - 1}`,
        prompt(`A later prompt, ${index}.`, 1_700_000_001_000 + index)
      )
    );
    const branch: readonly BranchEntry[] = [
      journaled("u1", null, prompt("Build it.", 1_700_000_000_300)),
      journaled("r1", "u1", reply),
      {
        customType: "tool_execution_start",
        data: {
          intent: "Building the old tree",
          startedAt: at(startedAt),
          toolCallId: "old-call",
          toolName: "bash",
        },
        id: "s1",
        parentId: "r1",
        timestamp: at(startedAt),
        type: "custom",
      },
      journaled("t1", "s1", {
        content: [{ text: "Built.", type: "text" }],
        isError: false,
        role: "toolResult",
        timestamp: 1_700_000_000_600,
        toolCallId: "old-call",
        toolName: "bash",
      }),
      ...later,
      {
        firstKeptEntryId: "later-0",
        id: "cut",
        parentId: later.at(-1)?.id ?? null,
        summary: "Built the old tree.",
        timestamp: at(1_700_000_002_000),
        tokensBefore: 1_000,
        type: "compaction",
      },
    ];
    const context = managed(session, () => branch);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const calls = (frames: readonly AgentStreamFrame[]) =>
      frames
        .flatMap((frame) => (frame.kind === "message" ? frame.message.parts : []))
        .flatMap((part) =>
          part.type === "tool-call" && part.toolCallId === "old-call" ? [part] : []
        );
    try {
      const control = natsState.controls.get(agentStreamControlSubject(session));
      if (control === undefined) throw new Error("no control subscription");
      control.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
      control.push(
        JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }),
        "inbox-paged-start-tail"
      );
      const tail = (await answerOn("inbox-paged-start-tail")) as {
        readonly earlier?: string;
        readonly frames: readonly AgentStreamFrame[];
      };
      expect(calls(tail.frames)).toEqual([]);
      control.push(
        JSON.stringify({ before: tail.earlier, type: "history", v: AGENT_STREAM_PROTOCOL }),
        "inbox-paged-start"
      );
      const page = (await answerOn("inbox-paged-start")) as AgentStreamHistoryPage;
      expect(calls(page.frames)).toMatchObject([{ startedAt, title: "Building the old tree" }]);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });
});
