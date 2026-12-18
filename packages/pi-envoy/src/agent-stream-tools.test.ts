import { describe, expect, test } from "bun:test";
import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPart,
  type AgentStreamPlanStatus,
  type AgentStreamToolResult,
  readAgentStreamImagePiece,
} from "@legion/contracts";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { OmpAgentStreamTools, type OmpCursorSource, type OmpJob } from "./agent-stream-tools";
import { transcriptMessages } from "./transcript-messages";

// Cut from a recorded Oh My Pi 18.18.6 session: a `todo` list worked through, one `task` call that
// started two background children, the first's end delivered as an `async-result` message and the
// second's by a `wait` result, and each child's own session file beside the parent's.
const FIXTURE = path.join(import.meta.dir, "../test/fixtures/omp-subagents");
const SESSION_FILE = path.join(FIXTURE, "session.jsonl");

const scratch = temporaryDirectories("omp-child-calls");

const TODO_INIT = "toolu_01Qp61yCmycChJ46FaGLHY6P";
const TASK = "toolu_0139ELP6Uw79tYSxqVy41nYw";
const READ = "toolu_01FLWpfzJ6ipYeup92pyYYeX";
const WAIT = "toolu_01E39tb7vLaqWVaFkavqnCmr";
const TODO_LAST = "toolu_01V9e2UFJd7RhFog6ZUVxzzX";

interface Phase {
  readonly name: string;
  readonly tasks: readonly { readonly content: string; readonly status: AgentStreamPlanStatus }[];
}

interface Entry {
  readonly type: string;
  readonly customType?: string;
  readonly timestamp: string;
  readonly data?: { readonly toolCallId?: string };
  readonly message?: {
    readonly role: string;
    readonly toolCallId?: string;
    readonly toolName?: string;
    readonly timestamp: number;
    readonly details?: { readonly phases?: readonly Phase[] };
  };
}

function recorded(): Entry[] {
  return readFileSync(SESSION_FILE, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Entry);
}

function resultOf(branch: readonly Entry[], toolCallId: string) {
  const entry = branch.find((each) => each.message?.toolCallId === toolCallId);
  if (entry?.message === undefined) throw new Error(`no result for ${toolCallId}`);
  return entry.message;
}

function startOf(branch: readonly Entry[], toolCallId: string): number {
  const entry = branch.find(
    (each) => each.customType === "tool_execution_start" && each.data?.toolCallId === toolCallId
  );
  if (entry === undefined) throw new Error(`no start for ${toolCallId}`);
  return Date.parse(entry.timestamp);
}

/** A publisher and the records it describes calls by and answers cursors from, as the extension
 *  pairs them, over `branch`; `changed` stands for the extension's publish of the state frames. */
function session(
  branch: readonly unknown[],
  sessionFile = SESSION_FILE,
  changed: () => void = () => undefined
) {
  const tools: OmpAgentStreamTools = new OmpAgentStreamTools({
    changed,
    mint: (body) => publisher.mintCursor(body),
    sessionFile: () => sessionFile,
  });
  const source = (sessionID: string): OmpCursorSource => ({
    branch: () => branch,
    page: (messages, earlier) => publisher.adapterPage(sessionID, messages, earlier),
  });
  const publisher: AgentStreamPublisher = new AgentStreamPublisher({
    answerCursor: (sessionID, body) => tools.answer(body, source(sessionID)),
    describeTools: tools.describer,
    imageData: (sessionID, locator) => tools.image(locator, source(sessionID)),
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
  });
  return { publisher, tools };
}

function restored(branch: readonly Entry[]) {
  const pair = session(branch);
  pair.tools.restore(branch, 0);
  pair.publisher.restore(transcriptMessages(branch, branch).messages);
  pair.publisher.noteViewer();
  return pair;
}

type ToolCallPart = Extract<AgentStreamPart, { type: "tool-call" }>;

function calls(frames: readonly AgentStreamFrame[]): Map<string, ToolCallPart> {
  const found = new Map<string, ToolCallPart>();
  for (const frame of frames) {
    if (frame.kind !== "message") continue;
    for (const part of frame.message.parts) {
      if (part.type === "tool-call") found.set(part.toolCallId, part);
    }
  }
  return found;
}

function results(frames: readonly AgentStreamFrame[]): Map<string, AgentStreamToolResult> {
  const found = new Map<string, AgentStreamToolResult>();
  for (const frame of frames) {
    if (frame.kind === "tool-result") found.set(frame.result.toolCallId, frame.result);
  }
  return found;
}

/** An assistant message holding one call, as Oh My Pi's journal keeps it. */
function assistantCall(id: string, name: string, intent: string, timestamp: number) {
  return {
    content: [{ arguments: {}, id, intent, name, type: "toolCall" }],
    role: "assistant",
    timestamp,
  };
}

function toolResult(toolCallId: string, toolName: string, timestamp: number, details: unknown) {
  return {
    content: [{ text: "", type: "text" }],
    details,
    isError: false,
    role: "toolResult",
    timestamp,
    toolCallId,
    toolName,
  };
}

/** `message` as the journal entry that holds it. */
function journal(message: { readonly timestamp: number }) {
  return {
    id: `e${message.timestamp}`,
    message,
    timestamp: new Date(message.timestamp).toISOString(),
    type: "message",
  };
}

describe("Oh My Pi's tool calls in the live view", () => {
  test("each recorded call carries its kind, its intent as its title, its status, its start and its view", () => {
    const branch = recorded();
    const { publisher } = restored(branch);
    const frames = publisher.replay("s1").frames;
    const byCall = calls(frames);

    expect(byCall.get(TODO_INIT)).toMatchObject({
      kind: "plan",
      startedAt: startOf(branch, TODO_INIT),
      status: "completed",
      title: "Setting up task workflow",
    });
    expect(byCall.get(TASK)).toMatchObject({
      kind: "subagent",
      startedAt: startOf(branch, TASK),
      status: "completed",
      title: "Running parallel subagents for date and hostname",
      view: {
        kind: "subagent",
        tasks: [
          { title: "Print the current date using bash" },
          { title: "Print the hostname using bash" },
        ],
      },
    });
    expect(byCall.get(READ)).toMatchObject({
      kind: "read",
      startedAt: startOf(branch, READ),
      title: "Reading a.txt",
      view: { kind: "read", path: "a.txt" },
    });
    expect(byCall.get(WAIT)).toMatchObject({
      kind: "other",
      title: "Waiting for DefiniteSparrow to complete",
    });

    const byResult = results(frames);
    expect(byResult.get(TASK)).toMatchObject({
      endedAt: resultOf(branch, TASK).timestamp,
      status: "completed",
      view: { children: ["ChronicPerch", "DefiniteSparrow"], kind: "subagent" },
    });
    expect(byResult.get(READ)).toMatchObject({
      endedAt: resultOf(branch, READ).timestamp,
      status: "completed",
    });
  });

  test("a task call whose children run in the background is in progress until a record ends each child", () => {
    const branch = recorded();
    const firstEnd = branch.findIndex((each) => each.customType === "async-result");
    const lastEnd = branch.findIndex((each) => each.message?.toolCallId === WAIT);
    const { publisher, tools } = restored(branch.slice(0, firstEnd));
    const frames = publisher.replay("s1").frames;
    expect(calls(frames).get(TASK)?.status).toBe("in_progress");
    expect(results(frames).get(TASK)?.status).toBe("in_progress");

    for (const entry of branch.slice(firstEnd, lastEnd)) tools.entry(entry);
    expect(tools.takeRedraws()).toEqual([]);
    tools.entry(branch[lastEnd]);
    expect(tools.takeRedraws()).toEqual([TASK]);
    expect(tools.takeRedraws()).toEqual([]);
    expect(results(publisher.replay("s1").frames).get(TASK)?.status).toBe("completed");
  });

  test("a todo result's whole list is its view and the session's plan, each entry as its phase holds it", () => {
    const branch = recorded();
    const { publisher, tools } = restored(branch);
    const asListed = (toolCallId: string) =>
      (resultOf(branch, toolCallId).details?.phases ?? []).flatMap((phase) =>
        phase.tasks.map((task) => ({
          content: task.content,
          phase: phase.name,
          status: task.status,
        }))
      );

    expect(results(publisher.replay("s1").frames).get(TODO_INIT)?.view).toEqual({
      kind: "plan",
      plan: { entries: asListed(TODO_INIT) },
    });
    expect(asListed(TODO_INIT).map(({ status }) => status)).toEqual([
      "in_progress",
      "pending",
      "pending",
    ]);
    const { plan, toolCallId } = tools.plan();
    expect({ plan, toolCallId }).toEqual({
      plan: { entries: asListed(TODO_LAST) },
      toolCallId: TODO_LAST,
    });

    publisher.setPlan("frames", plan, toolCallId);
    expect(publisher.replay("s1").frames.some(({ kind }) => kind === "plan")).toBe(false);
    expect(
      publisher.replay("s1", ["plan"]).frames.filter(({ kind }) => kind === "plan")
    ).toMatchObject([{ plan: { entries: asListed(TODO_LAST) }, toolCallId: TODO_LAST }]);
  });

  test("a task call's two children are linked to it and end as the async-result and wait records say", () => {
    const branch = recorded();
    const { tools } = restored(branch);
    const started = startOf(branch, TASK);

    const [date, hostname, ...rest] = tools.subagents();
    expect(rest).toEqual([]);
    expect(date).toMatchObject({
      agent: "task",
      endedAt: started + 4396,
      id: "ChronicPerch",
      startedAt: started,
      state: "completed",
      title: "Print the current date using bash",
      toolCallId: TASK,
    });
    expect(hostname).toMatchObject({
      agent: "task",
      endedAt: 1797583627115,
      id: "DefiniteSparrow",
      startedAt: 1797583627115 - 4711,
      state: "completed",
      title: "Print the hostname using bash",
      toolCallId: TASK,
    });
    expect(hostname?.outcome).toContain("Hostname: `example-host`");
  });

  test("a child still running when its session's process ended reads incomplete", () => {
    const branch = recorded();
    const waited = branch.findIndex((each) => each.message?.toolCallId === WAIT);
    const { tools } = restored([...branch.slice(0, waited), ...branch.slice(waited + 1)]);
    expect(tools.subagents().map(({ id, state }) => [id, state])).toEqual([
      ["ChronicPerch", "completed"],
      ["DefiniteSparrow", "incomplete"],
    ]);
  });

  test("on restore a child the host lists as ended takes the job's end, one it lists nowhere reads incomplete, and one it runs keeps its state", () => {
    const branch = recorded();
    const beforeEnds = branch.slice(
      0,
      branch.findIndex((each) => each.type === "custom_message")
    );
    const ended = Date.parse("2026-12-18T08:47:06.000Z");
    const { tools } = session(beforeEnds);
    tools.restore(beforeEnds, 0, [
      { agentId: "ChronicPerch", endTime: ended, id: "ChronicPerch", status: "completed" },
    ]);
    expect(tools.subagents().map(({ endedAt, id, state }) => [id, state, endedAt])).toEqual([
      ["ChronicPerch", "completed", ended],
      ["DefiniteSparrow", "incomplete", undefined],
    ]);
    tools.restore(beforeEnds, 0, [{ id: "DefiniteSparrow", status: "running" }]);
    expect(tools.subagents().map(({ id, state }) => [id, state])).toEqual([
      ["ChronicPerch", "incomplete"],
      ["DefiniteSparrow", "pending"],
    ]);
  });

  // Behind a compaction's cut Oh My Pi reads a result's details back from its store, all but the
  // newest to-do snapshot's, which it keeps whole (`entriesKeptWholeOnPath`).
  test("behind a compaction's cut the newest to-do list restores, and no task or wait result's details are read", () => {
    const behindCut = recorded().map((entry) => {
      const message = entry.message;
      if (message?.toolName !== "task" && message?.toolName !== "wait") return entry;
      const cold = { ...message };
      Object.defineProperty(cold, "details", {
        enumerable: true,
        get: () => {
          throw new Error(
            `the details of ${String(message.toolCallId)}, behind the cut, were read`
          );
        },
      });
      return { ...entry, message: cold };
    });
    const live: Entry = {
      type: "message",
      timestamp: new Date(10_000).toISOString(),
      message: { role: "user", timestamp: 10_000 },
    };
    const branch = [...behindCut, live];
    const { tools } = session(branch);
    tools.restore(branch, branch.length - 1);
    expect(tools.plan()).toEqual(restored(recorded()).tools.plan());
    expect(tools.subagents()).toEqual([]);
  });

  test("a task call's live progress moves its children on, and a journal entry behind it moves none back", () => {
    const branch = recorded();
    const { tools } = session([]);
    tools.restore([], 0);
    tools.started(TASK, "Running parallel subagents", 5_000);
    const progress = (status: string) => ({
      details: {
        progress: [
          {
            agent: "task",
            assignment: "Print the current date using bash",
            currentToolIntent: "Printing current date",
            durationMs: 900,
            id: "ChronicPerch",
            recentOutput: [],
            recentTools: [
              { endMs: 3, intent: "Checking the clock", tool: "bash" },
              { endMs: 2, intent: "Reading notes", isError: true, tool: "read" },
              { endMs: 1, tool: "grep" },
              { endMs: 0, tool: "glob" },
            ],
            status,
            toolCount: 4,
          },
        ],
      },
    });
    expect(tools.updated(TASK, "task", progress("running"))).toBe(true);
    const running = {
      activity: "Printing current date",
      recentCalls: [
        { kind: "search", status: "completed", toolName: "grep" },
        { kind: "read", status: "failed", title: "Reading notes", toolName: "read" },
        { kind: "execute", status: "completed", title: "Checking the clock", toolName: "bash" },
      ],
      startedAt: 5_000,
      state: "running",
      toolCount: 4,
    };
    expect(tools.subagents()).toMatchObject([running]);

    // The journal's copy of the call's result was taken while the child was still pending.
    tools.entry(branch.find((each) => each.message?.toolCallId === TASK));
    expect(tools.subagents()[0]).toMatchObject(running);

    expect(tools.updated(READ, "bash", { details: {} })).toBe(false);
    tools.updated(TASK, "task", progress("completed"));
    expect(tools.subagents()[0]).toMatchObject({ endedAt: 5_900, state: "completed" });
  });

  test("a child's cursor pages its own session file's rows, and no cursor reaches a file the session's records do not name", async () => {
    const branch = recorded();
    const { publisher, tools } = restored(branch);
    const cursor = tools.subagents()[0]?.transcript;
    if (cursor === undefined) throw new Error("the child carries no transcript cursor");
    const page = (await publisher.answerHistory("s1", cursor)) as AgentStreamHistoryPage;
    expect(page.earlier).toBeUndefined();
    expect(
      page.frames.map((frame) => (frame.kind === "message" ? frame.message.role : frame.kind))
    ).toEqual(["user", "assistant", "tool-result", "assistant"]);
    expect(JSON.stringify(page.frames[0])).toContain("Print the current date using bash");
    expect([...calls(page.frames).values()]).toMatchObject([
      {
        kind: "execute",
        title: "Printing current date",
        toolName: "bash",
        view: { command: "date", kind: "execute" },
      },
    ]);

    const older = publisher.mintCursor(JSON.stringify(["c", "ChronicPerch", 2]));
    if (older === undefined) throw new Error("no cursor for the older page");
    const before = (await publisher.answerHistory("s1", older)) as AgentStreamHistoryPage;
    expect(
      before.frames.map((frame) => (frame.kind === "message" ? frame.message.role : frame.kind))
    ).toEqual(["user", "assistant"]);

    for (const body of [
      ["c", "SomeoneElse"],
      ["c", "../session"],
      ["c", "ChronicPerch", -1],
    ]) {
      const minted = publisher.mintCursor(JSON.stringify(body));
      if (minted === undefined) throw new Error("no cursor");
      expect(await publisher.answerHistory("s1", minted)).toBeUndefined();
    }
    expect(
      await publisher.answerHistory("s1", cursor.replace("Chronic", "Definite"))
    ).toBeUndefined();
  });

  test("an image's bytes come back in pieces through the cursor its message's image carries", async () => {
    const data = "QUJD".repeat(200_000);
    const user = {
      content: [
        { text: "see this", type: "text" },
        { data, mimeType: "image/png", type: "image" },
        { data: "blob:sha256:00", mimeType: "image/png", type: "image" },
      ],
      role: "user",
      timestamp: 50,
    };
    const branch = [
      {
        id: "u",
        message: user,
        parentId: null,
        timestamp: "1970-01-01T00:00:00.050Z",
        type: "message",
      },
    ];
    const { publisher, tools } = session(branch);
    tools.restore(branch, 0);
    publisher.restore(transcriptMessages(branch, branch).messages);
    publisher.noteViewer();
    const [frame] = publisher.replay("s1").frames;
    if (frame?.kind !== "message") throw new Error("the replay holds no message");
    const images = frame.message.images ?? [];
    expect(images).toMatchObject([{ bytes: (data.length / 4) * 3, mimeType: "image/png" }]);

    let cursor: string | undefined = images[0]?.cursor;
    let joined = "";
    let pieces = 0;
    while (cursor !== undefined) {
      const piece = readAgentStreamImagePiece(await publisher.answerHistory("s1", cursor), "s1");
      if (piece === undefined) throw new Error("an image cursor answered no piece");
      expect(Buffer.byteLength(JSON.stringify(piece))).toBeLessThanOrEqual(
        AGENT_STREAM_LIMITS.historyBytes
      );
      joined += piece.image.data;
      pieces += 1;
      cursor = piece.image.next;
    }
    expect(pieces).toBe(2);
    expect(joined).toBe(data);
  });

  test("a call whose job runs in the background is in progress until a record ends the job", () => {
    const { publisher, tools } = session([]);
    tools.restore([], 0);
    publisher.noteViewer();
    const background = (state: string) => ({ async: { jobId: "bg_1", state, type: "bash" } });
    const call = assistantCall("b1", "bash", "Sleeping for 2400 seconds", 1_000);
    const result = toolResult("b1", "bash", 1_500, background("running"));
    tools.started("b1", "Sleeping for 2400 seconds", 1_100);
    publisher.record("frames", call, false, undefined, "journal");
    tools.ended("b1", "bash", result, false, 1_500);
    tools.entry(journal(result));
    publisher.record("frames", result, false, undefined, "journal");
    const statuses = () => {
      const frames = publisher.replay("s1").frames;
      return [calls(frames).get("b1")?.status, results(frames).get("b1")?.status];
    };
    expect(statuses()).toEqual(["in_progress", "in_progress"]);
    expect(tools.takeRedraws()).toEqual([]);

    // Output the job streams after the call returned moves nothing.
    expect(tools.updated("b1", "bash", { details: background("running") })).toBe(false);
    expect(tools.updated("b1", "bash", { details: background("completed") })).toBe(true);
    expect(tools.takeRedraws()).toEqual(["b1"]);
    expect(statuses()).toEqual(["completed", "completed"]);
    expect(tools.takeRedraws()).toEqual([]);
  });

  test("a background job ends as its async-result says, one the process outlived reads incomplete, and so does one the restored host no longer lists", () => {
    const running = toolResult("b1", "bash", 1_500, {
      async: { jobId: "bg_1", state: "running", type: "bash" },
    });
    const branch = [journal(assistantCall("b1", "bash", "Sleeping", 1_000)), journal(running)];
    const settled = (ending: unknown, jobs?: readonly OmpJob[]) => {
      const whole = ending === undefined ? branch : [...branch, ending];
      const { publisher, tools } = session(whole);
      tools.restore(whole, 0, jobs);
      publisher.restore(transcriptMessages(whole, whole).messages);
      publisher.noteViewer();
      return results(publisher.replay("s1").frames).get("b1")?.status;
    };
    expect(settled(undefined)).toBe("in_progress");
    expect(
      settled({
        customType: "async-result",
        details: { jobs: [{ jobId: "bg_1", status: "cancelled", type: "bash" }] },
        type: "custom_message",
      })
    ).toBe("failed");
    expect(settled({ customType: "session_exit", type: "custom" })).toBe("incomplete");
    expect(settled(undefined, [])).toBe("incomplete");
    expect(settled(undefined, [{ id: "bg_1", status: "running" }])).toBe("in_progress");
    expect(settled(undefined, [{ endTime: 2_000, id: "bg_1", status: "completed" }])).toBe(
      "completed"
    );
  });

  test("a child whose work was done but whose merge failed reads completed, and one that failed reads failed", () => {
    const { tools } = session([]);
    tools.restore([], 0);
    tools.ended(
      TASK,
      "task",
      {
        details: {
          results: [
            { error: "merge conflict in a.txt", exitCode: 0, id: "Merged", output: "Done." },
            { error: "exited", exitCode: 1, id: "Broke", output: "" },
            { aborted: true, exitCode: 0, id: "Stopped", output: "" },
          ],
        },
      },
      false,
      2_000
    );
    expect(tools.subagents().map(({ id, outcome, state }) => [id, state, outcome])).toEqual([
      ["Merged", "completed", "Done."],
      ["Broke", "failed", "exited"],
      ["Stopped", "failed", undefined],
    ]);
  });

  test("a child's last calls take their status from its own file, a backgrounded one in progress until the file records its job's end", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "Kid.jsonl");
    mkdirSync(path.dirname(childFile));
    const lines = (...entries: unknown[]) =>
      entries.map((entry) => `${JSON.stringify(entry)}\n`).join("");
    writeFileSync(
      childFile,
      lines(
        {
          ...journal(assistantCall("k1", "bash", "Sleeping for 2400 seconds", 10)),
          id: "c1",
          parentId: null,
        },
        {
          ...journal(
            toolResult("k1", "bash", 20, {
              async: { jobId: "bg_1", state: "running", type: "bash" },
            })
          ),
          id: "c2",
          parentId: "c1",
        }
      )
    );
    let changes = 0;
    const { tools } = session([], sessionFile, () => {
      changes += 1;
    });
    tools.restore([], 0);
    const progress = (status: string) => ({
      details: {
        progress: [
          {
            assignment: "Sleep",
            id: "Kid",
            recentTools: [{ endMs: 20, intent: "Sleeping for 2400 seconds", tool: "bash" }],
            status,
          },
        ],
      },
    });
    tools.updated(TASK, "task", progress("running"));
    await until("the child's file read", () => changes >= 1);
    expect(tools.subagents()[0]?.recentCalls).toEqual([
      {
        kind: "execute",
        status: "in_progress",
        title: "Sleeping for 2400 seconds",
        toolName: "bash",
      },
    ]);

    appendFileSync(
      childFile,
      lines({
        customType: "async-result",
        details: { jobs: [{ jobId: "bg_1", status: "completed", type: "bash" }] },
        id: "c3",
        parentId: "c2",
        type: "custom_message",
      })
    );
    tools.updated(TASK, "task", progress("completed"));
    await until("the child's file read again", () => changes >= 2);
    expect(tools.subagents()[0]?.recentCalls).toMatchObject([
      { status: "completed", toolName: "bash" },
    ]);
  });

  test("past the cap the session forgets an ended child before a running one and counts it, and a task's result counts the children past its view", () => {
    const { tools } = session([], "");
    tools.restore([], 0);
    const count = AGENT_STREAM_TOOL_LIMITS.subagents + 2;
    const progress = Array.from({ length: count }, (_, index) => ({
      assignment: `Task ${index}`,
      id: `Kid${index}`,
      status: index < 2 ? "running" : "completed",
    }));
    tools.updated(TASK, "task", { details: { progress } });
    const ids = tools.subagents().map(({ id }) => id);
    expect(ids.slice(0, 2)).toEqual(["Kid0", "Kid1"]);
    expect(ids).toHaveLength(AGENT_STREAM_TOOL_LIMITS.subagents);
    expect(ids).not.toContain("Kid2");
    expect(ids).not.toContain("Kid3");
    expect(tools.omittedSubagents()).toBe(2);

    const result = toolResult(TASK, "task", 3_000, { progress });
    expect(tools.describer.result(result, result.content)?.view).toMatchObject({
      kind: "subagent",
      omitted: count - AGENT_STREAM_TOOL_LIMITS.subagentTasks,
    });
  });

  test("a call Oh My Pi recorded no intent for goes out titled by its tool's name", () => {
    const { publisher, tools } = session([]);
    tools.restore([], 0);
    publisher.noteViewer();
    publisher.record(
      "frames",
      {
        content: [{ arguments: { path: "a.txt" }, id: "r1", name: "read", type: "toolCall" }],
        role: "assistant",
        timestamp: 1_000,
      },
      false,
      undefined,
      "journal"
    );
    expect(calls(publisher.replay("s1").frames).get("r1")?.title).toBe("read");
  });

  test("an edit's result draws the change its details record, and an ask call its form's question", () => {
    const { tools } = session([]);
    const edited = {
      content: [{ text: "Updated a.txt", type: "text" }],
      details: {
        diff: "",
        perFileResults: [
          { newText: "alpha\nbeta\ngamma\n", oldText: "alpha\ngamma\n", path: "a.txt" },
          { newText: "fresh\n", path: "b.txt" },
        ],
      },
      isError: false,
      role: "toolResult",
      timestamp: 10,
      toolCallId: "e1",
      toolName: "edit",
    };
    const result = tools.describer.result(edited, edited.content);
    expect(result?.view).toEqual({
      diff: {
        files: [
          {
            hunks: [
              {
                lines: [
                  { kind: "context", text: "alpha" },
                  { kind: "added", text: "beta" },
                  { kind: "context", text: "gamma" },
                ],
                newStart: 1,
                oldStart: 1,
              },
            ],
            path: "a.txt",
          },
          {
            hunks: [{ lines: [{ kind: "added", text: "fresh" }], newStart: 1, oldStart: 0 }],
            path: "b.txt",
          },
        ],
      },
      kind: "edit",
    });

    const html =
      "<form><p>Which database?</p>" +
      '<label><input type="radio" name="db" value="sqlite"> SQLite</label>' +
      '<label><input type="radio" name="db" value="pg"> Postgres</label></form>';
    const ask = tools.describer.call(
      { arguments: { html }, id: "q1", name: "ask", part: { intent: "Asking which database" } },
      { role: "assistant", timestamp: 20 },
      false
    );
    expect(ask).toEqual({
      kind: "question",
      title: "Asking which database",
      view: {
        kind: "question",
        question: { choices: ["SQLite", "Postgres"], question: "Which database?" },
      },
    });
  });
});
