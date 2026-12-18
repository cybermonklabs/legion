import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamPart,
  type AgentStreamPlanStatus,
  type AgentStreamToolResult,
} from "@legion/contracts";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { OmpAgentStreamTools } from "./agent-stream-tools";
import { transcriptMessages } from "./transcript-messages";

// Cut from a recorded Oh My Pi 18.18.6 session: a `todo` list worked through, one `task` call that
// started two background children, the first's end delivered as an `async-result` message and the
// second's by a `wait` result, and each child's own session file beside the parent's.
const FIXTURE = path.join(import.meta.dir, "../test/fixtures/omp-subagents");
const SESSION_FILE = path.join(FIXTURE, "session.jsonl");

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
 *  pairs them, over `branch`. */
function session(branch: readonly unknown[]) {
  const tools: OmpAgentStreamTools = new OmpAgentStreamTools({
    mint: (body) => publisher.mintCursor(body),
    sessionFile: () => SESSION_FILE,
  });
  const publisher: AgentStreamPublisher = new AgentStreamPublisher({
    answerCursor: (sessionID, body) =>
      tools.answer(sessionID, body, {
        branch: () => branch,
        page: (messages, earlier) => publisher.adapterPage(sessionID, messages, earlier),
      }),
    describeTools: tools.describer,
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

  test("a child the host no longer runs reads incomplete on restore, one it runs keeps its state", () => {
    const branch = recorded();
    const beforeEnds = branch.slice(
      0,
      branch.findIndex((each) => each.type === "custom_message")
    );
    const { tools } = session(beforeEnds);
    tools.restore(beforeEnds, 0, (id) => id === "DefiniteSparrow");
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
    publisher.noteViewer();
    const images = tools.describer.images?.(user, user.content) ?? [];
    expect(images).toMatchObject([{ bytes: (data.length / 4) * 3, mimeType: "image/png" }]);

    let cursor: string | undefined = images[0]?.cursor;
    let joined = "";
    let pieces = 0;
    while (cursor !== undefined) {
      const piece = (await publisher.answerHistory("s1", cursor)) as
        | AgentStreamImagePiece
        | undefined;
      if (piece === undefined) throw new Error("an image cursor answered nothing");
      const { image, ...page } = piece;
      expect(page).toEqual({
        frames: [],
        kind: "history",
        session_id: "s1",
        v: AGENT_STREAM_PROTOCOL,
      });
      expect(Buffer.byteLength(JSON.stringify(piece))).toBeLessThanOrEqual(
        AGENT_STREAM_LIMITS.historyBytes
      );
      joined += image.data;
      pieces += 1;
      cursor = image.next;
    }
    expect(pieces).toBe(2);
    expect(joined).toBe(data);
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
