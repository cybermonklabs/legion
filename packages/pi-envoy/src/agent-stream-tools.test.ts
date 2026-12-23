import { afterEach, describe, expect, test } from "bun:test";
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
import { AgentStreamPublisher, agentStreamKey } from "@legion/pi-shared/agent-stream";
import { AgentWork, type AgentWorkOwned } from "@legion/pi-shared/agent-work";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { fileSessionStorage } from "../test/session-storage";
import { OmpAgentStreamTools, type OmpCursorSource } from "./agent-stream-tools";
import { type ChildTimes, noteRuns, type OmpJob, type OmpLiveRun } from "./omp-jobs";
import { OmpLiveRuns } from "./omp-live-runs";
import type { OmpLiveSource } from "./omp-live-source";
import { RequestedChildren } from "./omp-requested-children";
import { SessionFileCalls, watchChildSession } from "./omp-session-file";
import { entryTime } from "./omp-turn-rules";
import { transcriptMessages } from "./transcript-messages";

// Cut from a recorded Oh My Pi 18.18.6 session: a `todo` list worked through, one `task` call that
// started two background children, the first's end delivered as an `async-result` message and the
// second's by a `wait` result, and each child's own session file beside the parent's.
const FIXTURE = path.join(import.meta.dir, "../test/fixtures/omp-subagents");
const SESSION_FILE = path.join(FIXTURE, "session.jsonl");

// Cut from a recorded Oh My Pi 18.18.6 session whose `task` call started BadCaterpillar in the
// background, which made one `task` call of its own that started BadCaterpillar.UpsetTahr and
// waited for it: each child's own file beside its parent's, the grandchild's in the child's
// directory.
const NESTED = path.join(import.meta.dir, "../test/fixtures/omp-nested");
const CHILD_TASK = "toolu_01S1qn7kTzywbHTawEPnrXpV";
const GRANDCHILD = "BadCaterpillar.UpsetTahr";

const scratch = temporaryDirectories("omp-child-calls");

const activeTools: OmpAgentStreamTools[] = [];
afterEach(() => {
  for (const tools of activeTools.splice(0)) tools.stop();
});

const TODO_INIT = "toolu_01Qp61yCmycChJ46FaGLHY6P";
const TODO_NEXT = "toolu_01SgGBAMrW9u1xy9ZU2mWtUQ";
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
 *  pairs them, over `branch`; `changed` stands for the extension's publish of the state frames,
 *  and `owned` for the work the process taking the session up saw start, by default none of the
 *  recorded fixtures' work. No event of the process reports a subagent's run here. */
function session(
  branch: readonly unknown[],
  sessionFile = SESSION_FILE,
  changed: () => void = () => undefined,
  owned: AgentWorkOwned = () => false,
  live: Partial<OmpLiveSource> = {}
) {
  const watched = new Set<string>();
  const tools: OmpAgentStreamTools = new OmpAgentStreamTools({
    branch: () => branch,
    changed,
    live: {
      confirmed: () => undefined,
      cutOf: () => undefined,
      earlierEnd: () => undefined,
      openedAt: () => undefined,
      entries: () => undefined,
      entry: () => undefined,
      forgotten: () => undefined,
      owned,
      progress: () => [],
      reported: () => false,
      results: () => [],
      runs: () => undefined,
      served: () => ({ earlier: [], start: Number.POSITIVE_INFINITY }),
      ...live,
    },
    mint: (body) => publisher.mintCursor(body),
    sessionFile: () => sessionFile,
    storage: () => fileSessionStorage,
    watch: (file, fileChanged) => {
      const stop = watchChildSession(() => fileSessionStorage, file, fileChanged);
      watched.add(file);
      return () => {
        watched.delete(file);
        stop();
      };
    },
  });
  const source = (sessionID: string): OmpCursorSource => ({
    branch: () => branch,
    page: (messages, earlier, ended) =>
      publisher.adapterPage(sessionID, messages, earlier, ended).page,
  });
  const publisher: AgentStreamPublisher = new AgentStreamPublisher({
    answerCursor: (sessionID, body) => tools.answer(body, source(sessionID)),
    describeTools: tools.describer,
    imageData: (sessionID, locator) => tools.image(locator, source(sessionID)),
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
  });
  activeTools.push(tools);
  return { publisher, tools, watched };
}

function restored(branch: readonly Entry[]) {
  const pair = session(branch);
  pair.tools.restore(branch, 0);
  pair.publisher.restore(transcriptMessages(branch, branch, pair.publisher.keepHeardStop).messages);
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

/** The status the page of the child `id`'s own rows gives each of its calls, oldest first. */
async function pageCalls(publisher: AgentStreamPublisher, id: string) {
  publisher.noteViewer();
  const cursor = publisher.mintCursor(JSON.stringify(["c", id]));
  if (cursor === undefined) throw new Error(`no cursor for ${id}'s page`);
  const page = (await publisher.answerHistory("s1", cursor)) as AgentStreamHistoryPage;
  return [...calls(page.frames).values()].map(({ status }) => status);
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
function journal<M extends { readonly timestamp: number }>(message: M) {
  return {
    id: `e${message.timestamp}`,
    message,
    timestamp: new Date(message.timestamp).toISOString(),
    type: "message",
  };
}

/** The journal's `tool_execution_start` entry of the call `toolCallId`, at `at`. */
function startEntry(toolCallId: string, toolName: string, at: number) {
  const timestamp = new Date(at).toISOString();
  return {
    customType: "tool_execution_start",
    data: { startedAt: timestamp, toolCallId, toolName },
    id: `s${at}`,
    timestamp,
    type: "custom",
  };
}

/** `records` as lines of a session file, each one's parent the one before it, the first's
 *  `parentId`. */
function fileLines(records: readonly { readonly id: string }[], parentId: string | null = null) {
  return records
    .map(
      (record, index) =>
        `${JSON.stringify({ ...record, parentId: index === 0 ? parentId : records[index - 1]?.id })}\n`
    )
    .join("");
}

describe("Oh My Pi's tool calls in the live view", () => {
  test("each recorded call carries its kind, its intent as its title, its status, its start and its view", () => {
    const branch = recorded();
    const { publisher, tools } = restored(branch);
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

    // A call that started work ends at its work's end, and one that started none at its result.
    const children = tools.subagents();
    const childrenEnd = Math.max(...children.map(({ endedAt }) => endedAt ?? 0));
    const byResult = results(frames);
    // A task call's result shows each child it started as its row does: its title, kind and
    // state, and the cursor of its own rows that the subagents frame gives it.
    expect(byResult.get(TASK)).toMatchObject({
      endedAt: childrenEnd,
      status: "completed",
      view: {
        children: ["ChronicPerch", "DefiniteSparrow"],
        kind: "subagent",
        started: children.map(({ agent, id, state, title, transcript }) => ({
          agent,
          id,
          state,
          title,
          transcript,
        })),
      },
    });
    expect(children.map(({ transcript }) => transcript)).toEqual([
      expect.any(String),
      expect.any(String),
    ]);
    expect(byResult.get(READ)).toMatchObject({
      endedAt: resultOf(branch, READ).timestamp,
      status: "completed",
    });
  });

  test("a task call whose children run in the background is in progress with no end until a record ends each child, its result drawn again as each one ends, and then ends at its children's end", () => {
    const branch = recorded();
    const firstEnd = branch.findIndex((each) => each.customType === "async-result");
    const lastEnd = branch.findIndex((each) => each.message?.toolCallId === WAIT);
    const { publisher, tools } = restored(branch.slice(0, firstEnd));
    const frames = publisher.replay("s1").frames;
    expect(calls(frames).get(TASK)?.status).toBe("in_progress");
    expect(results(frames).get(TASK)).toMatchObject({ status: "in_progress" });
    expect(results(frames).get(TASK)?.endedAt).toBeUndefined();
    const started = () => {
      const view = results(publisher.replay("s1").frames).get(TASK)?.view;
      return view?.kind === "subagent" ? view.started?.map(({ id, state }) => [id, state]) : [];
    };

    // The first child's end leaves the call in progress, and its result goes out again with
    // that child's new state.
    for (const entry of branch.slice(firstEnd, lastEnd)) tools.entry(entry);
    expect(tools.takeRedraws()).toEqual([TASK]);
    publisher.redrawResult("frames", TASK);
    expect(started()).toEqual([
      ["ChronicPerch", "completed"],
      ["DefiniteSparrow", "pending"],
    ]);
    tools.entry(branch[lastEnd]);
    expect(tools.takeRedraws()).toEqual([TASK]);
    expect(tools.takeRedraws()).toEqual([]);
    publisher.redrawResult("frames", TASK);
    expect(started()).toEqual([
      ["ChronicPerch", "completed"],
      ["DefiniteSparrow", "completed"],
    ]);
    const childrenEnd = Math.max(...tools.subagents().map(({ endedAt }) => endedAt ?? 0));
    expect(childrenEnd).toBeGreaterThan(resultOf(branch, TASK).timestamp);
    expect(results(publisher.replay("s1").frames).get(TASK)).toMatchObject({
      endedAt: childrenEnd,
      status: "completed",
    });
  });

  test("a todo result's whole list is its view with what it changed in the list before it, also where the replay lacks that list, and the session's plan, each entry as its phase holds it", () => {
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
    const viewOf = (frames: readonly AgentStreamFrame[], toolCallId: string) =>
      results(frames).get(toolCallId)?.view;

    // The first update adds every entry.
    expect(viewOf(publisher.replay("s1").frames, TODO_INIT)).toEqual({
      changes: asListed(TODO_INIT).map(({ content, status }) => ({ content, to: status })),
      kind: "plan",
      plan: { entries: asListed(TODO_INIT) },
    });
    expect(asListed(TODO_INIT).map(({ status }) => status)).toEqual([
      "in_progress",
      "pending",
      "pending",
    ]);
    const next = {
      changes: [
        { content: "read a.txt", from: "in_progress", to: "completed" },
        { content: "count its letters", from: "pending", to: "in_progress" },
      ],
      kind: "plan",
      plan: { entries: asListed(TODO_NEXT) },
    } as const;
    expect(viewOf(publisher.replay("s1").frames, TODO_NEXT)).toEqual(next);
    // A replay whose ring starts after the first update reads that update's list from the
    // branch.
    const afterFirst = branch.findIndex((each) => each.message?.toolCallId === TODO_INIT) + 1;
    const later = session(branch);
    later.tools.restore(branch, afterFirst);
    later.publisher.restore(
      transcriptMessages(branch, branch.slice(afterFirst), later.publisher.keepHeardStop).messages
    );
    later.publisher.noteViewer();
    const replayed = later.publisher.replay("s1").frames;
    expect(results(replayed).has(TODO_INIT)).toBe(false);
    expect(viewOf(replayed, TODO_NEXT)).toEqual(next);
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

    // Oh My Pi's statuses past ACP's reach the list as the contract names them: blocked, with its
    // blocker's words, and abandoned (`TodoStatus`, `modes/rpc/wire/rpc-wire.generated.ts:398`
    // at the pinned release; the blocker set at `tools/todo.ts:527-528`).
    const tasks = [
      { blocker: "waits on the key", content: "deploy", status: "blocked" },
      { content: "roll back", status: "abandoned" },
    ];
    tools.ended(
      "t9",
      "todo",
      { details: { op: "update", phases: [{ name: "Ship", tasks }] } },
      false,
      9_000
    );
    expect(tools.plan().plan.entries).toEqual([
      { blocker: "waits on the key", content: "deploy", phase: "Ship", status: "blocked" },
      { content: "roll back", phase: "Ship", status: "abandoned" },
    ]);
  });

  test("a turn the session's records start leaves out a done list and each child an earlier turn ended, and one a background child's async-result starts keeps that child, live and in a restore alike, one whose live part starts past a compaction's cut inside the newest turn included", () => {
    const fixture = recorded();
    const at = Date.parse(fixture.at(-1)?.timestamp ?? "") + 1_000;
    const said = (role: string, text: string, offset: number, stopReason?: string) =>
      journal({
        content: [{ text, type: "text" }],
        role,
        timestamp: at + offset,
        ...(stopReason && { stopReason }),
      });
    const turns = [
      said("user", "Sleep in the background", 0),
      journal({ ...assistantCall("t9", "todo", "Planning", at + 1_000), stopReason: "toolUse" }),
      journal(
        toolResult("t9", "todo", at + 1_100, {
          op: "init",
          phases: [{ name: "Tasks", tasks: [{ content: "sleep", status: "completed" }] }],
        })
      ),
      journal({ ...assistantCall("k9", "task", "Delegating", at + 1_200), stopReason: "toolUse" }),
      journal(
        toolResult("k9", "task", at + 1_300, {
          async: { jobId: "Late", state: "running", type: "task" },
          progress: [{ assignment: "Sleep", id: "Late", status: "running" }],
        })
      ),
      // A steer between the run's calls joins its turn.
      said("user", "Keep going", 1_400),
      said("assistant", "Done.", 2_000, "stop"),
      // The child's end, delivered to the idle session, starts a turn of its own, and the end it
      // reports came before the record.
      {
        customType: "async-result",
        details: {
          jobs: [
            {
              agentId: "Late",
              jobId: "Late",
              settledAtMs: at + 20_000,
              status: "completed",
              type: "task",
            },
          ],
        },
        id: "late",
        startedTurn: true,
        timestamp: new Date(at + 30_000).toISOString(),
        type: "custom_message",
      },
      said("assistant", "Late slept.", 31_000, "stop"),
      said("user", "Report", 60_000),
    ];
    /** What the frames pin: the call of the list's newest update, else how many entries it has,
     *  and each child with its state. */
    interface Pins {
      readonly plan: string | number;
      readonly subagents: readonly (readonly string[])[];
    }
    const pins = (tools: OmpAgentStreamTools): Pins => ({
      plan: tools.plan().toolCallId ?? tools.plan().plan.entries.length,
      subagents: tools.subagents().map(({ id, state }) => [id, state]),
    });
    const live = restored(fixture).tools;
    expect(pins(live)).toEqual({
      plan: TODO_LAST,
      subagents: [
        ["ChronicPerch", "completed"],
        ["DefiniteSparrow", "completed"],
      ],
    });
    const expected = new Map<number, Pins>([
      [0, { plan: 0, subagents: [] }],
      [5, { plan: "t9", subagents: [["Late", "running"]] }],
      [7, { plan: 0, subagents: [["Late", "completed"]] }],
      [9, { plan: 0, subagents: [] }],
    ]);
    turns.forEach((entry, index) => {
      live.entry(entry);
      const wanted = expected.get(index);
      if (wanted === undefined) return;
      const branch = [...fixture, ...turns.slice(0, index + 1)];
      const read = session(branch).tools;
      read.restore(branch, 0);
      expect([index, pins(live), pins(read)]).toEqual([index, wanted, wanted]);
    });
    const going = journal({
      ...assistantCall("r9", "bash", "Reporting", at + 61_000),
      stopReason: "toolUse",
    });
    const compacted = [...fixture, ...turns, going];
    const cut = session(compacted).tools;
    cut.restore(compacted, compacted.length - 1);
    expect(pins(cut)).toEqual({ plan: 0, subagents: [] });
  });

  test("a turn that starts while the pinned list has an entry still open keeps the list pinned, live and in a restore alike", () => {
    const said = (role: string, text: string, timestamp: number, stopReason?: string) =>
      journal({
        content: [{ text, type: "text" }],
        role,
        timestamp,
        ...(stopReason && { stopReason }),
      });
    const records = [
      said("user", "Plan it", 1_000),
      journal({ ...assistantCall("p1", "todo", "Planning", 1_100), stopReason: "toolUse" }),
      journal(
        toolResult("p1", "todo", 1_200, {
          op: "init",
          phases: [
            {
              name: "Tasks",
              tasks: [
                { content: "Read", status: "completed" },
                { content: "Write", status: "in_progress" },
              ],
            },
          ],
        })
      ),
      said("assistant", "Started.", 1_300, "stop"),
      said("user", "Go on", 2_000),
    ];
    const { tools: live } = session([]);
    live.restore([], 0);
    for (const entry of records) live.entry(entry);
    const { tools: read } = session(records);
    read.restore(records, 0);
    expect([live.plan().toolCallId, read.plan().toolCallId]).toEqual(["p1", "p1"]);
  });

  test("a turn a batched async-result starts keeps each child it reports, and leaves out a child whose end the turn before took after the earliest of those ends", () => {
    const { tools } = session([]);
    tools.restore([], 0);
    const started = (call: string, child: string, at: number) => [
      journal({ ...assistantCall(call, "task", "Delegating", at), stopReason: "toolUse" }),
      journal(
        toolResult(call, "task", at + 50, {
          async: { jobId: child, state: "running", type: "task" },
          progress: [{ assignment: child, id: child, status: "running" }],
        })
      ),
    ];
    const delivered = (id: string, children: readonly string[], ends: number, at: number) => ({
      customType: "async-result",
      details: {
        jobs: children.map((child) => ({
          agentId: child,
          jobId: child,
          settledAtMs: ends,
          status: "completed",
          type: "task",
        })),
      },
      id,
      startedTurn: true,
      timestamp: new Date(at).toISOString(),
      type: "custom_message",
    });
    const records = [
      journal({ content: [{ text: "Go", type: "text" }], role: "user", timestamp: 1_000 }),
      ...started("k1", "X", 1_100),
      ...started("k2", "Y", 1_300),
      delivered("y", ["Y"], 1_500, 1_600),
      journal({
        content: [{ text: "Done.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
        timestamp: 1_700,
      }),
      delivered("x", ["X"], 1_450, 3_000),
    ];
    for (const entry of records) tools.entry(entry);
    expect(tools.subagents().map(({ id, state }) => [id, state])).toEqual([["X", "completed"]]);
  });

  test("a turn a batched async-result starts counts each child left out past the cap as the frame pins it: one it reports stays, and one whose end the turn before took after the earliest end it reports leaves", () => {
    const { tools } = session([]);
    tools.restore([], 0);
    const started = (call: string, children: readonly string[], at: number) => [
      journal({ ...assistantCall(call, "task", "Delegating", at), stopReason: "toolUse" }),
      journal(
        toolResult(call, "task", at + 50, {
          progress: children.map((child) => ({ assignment: child, id: child, status: "running" })),
        })
      ),
    ];
    const delivered = (id: string, child: string, ends: number, at: number) => ({
      customType: "async-result",
      details: {
        jobs: [
          { agentId: child, jobId: child, settledAtMs: ends, status: "completed", type: "task" },
        ],
      },
      id,
      startedTurn: true,
      timestamp: new Date(at).toISOString(),
      type: "custom_message",
    });
    const others = Array.from(
      { length: AGENT_STREAM_TOOL_LIMITS.subagents },
      (_, index) => `K${index}`
    );
    // While every child runs, a full list leaves out the first child heard.
    for (const entry of [
      journal({ content: [{ text: "Go", type: "text" }], role: "user", timestamp: 1_000 }),
      ...started("k64", ["K64"], 1_050),
      ...started("k1", ["X"], 1_100),
      ...started("k2", others, 1_200),
      delivered("k", "K64", 2_000, 2_000),
      journal({
        content: [{ text: "Done.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
        timestamp: 2_100,
      }),
    ]) {
      tools.entry(entry);
    }
    const counts = () => [
      tools.subagents().length,
      tools.omittedSubagents(),
      tools.runningOmittedSubagents(),
    ];
    expect(counts()).toEqual([AGENT_STREAM_TOOL_LIMITS.subagents, 2, 1]);
    tools.entry(delivered("x", "X", 1_450, 3_000));
    expect(counts()).toEqual([AGENT_STREAM_TOOL_LIMITS.subagents, 1, 0]);
  });

  test("a task call's two children are linked to it and end as the async-result and wait records say, each starting when its own session's header was written, never at its call's start", async () => {
    const branch = recorded();
    const { tools } = restored(branch);

    const [date, hostname, ...rest] = tools.subagents();
    expect(rest).toEqual([]);
    // Each end is the time its own record gives: the async-result's own stamp, and the wait
    // result's settle time; no run time dates a start or an end.
    const delivered = Date.parse(
      branch.find((each) => each.customType === "async-result")?.timestamp ?? ""
    );
    expect(date).toMatchObject({
      agent: "task",
      endedAt: delivered,
      id: "ChronicPerch",
      state: "completed",
      title: "Print the current date using bash",
      toolCallId: TASK,
    });
    expect(hostname).toMatchObject({
      agent: "task",
      endedAt: 1797583627115,
      id: "DefiniteSparrow",
      state: "completed",
      title: "Print the hostname using bash",
      toolCallId: TASK,
    });
    // Its row shows how it ended, and none of its final words.
    expect(hostname).not.toHaveProperty("outcome");
    // The parent's records give no start; each child's own file, read through the storage as a
    // worker's is, gives its header's.
    expect([date?.startedAt, hostname?.startedAt]).toEqual([undefined, undefined]);
    const header = (id: string) => {
      const file = readFileSync(path.join(FIXTURE, "session", `${id}.jsonl`), "utf8");
      return entryTime(JSON.parse(file.split("\n")[0] ?? "{}"));
    };
    const starts: (number | undefined)[] = await until("each child's own file read", () => {
      const read = tools.subagents().map(({ startedAt }) => startedAt);
      return read.every((at) => at !== undefined) ? read : undefined;
    });
    expect(starts).toEqual([header("ChronicPerch"), header("DefiniteSparrow")]);
  });

  test("a session_exit ends the turn of the newest assistant message before it, named by its ring key, and a message added to a running turn ends none", () => {
    const { tools } = session([]);
    const asked = journal({
      content: [{ text: "Build it", type: "text" }],
      role: "user",
      timestamp: 1,
    });
    const called = journal(assistantCall("x1", "bash", "Building", 2));
    const steered = journal({
      content: [{ text: "Test it too", type: "text" }],
      role: "user",
      timestamp: 3,
    });
    const exited = { customType: "session_exit", type: "custom" };
    const again = journal(assistantCall("y1", "bash", "Building again", 5));
    tools.restore([], 0);
    for (const entry of [asked, called, steered]) tools.entry(entry);
    expect(tools.takeExitedTurn()).toBeUndefined();
    tools.entry(exited);
    tools.entry(again);
    expect(tools.takeExitedTurn()).toBe(agentStreamKey(called.message) ?? "no key");
    expect(tools.takeExitedTurn()).toBeUndefined();

    tools.restore([asked, called, steered, exited, again], 0);
    expect(tools.takeExitedTurn()).toBe(agentStreamKey(called.message) ?? "no key");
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

  test("on restore a child the host lists as ended takes the job's end, one it lists nowhere reads incomplete, and one it runs reads running", () => {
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
    // The take-up ends the child it lists nowhere at its newest record, the task call's progress.
    expect(tools.subagents().map(({ endedAt, id, state }) => [id, state, endedAt])).toEqual([
      ["ChronicPerch", "completed", ended],
      ["DefiniteSparrow", "incomplete", 1797583626812],
    ]);
    tools.restore(beforeEnds, 0, [{ id: "DefiniteSparrow", status: "running" }]);
    expect(tools.subagents().map(({ id, state }) => [id, state])).toEqual([
      ["ChronicPerch", "incomplete"],
      ["DefiniteSparrow", "running"],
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
      // A reply of the run still going on, so no turn starts after the list was done.
      message: { role: "assistant", timestamp: 10_000 },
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
    expect(tools.updated(TASK, "task", progress("running"), 5_100)).toBe(true);
    const running = { activity: "Printing current date", state: "running", toolCount: 4 };
    expect(tools.subagents()).toMatchObject([running]);
    // Its row shows what it does now and how many calls it made.
    // The parent's progress says the child runs, but not since when.
    expect(tools.subagents()[0]?.startedAt).toBeUndefined();

    // The journal's copy of the call's result was taken while the child was still pending.
    tools.entry(branch.find((each) => each.message?.toolCallId === TASK));
    expect(tools.subagents()[0]).toMatchObject(running);

    expect(tools.updated(READ, "bash", { details: {} }, 5_200)).toBe(false);
    tools.updated(TASK, "task", progress("completed"), 5_900);
    expect(tools.subagents()[0]).toMatchObject({ endedAt: 5_900, state: "completed" });
  });

  test("a child's end holds against every record of it running written before the end, its live progress and the copy its call's journal took", () => {
    const { tools } = session([]);
    tools.restore([], 0);
    tools.started(TASK, "Running parallel subagents", 5_000);
    // The child's run began after its call's setup, so its run time counts from a later start
    // than its call's.
    const row = (status: string, durationMs: number) => ({
      details: { progress: [{ assignment: "Set up first", durationMs, id: "Late", status }] },
    });
    tools.updated(TASK, "task", row("running", 0), 5_100);
    tools.updated(TASK, "task", row("running", 3_000), 9_000);
    tools.updated(TASK, "task", row("completed", 3_300), 9_400);
    const copied = toolResult(TASK, "task", 5_050, row("running", 0).details);
    tools.entry(journal(copied));
    expect(tools.subagents().map(({ id, state }) => [id, state])).toEqual([["Late", "completed"]]);
    expect(tools.describer.result(copied, copied.content)?.status).toBe("completed");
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
    publisher.restore(transcriptMessages(branch, branch, publisher.keepHeardStop).messages);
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
    // The extension takes the redraws when the call ends, before the result's frame goes out.
    expect(tools.takeRedraws()).toEqual(["b1"]);
    tools.entry(journal(result));
    publisher.record("frames", result, false, undefined, "journal");
    const statuses = () => {
      const frames = publisher.replay("s1").frames;
      return [calls(frames).get("b1")?.status, results(frames).get("b1")?.status];
    };
    expect(statuses()).toEqual(["in_progress", "in_progress"]);
    expect(tools.takeRedraws()).toEqual([]);

    // Output the job streams after the call returned moves nothing.
    expect(tools.updated("b1", "bash", { details: background("running") }, 1_600)).toBe(false);
    expect(tools.updated("b1", "bash", { details: background("completed") }, 1_700)).toBe(true);
    expect(tools.takeRedraws()).toEqual(["b1"]);
    expect(statuses()).toEqual(["completed", "completed"]);
    expect(tools.takeRedraws()).toEqual([]);
  });

  // The release delivers no async-result for a job it cancelled (`async/job-manager.ts:596-598`,
  // `:609-613` at the pinned tag); a `wait` lists it (`tools/wait.ts:394`).
  test("a background job ends as its async-result says, one a wait lists cancelled reads incomplete, and so do one the process outlived and one the restored host no longer lists", () => {
    const running = toolResult("b1", "bash", 1_500, {
      async: { jobId: "bg_1", state: "running", type: "bash" },
    });
    const branch = [journal(assistantCall("b1", "bash", "Sleeping", 1_000)), journal(running)];
    const settled = (endings: readonly unknown[], jobs?: readonly OmpJob[]) => {
      const whole = [...branch, ...endings];
      const { publisher, tools } = session(whole);
      tools.restore(whole, 0, jobs);
      publisher.restore(transcriptMessages(whole, whole, publisher.keepHeardStop).messages);
      publisher.noteViewer();
      return results(publisher.replay("s1").frames).get("b1")?.status;
    };
    expect(settled([])).toBe("in_progress");
    expect(
      settled([
        {
          customType: "async-result",
          details: { jobs: [{ jobId: "bg_1", status: "failed", type: "bash" }] },
          type: "custom_message",
        },
      ])
    ).toBe("failed");
    expect(
      settled([
        journal(assistantCall("w1", "wait", "Waiting", 1_800)),
        journal(
          toolResult("w1", "wait", 2_000, {
            jobs: [
              {
                endTime: 1_900,
                id: "bg_1",
                label: "sleep 2400",
                startTime: 1_100,
                status: "cancelled",
                type: "bash",
              },
            ],
            op: "wait",
          })
        ),
      ])
    ).toBe("incomplete");
    expect(settled([{ customType: "session_exit", type: "custom" }])).toBe("incomplete");
    expect(settled([], [])).toBe("incomplete");
    expect(settled([], [{ id: "bg_1", status: "running" }])).toBe("in_progress");
    expect(settled([], [{ endTime: 2_000, id: "bg_1", status: "completed" }])).toBe("completed");
  });

  test("a take-up ends an earlier process's job at that process's newest record, not at the branch's newest, a record this process wrote since its serving began", () => {
    const running = { async: { jobId: "bg_1", state: "running", type: "bash" } };
    const said = (role: string, words: string, timestamp: number) =>
      journal({ content: [{ text: words, type: "text" }], role, timestamp });
    const branch = [
      journal(assistantCall("b1", "bash", "Sleeping", 1_000)),
      journal(toolResult("b1", "bash", 1_001, running)),
      said("assistant", "Waiting.", 1_200),
      said("user", "Resumed.", 1_600),
      said("assistant", "Here.", 1_700),
    ];
    // A file no storage holds, so no exit of the session's own file is read.
    const { publisher, tools } = session(
      branch,
      path.join(scratch(), "session.jsonl"),
      undefined,
      undefined,
      { served: () => ({ earlier: [], start: 1_500 }) }
    );
    tools.restore(branch, 0, []);
    publisher.restore(transcriptMessages(branch, branch, publisher.keepHeardStop).messages);
    publisher.noteViewer();
    expect(results(publisher.replay("s1").frames).get("b1")).toMatchObject({
      endedAt: 1_200,
      status: "incomplete",
    });
  });

  test("a child whose run exited 0 but whose merge failed reads failed, as Oh My Pi's own rule reads it, whichever record of its end comes first", () => {
    const { tools } = session([]);
    tools.restore([], 0);
    const states = () => tools.subagents().map(({ id, state }) => [id, state]);
    // Oh My Pi settles each inline child's progress row from its result: `completed` only for a
    // zero exit with no error. An aborted run is cancelled, neither completed nor failed
    // (`task/result-summary.ts:56-57` at the pinned tag).
    const progress = [
      { id: "Merged", status: "failed" },
      { id: "Broke", status: "failed" },
      { id: "Stopped", status: "aborted" },
      { id: "Done", status: "completed" },
    ];
    tools.updated(TASK, "task", { details: { progress } }, 1_500);
    tools.ended(
      TASK,
      "task",
      {
        details: {
          progress,
          results: [
            { error: "merge conflict in a.txt", exitCode: 0, id: "Merged", output: "Done." },
            { error: "exited", exitCode: 1, id: "Broke", output: "" },
            { aborted: true, exitCode: 0, id: "Stopped", output: "" },
            { exitCode: 0, id: "Done", output: "All done." },
          ],
        },
      },
      false,
      2_000
    );
    const ended = [
      ["Merged", "failed"],
      ["Broke", "failed"],
      ["Stopped", "incomplete"],
      ["Done", "completed"],
    ];
    expect(states()).toEqual(ended);

    tools.ended(
      WAIT,
      "wait",
      {
        details: {
          jobs: [
            { agentId: "Merged", id: "Merged", resultText: "Merged.", status: "completed" },
            { agentId: "Done", errorText: "Lost.", id: "Done", status: "failed" },
          ],
        },
      },
      false,
      3_000
    );
    expect(states()).toEqual(ended);
  });

  test("a task call whose own result is no error reads failed where a child it started failed", () => {
    const { tools } = session([]);
    tools.restore([], 0);
    const statusOf = (toolCallId: string, results: readonly Record<string, unknown>[]) => {
      tools.started(toolCallId, "Running subagents", 1_000);
      tools.ended(toolCallId, "task", { details: { results } }, false, 2_000);
      const result = toolResult(toolCallId, "task", 2_000, { results });
      return tools.describer.result(result, result.content)?.status;
    };
    expect(
      statusOf("t1", [
        { exitCode: 0, id: "Fine", output: "Done." },
        { error: "exited", exitCode: 1, id: "Broke", output: "" },
      ])
    ).toBe("failed");
    expect(statusOf("t2", [{ exitCode: 0, id: "Also", output: "Done." }])).toBe("completed");
  });

  test("a child's own calls on its page take their status from its own file, a backgrounded one in progress until the file records its job's end", async () => {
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
    const { publisher, tools } = session([], sessionFile, () => {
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
    tools.updated(TASK, "task", progress("running"), 1_000);
    await until("the child's file read", () => changes >= 1);
    expect(await pageCalls(publisher, "Kid")).toEqual(["in_progress"]);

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
    tools.updated(TASK, "task", progress("completed"), 2_000);
    await until("the child's file read again", () => changes >= 2);
    expect(await pageCalls(publisher, "Kid")).toEqual(["completed"]);
  });

  test("a child's file read on from its last read takes a line written in two parts whole, and an entry that starts another branch reads that branch", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "Kid.jsonl");
    mkdirSync(path.dirname(childFile));
    const line = (entry: unknown) => `${JSON.stringify(entry)}\n`;
    const call = {
      ...journal(assistantCall("k1", "bash", "Sleeping", 10)),
      id: "c1",
      parentId: null,
    };
    const backgrounded = {
      ...journal(toolResult("k1", "bash", 20, { async: { jobId: "bg_1", state: "running" } })),
      id: "c2",
      parentId: "c1",
    };
    const ended = line({
      customType: "async-result",
      details: { jobs: [{ jobId: "bg_1", status: "completed", type: "bash" }] },
      id: "c3",
      parentId: "c2",
      type: "custom_message",
    });
    writeFileSync(childFile, line(call) + line(backgrounded) + ended.slice(0, 40));
    let changes = 0;
    const { publisher, tools } = session([], sessionFile, () => {
      changes += 1;
    });
    tools.restore([], 0);
    const progress = (endMs: number) => ({
      details: {
        progress: [
          {
            assignment: "Sleep",
            id: "Kid",
            recentTools: [{ endMs, tool: "bash" }],
            status: "running",
          },
          { assignment: "Watch", id: "Sib", status: "running" },
        ],
      },
    });
    const statuses = () => pageCalls(publisher, "Kid");

    tools.updated(TASK, "task", progress(1), 1_000);
    await until("the child's file read", () => changes >= 1);
    expect(await statuses()).toEqual(["in_progress"]);

    appendFileSync(childFile, ended.slice(40));
    tools.updated(TASK, "task", progress(2), 2_000);
    await until("the rest of the line read", async () => (await statuses())[0] === "completed");

    const failed = { ...toolResult("k1", "bash", 30, {}), isError: true };
    appendFileSync(childFile, line({ ...journal(failed), id: "c4", parentId: "c1" }));
    tools.updated(TASK, "task", progress(3), 3_000);
    await until("the other branch read", async () => (await statuses())[0] === "failed");
    expect(tools.subagents().map(({ id, state }) => [id, state])).toEqual([
      ["Kid", "running"],
      ["Sib", "running"],
    ]);
    expect([tools.omittedSubagents(), tools.runningOmittedSubagents()]).toEqual([0, 0]);
  });

  test("a background call reads the same status in the session's rows as on a child's page, one whose result is an error while its job ran on included", async () => {
    const background = (jobId: string) => ({ async: { jobId, state: "running", type: "bash" } });
    const erred = { ...toolResult("k2", "bash", 30, background("bg_2")), isError: true };
    const records = [
      journal(assistantCall("k1", "bash", "Sleeping", 10)),
      journal(toolResult("k1", "bash", 20, background("bg_1"))),
      journal(assistantCall("k2", "bash", "Sleeping on", 25)),
      journal(erred),
      {
        customType: "async-result",
        details: {
          jobs: ["bg_1", "bg_2"].map((jobId) => ({ jobId, status: "completed", type: "bash" })),
        },
        id: "e40",
        timestamp: new Date(40).toISOString(),
        type: "custom_message",
      },
    ].map((entry, index, all) => ({ ...entry, parentId: all[index - 1]?.id ?? null }));
    const own = session(records);
    own.tools.restore(records, 0);
    own.publisher.restore(
      transcriptMessages(records, records, own.publisher.keepHeardStop).messages
    );
    own.publisher.noteViewer();
    const rows = results(own.publisher.replay("s1").frames);
    const inRows = ["k1", "k2"].map((id) => rows.get(id)?.status);
    expect(inRows).toEqual(["completed", "completed"]);

    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "Kid.jsonl");
    mkdirSync(path.dirname(childFile));
    writeFileSync(childFile, records.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
    let changes = 0;
    const { publisher, tools } = session([], sessionFile, () => {
      changes += 1;
    });
    tools.restore([], 0);
    publisher.noteViewer();
    tools.updated(
      TASK,
      "task",
      { details: { progress: [{ assignment: "Sleep", id: "Kid", status: "running" }] } },
      1_000
    );
    await until("the child's file read", () => changes >= 1);
    const cursor = publisher.mintCursor(JSON.stringify(["c", "Kid"]));
    if (cursor === undefined) throw new Error("no cursor for the child's page");
    const page = (await publisher.answerHistory("s1", cursor)) as AgentStreamHistoryPage;
    expect(["k1", "k2"].map((id) => results(page.frames).get(id)?.status)).toEqual(inRows);
  });

  test("a task call in a child's own file is in progress on the child's page until each of its background children ends", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "Kid.jsonl");
    mkdirSync(path.dirname(childFile));
    const settled = (id: string, timestamp: number) => ({
      customType: "async-result",
      details: { jobs: [{ agentId: id, jobId: id, status: "completed", type: "task" }] },
      id: `e${timestamp}`,
      timestamp: new Date(timestamp).toISOString(),
      type: "custom_message",
    });
    const records = [
      journal(assistantCall("n1", "task", "Running two subagents", 10)),
      journal(
        toolResult("n1", "task", 20, {
          async: { jobId: "GrandA", state: "running", type: "task" },
          progress: ["GrandA", "GrandB"].map((id) => ({ assignment: id, id, status: "pending" })),
          results: [],
        })
      ),
      settled("GrandA", 30),
      settled("GrandB", 40),
    ].map((entry, index, all) => ({ ...entry, parentId: all[index - 1]?.id ?? null }));
    const lines = (entries: readonly unknown[]) =>
      entries.map((entry) => `${JSON.stringify(entry)}\n`).join("");
    writeFileSync(childFile, lines(records.slice(0, 3)));
    let changes = 0;
    const { publisher, tools } = session([], sessionFile, () => {
      changes += 1;
    });
    tools.restore([], 0);
    publisher.noteViewer();
    const progress = (endMs: number, at: number) =>
      tools.updated(
        TASK,
        "task",
        {
          details: {
            progress: [
              {
                assignment: "Delegate",
                id: "Kid",
                recentTools: [{ endMs, tool: "task" }],
                status: "running",
              },
            ],
          },
        },
        at
      );
    const statuses = async () => {
      const cursor = publisher.mintCursor(JSON.stringify(["c", "Kid"]));
      if (cursor === undefined) throw new Error("no cursor for the child's page");
      const page = (await publisher.answerHistory("s1", cursor)) as AgentStreamHistoryPage;
      const result = results(page.frames).get("n1");
      return { page: result?.status, pageEnd: result?.endedAt };
    };

    progress(1, 1_000);
    await until("the child's file read", () => changes >= 1);
    expect(await statuses()).toEqual({ page: "in_progress", pageEnd: undefined });

    appendFileSync(childFile, lines(records.slice(3)));
    progress(2, 2_000);
    await until("the child's file read again", () => changes >= 2);
    // The task call ends at the end of the last of its children, not at its own result's.
    expect(await statuses()).toEqual({ page: "completed", pageEnd: 40 });
  });

  test("a call whose child ended before its result reads incomplete on the child's page, and in progress while the child runs", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "Kid.jsonl");
    mkdirSync(path.dirname(childFile));
    const started = new Date(11).toISOString();
    const records = [
      journal(assistantCall("k1", "bash", "Building", 10)),
      {
        customType: "tool_execution_start",
        data: { startedAt: started, toolCallId: "k1", toolName: "bash" },
        id: "e11",
        timestamp: started,
        type: "custom",
      },
    ].map((entry, index, all) => ({ ...entry, parentId: all[index - 1]?.id ?? null }));
    writeFileSync(childFile, records.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
    let changes = 0;
    const { publisher, tools } = session([], sessionFile, () => {
      changes += 1;
    });
    tools.restore([], 0);
    publisher.noteViewer();
    tools.updated(
      TASK,
      "task",
      { details: { progress: [{ assignment: "Build", id: "Kid", status: "running" }] } },
      1_000
    );
    await until("the child's file read", () => changes >= 1);
    expect(await pageCalls(publisher, "Kid")).toEqual(["in_progress"]);

    tools.entry({ customType: "session_exit", type: "custom" });
    expect(tools.subagents()[0]?.state).toBe("incomplete");
    expect(await pageCalls(publisher, "Kid")).toEqual(["incomplete"]);
  });

  test("a child's own task call's child is listed under that call while it runs and once it ended, its page read from its file in the child's directory", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "BadCaterpillar.jsonl");
    const grandchildFile = path.join(root, "session", "BadCaterpillar", `${GRANDCHILD}.jsonl`);
    mkdirSync(path.dirname(grandchildFile), { recursive: true });
    const entries = (file: string) =>
      readFileSync(path.join(NESTED, file), "utf8")
        .split("\n")
        .filter((line) => line !== "");
    const sessionEntries = entries("session.jsonl").map((line) => JSON.parse(line) as unknown);
    const childLines = entries("session/BadCaterpillar.jsonl");
    writeFileSync(
      grandchildFile,
      readFileSync(path.join(NESTED, "session", "BadCaterpillar", `${GRANDCHILD}.jsonl`))
    );
    const branch = sessionEntries.slice(0, 5);
    const { publisher, tools } = session(branch, sessionFile);
    tools.restore(branch, 0);
    publisher.noteViewer();
    writeFileSync(childFile, `${childLines.slice(0, 7).join("\n")}\n`);
    const grandchild = () => tools.subagents().find(({ id }) => id === GRANDCHILD);
    await until("the grandchild running", () => grandchild()?.state === "running");
    expect(grandchild()).toMatchObject({ toolCallId: CHILD_TASK });

    writeFileSync(childFile, `${childLines.join("\n")}\n`);
    await until("the grandchild ended", () => grandchild()?.state === "completed");
    // Its own last reply's end, as its `agent_end` dates it live, not the settle time its job's
    // record gives 70 ms later.
    expect(grandchild()).toMatchObject({ endedAt: 1797718883806, toolCallId: CHILD_TASK });

    const page = async (id: string) => {
      const cursor = publisher.mintCursor(JSON.stringify(["c", id]));
      if (cursor === undefined) throw new Error(`no cursor for ${id}'s page`);
      return ((await publisher.answerHistory("s1", cursor)) as AgentStreamHistoryPage).frames;
    };
    const childPage = await page("BadCaterpillar");
    expect(calls(childPage).has(CHILD_TASK)).toBe(true);
    // Each child the child's task call names is one the session lists under that call, so the
    // call leaves none out.
    const view = results(childPage).get(CHILD_TASK)?.view;
    const under = tools
      .subagents()
      .filter(({ toolCallId }) => toolCallId === CHILD_TASK)
      .map(({ id }) => id);
    expect(view?.kind === "subagent" ? view.children : []).toEqual([GRANDCHILD]);
    expect(under).toEqual([GRANDCHILD]);
    expect(grandchild()?.transcript).toBeDefined();
    expect(JSON.stringify(await page(GRANDCHILD))).toContain(
      "Run `sleep 90`, then reply only gc-done"
    );
  });

  // The work remembers a forgotten child's state among its jobs, within one bound, so a later
  // run of jobs lets go of that state before the row the child's call keeps of it goes.
  test("a grandchild forgotten past the cap keeps its page in the child's directory once the work let go of its state", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const grandchildFile = path.join(root, "session", "BadCaterpillar", `${GRANDCHILD}.jsonl`);
    mkdirSync(path.dirname(grandchildFile), { recursive: true });
    const lines = (file: string) => readFileSync(path.join(NESTED, file), "utf8");
    writeFileSync(grandchildFile, lines(`session/BadCaterpillar/${GRANDCHILD}.jsonl`));
    writeFileSync(
      path.join(root, "session", "BadCaterpillar.jsonl"),
      lines("session/BadCaterpillar.jsonl")
    );
    const branch = lines("session.jsonl")
      .split("\n")
      .filter((line) => line !== "")
      .slice(0, 5)
      .map((line) => JSON.parse(line) as unknown);
    const { publisher, tools } = session(branch, sessionFile);
    tools.restore(branch, 0);
    publisher.noteViewer();
    const grandchild = () => tools.subagents().find(({ id }) => id === GRANDCHILD);
    await until("the grandchild ended", () => grandchild()?.state === "completed");
    const others = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.subagents }, (_, index) => ({
      assignment: `Task ${index}`,
      id: `Other${index}`,
      status: "completed",
    }));
    tools.updated("other", "task", { details: { progress: others } }, 5_000);
    const forgotten = grandchild() === undefined;
    for (let index = 0; index <= 4_100; index += 1) {
      const details = { async: { jobId: `bg_${index}`, state: "completed" } };
      tools.ended(`b${index}`, "bash", { details }, false, 6_000 + index);
    }
    const cursor = publisher.mintCursor(JSON.stringify(["c", GRANDCHILD]));
    if (cursor === undefined) throw new Error("no cursor for the grandchild's page");
    const page = await publisher.answerHistory("s1", cursor);
    expect([
      forgotten,
      JSON.stringify(page).includes("Run `sleep 90`, then reply only gc-done"),
    ]).toEqual([true, true]);
  });

  const BOUNDARIES: readonly (readonly [
    string,
    {
      readonly jobs?: readonly OmpJob[];
      readonly exit?: boolean;
      /** Whether the session's records hold the child's end. */
      readonly ended?: boolean;
      /** Whether the process taking the session up saw the child start. */
      readonly owned?: boolean;
    },
    "incomplete" | "in_progress",
  ])[] = [
    ["the session's process end", { exit: true }, "incomplete"],
    ["a take-up whose list leaves the child out", { jobs: [] }, "incomplete"],
    [
      "a take-up whose list holds the child",
      {
        jobs: [{ agentId: "BadCaterpillar", id: "BadCaterpillar", status: "running" }],
      },
      "in_progress",
    ],
    ["the child's recorded end, read at a take-up", { ended: true, jobs: [] }, "incomplete"],
    [
      "a take-up in the child's own process whose list has it cancelled, with no end time yet",
      {
        jobs: [{ agentId: "BadCaterpillar", id: "BadCaterpillar", status: "cancelled" }],
        owned: true,
      },
      "incomplete",
    ],
  ];

  test.each(BOUNDARIES)(
    "%s gives a child's own subagent, read after it, and its call on the child's page the child's end",
    async (_name, boundary, status) => {
      const root = scratch();
      const sessionFile = path.join(root, "session.jsonl");
      const childFile = path.join(root, "session", "BadCaterpillar.jsonl");
      mkdirSync(path.dirname(childFile), { recursive: true });
      const entries = (file: string) =>
        readFileSync(path.join(NESTED, file), "utf8").trim().split("\n");
      const branch = entries("session.jsonl")
        .slice(0, boundary.ended === true ? undefined : 5)
        .map((line) => JSON.parse(line));
      const { publisher, tools } = session(
        branch,
        sessionFile,
        () => undefined,
        boundary.owned === true ? () => true : undefined
      );
      tools.restore(branch, 0, boundary.jobs);
      if (boundary.exit === true) {
        tools.entry({
          customType: "session_exit",
          timestamp: new Date(1797718900000).toISOString(),
          type: "custom",
        });
      }
      writeFileSync(
        childFile,
        `${entries("session/BadCaterpillar.jsonl").slice(0, 7).join("\n")}\n`
      );
      publisher.noteViewer();
      const page = await tools.answer(JSON.stringify(["c", "BadCaterpillar"]), {
        branch: () => branch,
        page: (messages, earlier, ended) =>
          publisher.adapterPage("s1", messages, earlier, ended).page,
      });
      expect({
        grandchild: tools.subagents().find(({ id }) => id === GRANDCHILD)?.state,
        page: results(page?.frames ?? []).get(CHILD_TASK)?.status,
      }).toEqual({
        grandchild: status === "incomplete" ? "incomplete" : "running",
        page: status,
      });
    }
  );

  /** A session whose `task` call `TASK` runs each child of `ids`, each child's own file beside
   *  the session's (`fileOf`), and the subagents and watched files its tools give. */
  function delegating(ids: readonly string[]) {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const fileOf = (...scope: string[]) => `${path.join(root, "session", ...scope)}.jsonl`;
    mkdirSync(path.join(root, "session", ids[0] ?? ""), { recursive: true });
    const pair = session([], sessionFile);
    pair.tools.restore([], 0);
    const run = () =>
      pair.tools.updated(
        TASK,
        "task",
        { details: { progress: ids.map((id) => ({ assignment: id, id, status: "running" })) } },
        1_000
      );
    const states = () => pair.tools.subagents().map(({ id, state }) => [id, state]);
    return { ...pair, fileOf, run, states };
  }

  /** A child's own `task` call `toolCallId` at `at` that started the child `id` in the
   *  background, in the state `status`. */
  function delegated(toolCallId: string, id: string, at: number, status = "running") {
    return [
      journal(assistantCall(toolCallId, "task", "Delegating", at)),
      journal(
        toolResult(toolCallId, "task", at + 100, {
          async: { jobId: id, state: "running", type: "task" },
          progress: [{ assignment: id, id, status }],
        })
      ),
    ];
  }

  /** A child's own `bash` call `toolCallId` at `at` whose command went to the background as the
   *  job `job`. */
  function backgrounded(toolCallId: string, job: string, at: number) {
    return [
      journal(assistantCall(toolCallId, "bash", "Sleeping", at)),
      journal(
        toolResult(toolCallId, "bash", at + 100, {
          async: { jobId: job, state: "running", type: "bash" },
        })
      ),
    ];
  }

  test("a child's end ends the work its own records started, its background task child and its background job, and no sibling's", async () => {
    const { fileOf, publisher, run, states, tools, watched } = delegating(["C", "S"]);
    writeFileSync(
      fileOf("C"),
      fileLines([...delegated("n1", "G", 1_100), ...backgrounded("b1", "bg_c", 1_300)])
    );
    writeFileSync(fileOf("S"), fileLines(backgrounded("b2", "bg_s", 1_100)));
    run();
    await until("the grandchild's watch", () => watched.has(fileOf("C", "G")));
    const pages = async () => [await pageCalls(publisher, "C"), await pageCalls(publisher, "S")];
    expect(await pages()).toEqual([["in_progress", "in_progress"], ["in_progress"]]);

    tools.ended(
      TASK,
      "task",
      { details: { results: [{ exitCode: 0, id: "C", output: "Done." }] } },
      false,
      2_000
    );
    expect(states()).toEqual([
      ["C", "completed"],
      ["S", "running"],
      ["G", "incomplete"],
    ]);
    expect(await pages()).toEqual([["incomplete", "incomplete"], ["in_progress"]]);
    expect([...watched]).toEqual([fileOf("S")]);
  });

  test("a later run of a child Oh My Pi kept alive runs it again, and what that run started runs on past its end until the child's process ends", async () => {
    const { fileOf, run, states, tools, watched } = delegating(["C"]);
    const first = delegated("n1", "G", 1_100);
    writeFileSync(fileOf("C"), fileLines(first));
    run();
    await until("the grandchild's file watched", () => watched.has(fileOf("C", "G")));
    tools.ended(
      TASK,
      "task",
      { details: { results: [{ exitCode: 0, id: "C", output: "Done." }] } },
      false,
      2_000
    );
    expect(states()).toEqual([
      ["C", "completed"],
      ["G", "incomplete"],
    ]);

    const later = delegated("n2", "G2", 2_600);
    appendFileSync(fileOf("C"), fileLines(later, first.at(-1)?.id));
    const job = (status: string, more: Record<string, unknown>) => ({
      details: { jobs: [{ agentId: "C", id: "C", status, type: "task", ...more }] },
    });
    tools.ended("w1", "wait", job("running", { durationMs: 500 }), false, 3_000);
    await until("the later run's child watched", () => watched.has(fileOf("C", "G2")));
    expect(states()).toEqual([
      ["C", "running"],
      ["G", "incomplete"],
      ["G2", "running"],
    ]);

    tools.ended(
      "w2",
      "wait",
      job("completed", { durationMs: 1_400, settledAtMs: 3_900 }),
      false,
      4_000
    );
    expect(states()).toEqual([
      ["C", "completed"],
      ["G", "incomplete"],
      ["G2", "running"],
    ]);
    expect(watched.has(fileOf("C"))).toBe(true);

    const exit = {
      customType: "session_exit",
      id: "x1",
      timestamp: new Date(5_000).toISOString(),
      type: "custom",
    };
    appendFileSync(fileOf("C"), fileLines([exit], later.at(-1)?.id));
    await until("the child's process end read", () => states().at(-1)?.[1] === "incomplete");
    expect([...watched]).toEqual([]);
  });

  test("a take-up in this process leaves a call whose job does not exist yet running, and its background result gives its state", () => {
    const branch = [
      journal(assistantCall("b1", "bash", "Building", 1_000)),
      startEntry("b1", "bash", 1_000),
    ];
    const { tools } = session(
      branch,
      "",
      () => undefined,
      () => true
    );
    tools.restore(branch, 0, []);
    const status = () => {
      const result = toolResult("b1", "bash", 70_000, {
        async: { jobId: "bg_1", state: "running", type: "bash" },
      });
      return tools.describer.result(result, result.content)?.status;
    };
    tools.ended(
      "b1",
      "bash",
      { details: { async: { jobId: "bg_1", state: "running", type: "bash" } } },
      false,
      70_000
    );
    expect(status()).toBe("in_progress");
    tools.entry({
      customType: "async-result",
      details: { jobs: [{ jobId: "bg_1", status: "completed", type: "bash" }] },
      timestamp: new Date(80_000).toISOString(),
      type: "custom_message",
    });
    expect(status()).toBe("completed");
  });

  test("a take-up in this process leaves running an inline child its list does not name", () => {
    const branch = [
      journal(assistantCall("t1", "task", "Delegating", 1_000)),
      startEntry("t1", "task", 1_000),
    ];
    const { tools } = session(
      branch,
      "",
      () => undefined,
      () => true
    );
    tools.restore(branch, 0, []);
    tools.updated(
      "t1",
      "task",
      { details: { progress: [{ assignment: "Kid", id: "Kid", status: "running" }] } },
      2_000
    );
    expect(tools.subagents().map(({ id, state }) => [id, state])).toEqual([["Kid", "running"]]);
  });

  // The release reserves a child's name ignoring its letter case and keeps the request's case in
  // the name it gives (`task/output-manager.ts:123-145` at the pinned tag): with `Kid` running, a
  // request for `kid` is written as `kid-2`.
  test("an open task call's child is found at the name the release gave it past a child of another letter case", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    mkdirSync(path.join(root, "session"));
    const header = (id: string) =>
      `${JSON.stringify({ id, timestamp: new Date(1_500).toISOString(), type: "session" })}\n`;
    for (const id of ["kid-2", "Other"]) {
      writeFileSync(path.join(root, "session", `${id}.jsonl`), header(id));
    }
    const requested = {
      content: [
        {
          arguments: { tasks: ["kid", "Other"] },
          id: "n2",
          intent: "Delegating",
          name: "task",
          type: "toolCall",
        },
      ],
      role: "assistant",
      timestamp: 2_000,
    };
    const branch = [
      journal(assistantCall("k1", "task", "Delegating", 1_000)),
      journal(
        toolResult("k1", "task", 1_100, {
          async: { jobId: "Kid", state: "running", type: "task" },
          progress: [{ assignment: "Sleep", id: "Kid", status: "running" }],
        })
      ),
      journal(requested),
    ];
    const { tools } = session(branch, sessionFile);
    tools.restore(branch, 0);
    // `Other` is looked for after `kid`, so once it is kept the look for `kid` has ended.
    await until("the requested children looked for", () =>
      tools.subagents().some(({ id }) => id === "Other")
    );
    expect(tools.subagents().map(({ id, toolCallId }) => [id, toolCallId])).toEqual([
      ["Kid", "k1"],
      ["kid-2", "n2"],
      ["Other", "n2"],
    ]);
  });

  // The release reserves every name its folder holds, a result's markdown or a session, in any
  // letter case (`task/output-manager.ts:102-131` at the pinned tag), the files of children the
  // records read never named among them.
  test("an open task call's child is found past a name a file the records never named took in another letter case, a child's session or a result's markdown", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    mkdirSync(path.join(root, "session"));
    const header = (id: string) =>
      `${JSON.stringify({ id, timestamp: new Date(1_500).toISOString(), type: "session" })}\n`;
    for (const id of ["Kid", "kid-2", "other-2", "Last"]) {
      writeFileSync(path.join(root, "session", `${id}.jsonl`), header(id));
    }
    writeFileSync(path.join(root, "session", "Other.md"), "done\n");
    const requested = {
      content: [
        {
          arguments: { tasks: ["kid", "other", "Last"] },
          id: "n2",
          intent: "Delegating",
          name: "task",
          type: "toolCall",
        },
      ],
      role: "assistant",
      timestamp: 2_000,
    };
    const branch = [journal(requested)];
    const { tools } = session(branch, sessionFile);
    tools.restore(branch, 0);
    // `Last` is looked for after the others, so once it is kept their looks have ended.
    await until("the requested children looked for", () =>
      tools.subagents().some(({ id }) => id === "Last")
    );
    expect(tools.subagents().map(({ id }) => id)).toEqual(["kid-2", "other-2", "Last"]);
  });

  // The release keeps of a requested name only `A-Za-z0-9_-`, trimmed and cut at 48
  // (`sanitizeAgentId`, `task/name-generator.ts:1573-1579` at the pinned tag).
  test("an open task call's child is found at the id the release makes of the name it requests, other characters dropped and cut at 48", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    mkdirSync(path.join(root, "session"));
    const long = `${"a".repeat(40)} ${"b".repeat(20)}`;
    const ids = ["Readthe-notes_2", `${"a".repeat(40)}${"b".repeat(8)}`];
    for (const id of ids) {
      writeFileSync(
        path.join(root, "session", `${id}.jsonl`),
        `${JSON.stringify({ id, timestamp: new Date(1_500).toISOString(), type: "session" })}\n`
      );
    }
    const requested = {
      content: [
        {
          arguments: { tasks: [{ name: " Read the-notes_#2! " }, { name: long }] },
          id: "n2",
          intent: "Delegating",
          name: "task",
          type: "toolCall",
        },
      ],
      role: "assistant",
      timestamp: 2_000,
    };
    const branch = [journal(requested)];
    const { tools } = session(branch, sessionFile);
    tools.restore(branch, 0);
    await until("the requested children found", () => tools.subagents().length === 2);
    expect(tools.subagents().map(({ id }) => id)).toEqual(ids);
  });

  /** A look for the children an open `task` call requests beside the file of `scope`, the
   *  session's own `<root>/session.jsonl` where none, through `storage`: each call looks for
   *  `names` and gives the children the work then holds, once the look listed the folder. */
  const requestedLook = (
    root: string,
    storage: HostSessionStorage,
    scope: readonly string[] = []
  ) => {
    const work = new AgentWork<ChildTimes>({ turnStartedAt: () => undefined });
    let listings = 0;
    const counted: HostSessionStorage = {
      ...storage,
      listFilesSync: (dir, pattern) => {
        listings += 1;
        return storage.listFilesSync(dir, pattern);
      },
    };
    const requested = new RequestedChildren(work, {
      found: () => undefined,
      generation: () => 0,
      looking: () => () => undefined,
      storage: () => counted,
    });
    const parentFile = path.join(
      root,
      ...(scope.length === 0 ? ["session"] : ["session", ...scope])
    );
    return async (names: readonly string[]) => {
      const before = listings;
      requested.claim(
        scope,
        `${parentFile}.jsonl`,
        { make: (_id, _record, since) => ({ since }) },
        [{ at: 2_000, names, toolCallId: "n2" }]
      );
      await until("the folder listed", () => listings > before);
      return work.children().map(({ id }) => id);
    };
  };
  const childHeader = (id: string) =>
    `${JSON.stringify({ id, timestamp: new Date(1_500).toISOString(), type: "session" })}\n`;

  // File storage's listing rethrows a fault other than a missing folder
  // (`session/session-storage.ts:2166-2178` at the pinned tag), and the release ends its process at
  // an unhandled rejection (`utils/src/postmortem.ts:861-873`).
  test("a look for an open task call's children whose folder listing fails finds none, and the next look finds the child", async () => {
    const root = scratch();
    mkdirSync(path.join(root, "session"));
    writeFileSync(path.join(root, "session", "Kid.jsonl"), childHeader("Kid"));
    let failed = false;
    const look = requestedLook(root, {
      ...fileSessionStorage,
      listFilesSync: (dir, pattern) => {
        if (failed) return fileSessionStorage.listFilesSync(dir, pattern);
        failed = true;
        throw Object.assign(new Error("EIO: i/o error, scandir"), { code: "EIO" });
      },
    });
    expect([await look(["Kid"]), await look(["Kid"])]).toEqual([[], ["Kid"]]);
  });

  // The release reserves its advisor's transcript name for every subagent id, a child's own
  // child's included (`task/output-manager.ts:65-68` at the pinned tag), so a request of that name
  // is written at `-2`.
  test("an open task call's child requested under the advisor's transcript name is found at the name after it, at any depth", async () => {
    const root = scratch();
    mkdirSync(path.join(root, "session", "Kid"), { recursive: true });
    for (const id of ["__advisor", "__advisor-2", "Kid/Kid.__advisor-2"]) {
      writeFileSync(path.join(root, "session", `${id}.jsonl`), childHeader(path.basename(id)));
    }
    const own = await requestedLook(root, fileSessionStorage)(["__advisor"]);
    const nested = await requestedLook(root, fileSessionStorage, ["Kid"])(["__advisor"]);
    expect([own, nested]).toEqual([["__advisor-2"], ["Kid.__advisor-2"]]);
  });

  test("a child its parent's records name only as pending runs in the subagents frame from its own file's first record, at that record's time", async () => {
    const { fileOf, run, tools, watched } = delegating(["C"]);
    mkdirSync(path.join(path.dirname(fileOf("C")), "C"), { recursive: true });
    const header = { id: "h", timestamp: new Date(1_500).toISOString(), type: "session" };
    writeFileSync(
      fileOf("C", "G"),
      `${JSON.stringify(header)}\n${fileLines([journal(assistantCall("g1", "bash", "Sleeping", 1_600))])}`
    );
    writeFileSync(fileOf("C"), fileLines(delegated("n1", "G", 1_100, "pending")));
    run();
    await until(
      "the grandchild's own file read",
      () => tools.subagents().find(({ id }) => id === "G")?.startedAt !== undefined
    );
    // It runs from that record, names its page, and its file is watched while it runs.
    expect([
      tools.subagents().find(({ id }) => id === "G"),
      watched.has(fileOf("C", "G")),
    ]).toMatchObject([
      {
        startedAt: 1_500,
        state: "running",
        toolCallId: "n1",
        transcript: expect.any(String),
      },
      true,
    ]);
  });

  test("a child whose end is dated before its own file's first record keeps that end, the record's own time, when the file is read", async () => {
    const { fileOf, publisher, run, tools } = delegating(["C"]);
    mkdirSync(path.join(path.dirname(fileOf("C")), "C"), { recursive: true });
    const header = { id: "h", timestamp: new Date(1_500).toISOString(), type: "session" };
    writeFileSync(fileOf("C", "G"), `${JSON.stringify(header)}\n`);
    const started = delegated("n1", "G", 1_100, "pending");
    const settled = {
      customType: "async-result",
      details: {
        jobs: [{ agentId: "G", durationMs: 50, id: "G", status: "completed", type: "task" }],
      },
      id: "a1",
      timestamp: new Date(1_400).toISOString(),
      type: "custom_message",
    };
    writeFileSync(fileOf("C"), fileLines([...started, settled]));
    run();
    const grandchild = () => tools.subagents().find(({ id }) => id === "G");
    await until("the parent's own file read", () => grandchild() !== undefined);
    publisher.noteViewer();
    const cursor = publisher.mintCursor(JSON.stringify(["c", "G"]));
    if (cursor === undefined) throw new Error("no cursor for the grandchild's page");
    await publisher.answerHistory("s1", cursor);
    expect(grandchild()).toMatchObject({ endedAt: 1_400, state: "completed" });
  });

  test("a child's own session_exit ends the work its file records and no other", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "Kid.jsonl");
    mkdirSync(path.dirname(childFile));
    const { tools } = session([], sessionFile);
    tools.restore([], 0);
    tools.updated(
      TASK,
      "task",
      {
        details: {
          progress: ["Kid", "Sib"].map((id) => ({ assignment: id, id, status: "running" })),
        },
      },
      1_000
    );
    const records = [
      journal(assistantCall("n1", "task", "Delegating", 10)),
      journal(
        toolResult("n1", "task", 20, {
          progress: [{ assignment: "G", id: "G", status: "running" }],
        })
      ),
      {
        customType: "session_exit",
        id: "x1",
        timestamp: new Date(30).toISOString(),
        type: "custom",
      },
    ].map((entry, index, all) => ({ ...entry, parentId: all[index - 1]?.id ?? null }));
    writeFileSync(childFile, records.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
    await until("the child's own subagent read", () =>
      tools.subagents().some(({ id }) => id === "G")
    );
    expect(tools.subagents().map(({ id, state }) => [id, state])).toEqual([
      ["Kid", "running"],
      ["Sib", "running"],
      ["G", "incomplete"],
    ]);
  });

  /** A session whose earlier process started the background child `J` at 1_000 and exited at
   *  2_500, after a later process took the session up at 2_000, so the release keeps that exit off
   *  the branch; the later process exited at 3_000 on it. Its branch, and every entry of its file
   *  in the file's order, which `sessionFile` holds. */
  function exitedApart(sessionFile: string) {
    const exit = (id: string, at: number) => ({
      customType: "session_exit",
      id,
      timestamp: new Date(at).toISOString(),
      type: "custom",
    });
    const called = journal(assistantCall("t1", "task", "Delegating", 1_000));
    const started = journal(
      toolResult("t1", "task", 1_100, {
        async: { jobId: "J", state: "running", type: "task" },
        progress: [{ assignment: "J", id: "J", status: "running" }],
      })
    );
    const later = journal({
      content: [{ text: "Taking over", type: "text" }],
      role: "assistant",
      timestamp: 2_000,
    });
    const branch = [
      { ...called, parentId: null },
      { ...started, parentId: called.id },
      { ...later, parentId: started.id },
      { ...exit("x2", 3_000), parentId: later.id },
    ];
    const entries = [...branch.slice(0, 3), { ...exit("x1", 2_500), parentId: started.id }];
    entries.push(...branch.slice(3));
    writeFileSync(sessionFile, entries.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
    return { branch, entries };
  }

  /** Each subagent `tools` lists, with its state and end. */
  function ends(tools: OmpAgentStreamTools) {
    return tools.subagents().map(({ endedAt, id, state }) => ({ endedAt, id, state }));
  }

  test("a restore ends an earlier process's work at the exit that process left off the branch before anything is drawn, though a later process's exit on the branch is read first", () => {
    const sessionFile = path.join(scratch(), "session.jsonl");
    const { branch, entries } = exitedApart(sessionFile);
    const { tools } = session(branch, sessionFile);
    tools.restore(branch, 0, [], entries);
    expect(ends(tools)).toEqual([{ endedAt: 2_500, id: "J", state: "incomplete" }]);
  });

  test("a restore reads the session's stored transcript for an exit an earlier process left off the branch that the host's copy does not hold, and ends that process's work at it", async () => {
    const sessionFile = path.join(scratch(), "session.jsonl");
    const { branch } = exitedApart(sessionFile);
    const { tools } = session(branch, sessionFile);
    tools.restore(branch, 0, [], branch);
    const read = ends(tools);
    await until("the stored exit read", () => ends(tools)[0]?.endedAt === 2_500);
    expect([read, ends(tools)]).toEqual([
      [{ endedAt: 3_000, id: "J", state: "incomplete" }],
      [{ endedAt: 2_500, id: "J", state: "incomplete" }],
    ]);
  });

  test("a move back to a session whose records were kept ends an earlier process's work at the exit that process left off the branch, after the records the move gained and before the take-up", () => {
    const sessionFile = path.join(scratch(), "session.jsonl");
    const { branch, entries } = exitedApart(sessionFile);
    const { tools } = session(branch, sessionFile);
    tools.restore([], 0);
    tools.moveBack(branch, entries, branch, []);
    expect(ends(tools)).toEqual([{ endedAt: 2_500, id: "J", state: "incomplete" }]);
  });

  test("a move back to a session another process served reads a child's run that left no record of its end as one run with that process's later wake of it, from the first run's start", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "C.jsonl");
    mkdirSync(path.dirname(childFile));
    const { tools } = session([], sessionFile);
    tools.restore([], 0);
    const header = { id: "h", timestamp: new Date(1_200).toISOString(), type: "session" };
    const said = (role: string, text: string, timestamp: number) =>
      journal({ content: [{ text, type: "text" }], role, timestamp });
    const own = [
      said("user", "Task C", 1_200),
      said("user", "Again", 3_000),
      journal({ ...said("assistant", "Done.", 3_500).message, stopReason: "stop" }),
    ];
    writeFileSync(childFile, `${JSON.stringify(header)}\n${fileLines(own)}`);
    const gained = [
      journal(assistantCall("t1", "task", "Delegating", 1_000)),
      journal(
        toolResult("t1", "task", 1_100, {
          async: { jobId: "C", state: "running", type: "task" },
          progress: [{ assignment: "C", id: "C", status: "running" }],
        })
      ),
      {
        customType: "async-result",
        details: {
          jobs: [
            { agentId: "C", jobId: "C", settledAtMs: 3_500, status: "completed", type: "task" },
          ],
        },
        id: "c-done",
        timestamp: new Date(3_600).toISOString(),
        type: "custom_message",
      },
    ];
    tools.moveBack(gained, gained, gained, []);
    const child = () => tools.subagents().find(({ id }) => id === "C");
    await until("the child's own file read", () => child()?.startedAt === 1_200);
    expect(child()).toMatchObject({ endedAt: 3_500, startedAt: 1_200, state: "completed" });
  });

  test("the session lists a child's own children among its own in the order the one work first heard of each, and counts those past the cap across levels", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "A.jsonl");
    mkdirSync(path.dirname(childFile));
    const { tools } = session([], sessionFile);
    tools.restore([], 0);
    const progress = (id: string) => ({
      details: { progress: [{ assignment: id, id, status: "running" }] },
    });
    tools.updated("tA", "task", progress("A"), 1_000);
    // A's own task call starts its children before A's own start as the session records it.
    const nested = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.subagents }, (_, index) => ({
      assignment: `G${index}`,
      id: `G${index}`,
      status: index === 0 ? "running" : "completed",
    }));
    const records = [
      journal(assistantCall("n1", "task", "Delegating", 500)),
      journal(toolResult("n1", "task", 600, { progress: nested })),
    ].map((entry, index, all) => ({ ...entry, parentId: all[index - 1]?.id ?? null }));
    writeFileSync(childFile, records.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
    await until("A's own children read", () => tools.subagents().some(({ id }) => id === "G0"));
    tools.updated("tB", "task", progress("B"), 2_000);
    const ids = tools.subagents().map(({ id }) => id);
    expect(ids).toEqual(["A", "G0", ...nested.slice(3).map(({ id }) => id), "B"]);
    expect([tools.omittedSubagents(), tools.runningOmittedSubagents()]).toEqual([2, 0]);
  });

  test("a child's own file is watched only while the one work keeps that child running, and no longer once the reader restores or stops", async () => {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const fileOf = (id: string) => path.join(root, "session", `${id}.jsonl`);
    mkdirSync(path.join(root, "session"));
    const { tools, watched } = session([], sessionFile);
    tools.restore([], 0);
    const progress = (id: string, status: string) => ({
      details: { progress: [{ assignment: id, id, status }] },
    });

    tools.updated("t1", "task", progress("Kid", "running"), 1_000);
    expect([...watched]).toEqual([fileOf("Kid")]);
    const grandchild = path.join(root, "session", "Kid", "G.jsonl");
    const started = [
      journal(assistantCall("n1", "task", "Delegating", 10)),
      journal(
        toolResult("n1", "task", 20, {
          progress: [{ assignment: "G", id: "G", status: "running" }],
        })
      ),
    ].map((entry, index, all) => ({ ...entry, parentId: all[index - 1]?.id ?? null }));
    writeFileSync(fileOf("Kid"), started.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
    await until("the grandchild's file watched", () => watched.has(grandchild));
    // An entry that starts another branch drops the work the old branch recorded.
    const other = { ...journal(assistantCall("k9", "bash", "Other", 30)), parentId: null };
    appendFileSync(fileOf("Kid"), `${JSON.stringify(other)}\n`);
    await until("the grandchild's file let go", () => !watched.has(grandchild));

    tools.updated("t1", "task", progress("Kid", "completed"), 2_000);
    expect([...watched]).toEqual([]);

    tools.updated("t2", "task", progress("Next", "running"), 3_000);
    tools.restore([], 0);
    expect([...watched]).toEqual([]);

    tools.updated("t3", "task", progress("Last", "running"), 4_000);
    expect([...watched]).toEqual([fileOf("Last")]);
    tools.stop();
    expect([...watched]).toEqual([]);

    tools.restore([], 0);
    const many = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.subagents + 1 }, (_, index) => ({
      assignment: `K${index}`,
      id: `K${index}`,
      status: "running",
    }));
    tools.updated("t4", "task", { details: { progress: many } }, 5_000);
    expect(watched.size).toBe(AGENT_STREAM_TOOL_LIMITS.subagents);
    expect(watched.has(fileOf("K0"))).toBe(false);
  });

  /** A child `Kid` whose own file holds one `bash` call that went to the background, read by a
   *  restored session's tools as `Kid` runs. */
  function pausable() {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "Kid.jsonl");
    mkdirSync(path.dirname(childFile));
    const records = [
      journal(assistantCall("k1", "bash", "Sleeping", 10)),
      journal(toolResult("k1", "bash", 20, { async: { jobId: "bg_1", state: "running" } })),
    ].map((entry, index, all) => ({ ...entry, parentId: all[index - 1]?.id ?? null }));
    writeFileSync(childFile, records.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
    const pair = session([], sessionFile);
    pair.tools.restore([], 0);
    pair.publisher.noteViewer();
    const run = () =>
      pair.tools.updated(
        TASK,
        "task",
        { details: { progress: [{ assignment: "Sleep", id: "Kid", status: "running" }] } },
        1_000
      );
    // The first record of the child's own file, which a read of it gives the work, is its start.
    const fileRead = () => pair.tools.subagents()[0]?.startedAt !== undefined;
    return { ...pair, childFile, fileRead, run };
  }

  test("a reader stopped while the host serves another session still answers a child's page but watches no file until the next event of the records", async () => {
    const { childFile, fileRead, publisher, run, tools, watched } = pausable();
    run();
    await until("the child's file read", fileRead);
    tools.stop();
    expect([...watched]).toEqual([]);
    const cursor = publisher.mintCursor(JSON.stringify(["c", "Kid"]));
    if (cursor === undefined) throw new Error("no cursor for the child's page");
    const page = (await publisher.answerHistory("s1", cursor)) as
      | AgentStreamHistoryPage
      | undefined;
    expect(calls(page?.frames ?? []).get("k1")?.status).toBe("in_progress");
    expect([...watched]).toEqual([]);

    tools.entry(journal(assistantCall("x1", "read", "Reading", 50)));
    expect([...watched]).toEqual([childFile]);
  });

  test("a stopped reader's page answer that reads a new child of the child's own records watches no file, the new child's own read included", async () => {
    const { fileOf, publisher, run, tools, watched } = delegating(["K"]);
    run();
    expect([...watched]).toEqual([fileOf("K")]);
    tools.stop();
    expect([...watched]).toEqual([]);
    mkdirSync(path.join(path.dirname(fileOf("K")), "K"), { recursive: true });
    writeFileSync(
      fileOf("K", "G"),
      fileLines([journal(assistantCall("g1", "bash", "Sleeping", 1_600))])
    );
    writeFileSync(fileOf("K"), fileLines(delegated("n1", "G", 1_100)));
    publisher.noteViewer();
    const cursor = publisher.mintCursor(JSON.stringify(["c", "K"]));
    if (cursor === undefined) throw new Error("no cursor for the child's page");
    const page = (await publisher.answerHistory("s1", cursor)) as AgentStreamHistoryPage;
    expect(calls(page.frames).has("n1")).toBe(true);
    await until(
      "the new child's own file read",
      () => tools.subagents().find(({ id }) => id === "G")?.startedAt !== undefined
    );
    expect([...watched]).toEqual([]);
  });

  test("a streamed update that changes no work leaves the watches as they are, and one that changes the work sets them again", async () => {
    const { childFile, fileRead, run, tools, watched } = pausable();
    run();
    await until("the child's file read", fileRead);
    tools.stop();
    tools.updated("b1", "bash", { content: [{ text: "Building", type: "text" }] }, 1_100);
    expect([...watched]).toEqual([]);
    tools.updated(
      TASK,
      "task",
      { details: { progress: [{ assignment: "Other", id: "Other", status: "running" }] } },
      1_200
    );
    expect(watched.has(childFile)).toBe(true);
  });

  test("a page of a child whose own file does not exist yet answers nothing, and throws nothing", async () => {
    const { run, tools } = delegating(["Kid"]);
    run();
    await expect(
      tools.answer(JSON.stringify(["c", "Kid"]), {
        branch: () => [],
        page: () => {
          throw new Error("no page is built of a file that does not exist");
        },
      })
    ).resolves.toBeUndefined();
  });

  test("a read the stop cut off is read again whole once the reader watches the child again", async () => {
    const { fileRead, run, tools } = pausable();
    run();
    tools.stop();
    tools.entry(journal(assistantCall("x1", "read", "Reading", 50)));
    await until("the child's file read after the stop", fileRead);
  });

  test("a file read cut off before it was done leaves what it read to the next read, the whole file where the branch moved", async () => {
    const file = path.join(scratch(), "Kid.jsonl");
    const line = (entry: unknown) => `${JSON.stringify(entry)}\n`;
    const entry = <M extends { readonly timestamp: number }>(
      message: M,
      id: string,
      parentId: string | null
    ) => line({ ...journal(message), id, parentId });
    writeFileSync(
      file,
      entry(assistantCall("k1", "bash", "Sleeping", 10), "c1", null) +
        entry(toolResult("k1", "bash", 20, {}), "c2", "c1")
    );
    const reader = new SessionFileCalls(
      file,
      {
        confirmed: () => undefined,
        entry: () => undefined,
        openedAt: () => undefined,
        live: () => undefined,
        results: () => [],
        storage: () => fileSessionStorage,
      },
      new AgentWork<ChildTimes>({ turnStartedAt: () => undefined }),
      { make: (_id, _record, since) => ({ since }) },
      ["Kid"]
    );
    const read = async (cutAt?: number) => {
      let checks = 0;
      const calls = await reader.calls(() => {
        checks += 1;
        return checks !== cutAt;
      });
      return calls?.map(({ status, toolCallId }) => [toolCallId, status]);
    };
    expect(await read()).toEqual([["k1", "completed"]]);

    appendFileSync(file, entry(assistantCall("k2", "bash", "Listing", 30), "c3", "c2"));
    expect(await read(1)).toBeUndefined();
    expect(await read()).toEqual([
      ["k1", "completed"],
      ["k2", undefined],
    ]);

    appendFileSync(file, entry({ ...toolResult("k1", "bash", 40, {}), isError: true }, "c4", "c1"));
    expect(await read(2)).toBeUndefined();
    expect(await read()).toEqual([["k1", "failed"]]);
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
    tools.updated(TASK, "task", { details: { progress } }, 1_000);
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

  test("a child forgotten past the cap is made again by no later progress of its call, and counted once", () => {
    const { tools } = session([], "");
    tools.restore([], 0);
    const progress = (call: string, count: number) => ({
      details: {
        progress: Array.from({ length: count }, (_, index) => ({
          assignment: `Task ${index}`,
          id: `${call}-${index}`,
          status: "running",
        })),
      },
    });
    tools.updated("first", "task", progress("first", 40), 1_000);
    tools.updated(
      "second",
      "task",
      progress("second", AGENT_STREAM_TOOL_LIMITS.subagents - 34),
      1_000
    );
    const kept = tools.subagents().map(({ id }) => id);
    expect(kept).toHaveLength(AGENT_STREAM_TOOL_LIMITS.subagents);
    expect(kept.slice(0, 2)).toEqual(["first-6", "first-7"]);
    expect(tools.omittedSubagents()).toBe(6);

    tools.updated("first", "task", progress("first", 40), 2_000);
    tools.updated(
      "second",
      "task",
      progress("second", AGENT_STREAM_TOOL_LIMITS.subagents - 34),
      2_000
    );
    expect(tools.subagents().map(({ id }) => id)).toEqual(kept);
    expect(tools.omittedSubagents()).toBe(6);
  });

  /** The `task` call `TASK`'s progress for one more child than the frame's cap, every one ended. */
  const PAST_CAP = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.subagents + 1 }, (_, index) => ({
    assignment: `Task ${index}`,
    id: `Kid${index}`,
    status: "completed",
  }));

  test("a child left out past the cap that ended leaves the count the frame pins at the next turn, as the kept ones leave the frame", () => {
    const said = (role: string, text: string, timestamp: number, stopReason?: string) =>
      journal({
        content: [{ text, type: "text" }],
        role,
        timestamp,
        ...(stopReason && { stopReason }),
      });
    const { tools } = session([], "");
    tools.restore([], 0);
    tools.entry(said("user", "Fan out", 500));
    tools.updated(TASK, "task", { details: { progress: PAST_CAP } }, 1_000);
    expect([tools.subagents().length, tools.omittedSubagents()]).toEqual([
      AGENT_STREAM_TOOL_LIMITS.subagents,
      1,
    ]);
    tools.entry(said("assistant", "Done.", 1_500, "stop"));
    tools.entry(said("user", "Next", 2_000));
    expect([tools.subagents().length, tools.omittedSubagents()]).toEqual([0, 0]);
  });

  /** A child's own file under `root`'s session folder, its one call a read that completed. */
  const childFile = (root: string, id: string) =>
    writeFileSync(
      path.join(root, "session", `${id}.jsonl`),
      `${JSON.stringify({ id, timestamp: new Date(900).toISOString(), type: "session" })}\n${fileLines(
        [
          journal(assistantCall("r1", "read", "Reading", 950)),
          journal(toolResult("r1", "read", 960, {})),
        ]
      )}`
    );

  test("a child forgotten past the cap keeps its row in the result of the call that started it, with the title it had, its last state and page", async () => {
    const root = scratch();
    mkdirSync(path.join(root, "session"));
    childFile(root, "Kid0");
    const { publisher, tools } = session([], path.join(root, "session.jsonl"));
    tools.restore([], 0);
    tools.updated(TASK, "task", { details: { progress: PAST_CAP } }, 1_000);
    expect(tools.subagents().map(({ id }) => id)).not.toContain("Kid0");
    // A result whose progress names each child by its id alone, so its row is the one kept.
    const result = toolResult(TASK, "task", 3_000, {
      progress: PAST_CAP.map(({ id, status }) => ({ id, status })),
    });
    const view = tools.describer.result(result, result.content)?.view;
    expect(view?.kind === "subagent" ? view.started?.[0] : undefined).toEqual({
      id: "Kid0",
      state: "completed",
      title: "Task 0",
      transcript: expect.any(String),
    });
    expect(await pageCalls(publisher, "Kid0")).toEqual(["completed"]);
  });

  test("after a restart whose restore starts past a compaction's cut, a child a result before the cut lists keeps its row from that result's progress, with its page", async () => {
    const root = scratch();
    mkdirSync(path.join(root, "session"));
    childFile(root, "Kid");
    const delegated = toolResult(TASK, "task", 2_000, {
      progress: [{ assignment: "Sleep", id: "Kid", status: "completed" }],
    });
    const branch = [
      journal(assistantCall(TASK, "task", "Delegating", 1_000)),
      journal(delegated),
      journal({ content: [{ text: "Later", type: "text" }], role: "user", timestamp: 3_000 }),
    ];
    const { publisher, tools } = session(branch, path.join(root, "session.jsonl"));
    tools.restore(branch, 2);
    const view = tools.describer.result(delegated, delegated.content)?.view;
    expect(view?.kind === "subagent" ? view.started : undefined).toEqual([
      { id: "Kid", state: "completed", title: "Sleep", transcript: expect.any(String) },
    ]);
    expect(await pageCalls(publisher, "Kid")).toEqual(["completed"]);
  });

  // A background `task` call's result is written as it spawns its children, each `pending`
  // (`task/index.ts:1605-1611` at the pinned tag), and the end of each is delivered later.
  test("after a restart whose restore starts past a compaction's cut, a background child a result before the cut lists as pending reads the take-up's end, then the end its own file or a later delivery gives, its page where its file is stored", async () => {
    const root = scratch();
    mkdirSync(path.join(root, "session"));
    const reply = {
      content: [{ text: "Slept.", type: "text" }],
      role: "assistant",
      stopReason: "stop",
      timestamp: 1_500,
    };
    writeFileSync(
      path.join(root, "session", "Filed.jsonl"),
      `${JSON.stringify({ id: "Filed", timestamp: new Date(1_060).toISOString(), type: "session" })}\n${fileLines(
        [
          journal(assistantCall("r1", "read", "Reading", 1_100)),
          journal(toolResult("r1", "read", 1_110, {})),
          journal(reply),
        ]
      )}`
    );
    const spawned = toolResult(TASK, "task", 1_050, {
      async: { jobId: "Filed", state: "running", type: "task" },
      progress: ["Filed", "Delivered"].map((id) => ({ assignment: id, id, status: "pending" })),
    });
    const branch = [
      journal(assistantCall(TASK, "task", "Delegating", 1_000)),
      journal(spawned),
      journal({ content: [{ text: "Later", type: "text" }], role: "user", timestamp: 3_000 }),
      {
        customType: "async-result",
        details: {
          jobs: [
            { agentId: "Delivered", jobId: "Delivered", settledAtMs: 2_000, status: "completed" },
          ],
        },
        id: "a1",
        timestamp: new Date(3_100).toISOString(),
        type: "custom_message",
      },
    ];
    const { publisher, tools } = session(branch, path.join(root, "session.jsonl"));
    tools.restore(branch, 2, []);
    const started = () => {
      const view = tools.describer.result(spawned, spawned.content)?.view;
      return view?.kind === "subagent" ? view.started : undefined;
    };
    const taken = started();
    const read = await until("the child's own file read", () =>
      started()?.[0]?.state === "completed" ? started() : undefined
    );
    expect([taken, read]).toEqual([
      [
        { id: "Filed", state: "incomplete", title: "Filed" },
        { id: "Delivered", state: "completed", title: "Delivered" },
      ],
      [
        { id: "Filed", state: "completed", title: "Filed", transcript: expect.any(String) },
        { id: "Delivered", state: "completed", title: "Delivered" },
      ],
    ]);
    expect(await pageCalls(publisher, "Filed")).toEqual(["completed"]);
  });

  /** A background `task` call's result written as it spawned the child `id`, `pending`, and the
   *  branch whose restore starts past a compaction's cut after it. */
  const spawnedBehindCut = (id: string) => {
    const spawned = toolResult(TASK, "task", 1_050, {
      async: { jobId: id, state: "running", type: "task" },
      progress: [{ assignment: id, id, status: "pending" }],
    });
    const branch = [
      journal(assistantCall(TASK, "task", "Delegating", 1_000)),
      journal(spawned),
      journal({ content: [{ text: "Later", type: "text" }], role: "user", timestamp: 3_000 }),
    ];
    return { branch, spawned };
  };

  test("after a restart past a compaction's cut, a move back whose list gives a background child behind the cut as cancelled draws its call again, the child incomplete", () => {
    const root = scratch();
    mkdirSync(path.join(root, "session"));
    const { branch, spawned } = spawnedBehindCut("Kid");
    const { tools } = session(branch, path.join(root, "session.jsonl"));
    tools.restore(branch, 2, [{ agentId: "Kid", id: "Kid", status: "running" }]);
    const states = () => {
      const view = tools.describer.result(spawned, spawned.content)?.view;
      return view?.kind === "subagent" ? view.started?.map(({ state }) => state) : undefined;
    };
    const running = states();
    tools.takeRedraws();
    tools.moveBack(branch, branch, [], [{ agentId: "Kid", id: "Kid", status: "cancelled" }]);
    expect([running, tools.takeRedraws(), states()]).toEqual([["running"], [TASK], ["incomplete"]]);
  });

  test("after a restart past a compaction's cut, the page of a background child behind the cut that the take-up ended reads the job its own call started ended, as its row reads the child", async () => {
    const root = scratch();
    mkdirSync(path.join(root, "session"));
    writeFileSync(
      path.join(root, "session", "Filed.jsonl"),
      `${JSON.stringify({ id: "Filed", timestamp: new Date(1_060).toISOString(), type: "session" })}\n${fileLines(
        [
          journal(assistantCall("b1", "bash", "Sleeping", 1_100)),
          journal(toolResult("b1", "bash", 1_110, { async: { jobId: "bg_1", state: "running" } })),
        ]
      )}`
    );
    const { branch, spawned } = spawnedBehindCut("Filed");
    const { publisher, tools } = session(branch, path.join(root, "session.jsonl"));
    tools.restore(branch, 2, []);
    const started = () => {
      const view = tools.describer.result(spawned, spawned.content)?.view;
      return view?.kind === "subagent" ? view.started?.[0] : undefined;
    };
    const row = await until("the child's own file read", () =>
      started()?.transcript === undefined ? undefined : started()
    );
    expect([row?.state, await pageCalls(publisher, "Filed")]).toEqual([
      "incomplete",
      ["incomplete"],
    ]);
  });

  test("a task call whose every child the session forgot reads its own job's end", () => {
    const children = (call: string, count: number) =>
      Array.from({ length: count }, (_, index) => ({ id: `${call}-${index}`, status: "running" }));
    const started = (call: string, count: number, timestamp: number) =>
      journal(
        toolResult(call, "task", timestamp, {
          async: { jobId: `${call}-0`, state: "running", type: "task" },
          progress: children(call, count),
          results: [],
        })
      );
    const settled = (call: string, count: number, status: string) => ({
      customType: "async-result",
      details: {
        jobs: children(call, count).map(({ id }) => ({
          agentId: id,
          jobId: id,
          status,
          type: "task",
        })),
      },
      type: "custom_message",
    });
    const statusOf = (branch: readonly unknown[]) => {
      const { publisher, tools } = session(branch);
      tools.restore(branch, 0);
      publisher.restore(transcriptMessages(branch, branch, publisher.keepHeardStop).messages);
      publisher.noteViewer();
      return results(publisher.replay("s1").frames).get("early")?.status;
    };
    const later = started("later", AGENT_STREAM_TOOL_LIMITS.subagents, 3_000);
    expect(statusOf([started("early", 2, 1_000), settled("early", 2, "completed"), later])).toBe(
      "completed"
    );
    expect(statusOf([started("early", 2, 1_000), settled("early", 2, "failed"), later])).toBe(
      "failed"
    );
    expect(statusOf([started("early", 2, 1_000), later])).toBe("in_progress");
    expect(
      statusOf([started("early", 2, 1_000), later, { customType: "session_exit", type: "custom" }])
    ).toBe("incomplete");
  });

  describe("a task call with more children running at once than a subagents frame lists", () => {
    const count = AGENT_STREAM_TOOL_LIMITS.subagents + 1;
    // Oh My Pi's `task` details while its children run in the background: the first is
    // forgotten as soon as the last is made, while every child still runs.
    const details = (ended: (index: number) => boolean) => ({
      async: { jobId: "Kid0", state: "running", type: "task" },
      progress: Array.from({ length: count }, (_, index) => ({
        assignment: `Task ${index}`,
        id: `Kid${index}`,
        status: ended(index) ? "completed" : "running",
      })),
    });
    const live = () => {
      const { tools } = session([], "");
      tools.restore([], 0);
      const statusAfter = (ended: (index: number) => boolean) => {
        tools.updated(TASK, "task", { details: details(ended) }, 2_000);
        const result = toolResult(TASK, "task", 3_000, details(ended));
        return tools.describer.result(result, result.content)?.status;
      };
      return { statusAfter, tools };
    };

    test("stays in progress while the child the session forgot as it ran has no recorded end, and the frame counts that child running", () => {
      const { statusAfter, tools } = live();
      expect(statusAfter(() => false)).toBe("in_progress");
      expect(tools.subagents().map(({ id }) => id)).not.toContain("Kid0");
      expect(statusAfter((index) => index > 0)).toBe("in_progress");
      expect([tools.omittedSubagents(), tools.runningOmittedSubagents()]).toEqual([1, 1]);

      expect(statusAfter(() => true)).toBe("completed");
      expect([tools.omittedSubagents(), tools.runningOmittedSubagents()]).toEqual([1, 0]);
    });

    test("reads incomplete once the session's process ends with no record of that child's end", () => {
      const { statusAfter, tools } = live();
      statusAfter(() => false);
      expect(statusAfter((index) => index > 0)).toBe("in_progress");
      tools.entry({ customType: "session_exit", type: "custom" });
      const kept = details((index) => index > 0);
      const result = toolResult(TASK, "task", 3_000, kept);
      expect(tools.describer.result(result, result.content)?.status).toBe("incomplete");
      expect([tools.omittedSubagents(), tools.runningOmittedSubagents()]).toEqual([1, 0]);
    });

    test("on restore reads incomplete where the host lists that child nowhere, and in progress where it runs it", () => {
      const started = toolResult(
        TASK,
        "task",
        1_000,
        details(() => false)
      );
      const branch = [journal(started)];
      const jobs = (first: readonly OmpJob[]): OmpJob[] => [
        ...first,
        ...Array.from({ length: count - 1 }, (_, index) => ({
          agentId: `Kid${index + 1}`,
          id: `Kid${index + 1}`,
          status: "completed",
        })),
      ];
      const statusOf = (listed: readonly OmpJob[]) => {
        const { publisher, tools } = session(branch, "");
        tools.restore(branch, 0, listed);
        publisher.restore(transcriptMessages(branch, branch, publisher.keepHeardStop).messages);
        publisher.noteViewer();
        return results(publisher.replay("s1").frames).get(TASK)?.status;
      };
      expect(statusOf(jobs([]))).toBe("incomplete");
      expect(statusOf(jobs([{ agentId: "Kid0", id: "Kid0", status: "running" }]))).toBe(
        "in_progress"
      );
      expect(statusOf(jobs([{ agentId: "Kid0", id: "Kid0", status: "failed" }]))).toBe("failed");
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

  test("an edit's result draws the change its details record, and an ask call every question of its form", () => {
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

    // Each named field is a question, a radio or checkbox group once; past the cap the rest are
    // counted.
    const html =
      "<form><p>Which database?</p>" +
      '<label><input type="radio" name="db" value="sqlite"> SQLite</label>' +
      '<label><input type="radio" name="db" value="pg"> Postgres</label>' +
      '<label>Port <input name="port"></label>' +
      "<fieldset><legend>Features</legend>" +
      '<label><input type="checkbox" name="features" value="a"> Auth</label>' +
      '<label><input type="checkbox" name="features" value="b"> Billing</label></fieldset>' +
      '<select name="region"><option>us</option><option>eu</option></select>' +
      '<textarea name="notes"></textarea><input type="text" name="owner"></form>';
    const ask = tools.describer.call(
      { arguments: { html }, id: "q1", name: "ask", part: { intent: "Asking which database" } },
      { role: "assistant", timestamp: 20 },
      false,
      false
    );
    expect(ask).toEqual({
      kind: "question",
      title: "Asking which database",
      view: {
        kind: "question",
        more: [
          { choices: [], question: "Port" },
          { choices: ["Auth", "Billing"], multiple: true, question: "Features" },
          { choices: ["us", "eu"], question: "region" },
        ],
        omitted: 2,
        question: { choices: ["SQLite", "Postgres"], question: "Which database?" },
      },
    });
  });

  test("a poll of a session under file storage, which has no stored size, sizes it by a read from past its end and never reads it whole", async () => {
    const file = path.join(scratch(), "Polled.jsonl");
    writeFileSync(file, "{}\n");
    let wholeReads = 0;
    // The methods the release's file storage has (`session/session-storage.ts:2166-2239`).
    const storage = {
      listFilesSync: fileSessionStorage.listFilesSync,
      readText: (key: string) => {
        wholeReads += 1;
        return fileSessionStorage.readText(key);
      },
      readTextFrom: fileSessionStorage.readTextFrom,
    };
    let grew = 0;
    const stop = watchChildSession(
      () => storage,
      file,
      () => {
        grew += 1;
      }
    );
    try {
      await until("the first poll", () => grew > 0);
      appendFileSync(file, "{}\n");
      await until("the growth seen", () => grew > 1);
    } finally {
      stop();
    }
    expect(wholeReads).toBe(0);
  });
});

describe("a reply that failed, on a subagent's own page", () => {
  const PROMPT = { content: "Fix the build.", role: "user", timestamp: 100 };
  const DONE = {
    content: [{ text: "Fixed.", type: "text" }],
    model: "claude-opus-5",
    provider: "anthropic",
    role: "assistant",
    stopReason: "stop",
    timestamp: 300,
  };
  /** A reply Oh My Pi ended as `ending` says, as its journal holds it. */
  const reply = (timestamp: number, ending: Record<string, unknown>, content: unknown[] = []) => ({
    content,
    model: "claude-opus-5",
    provider: "anthropic",
    role: "assistant",
    timestamp,
    ...ending,
  });
  const said = (content: string, timestamp: number) => ({ content, role: "user", timestamp });
  const message = (id: string, parentId: string | null, body: { readonly timestamp: number }) => ({
    id,
    message: body,
    parentId,
    timestamp: new Date(body.timestamp).toISOString(),
    type: "message",
  });

  const ASKED = {
    at: 100,
    id: "u100",
    model: undefined,
    parts: [{ text: "Fix the build.", type: "text" }],
  };
  const FAILED = { at: 200, id: "a200", model: undefined, parts: [] };
  const FIXED = {
    at: 300,
    id: "a300",
    model: "anthropic/claude-opus-5",
    parts: [{ text: "Fixed.", type: "text" }],
  };
  /** The notice the session's own conversation draws right after the reply of `at`
   *  (`failedReplyEvent`). */
  const NOTICE = (words: string, at = 200) => ({
    at: at + 1,
    id: `e:omp:failed:a${at}`,
    model: undefined,
    parts: [
      { text: "Oh My Pi:", type: "text" },
      { text: words, type: "text" },
    ],
  });

  /** The rows of the page the session answers of its child Kid: read from Kid's own file, which
   *  holds `file`, or off Kid's binding in this process where `binding` reports it; the newest
   *  before the `end`th where `end` is given, as the cursor of an earlier page names them. */
  async function childPage(
    file: readonly object[] | undefined,
    binding: Partial<OmpLiveSource> = {},
    end?: number
  ): Promise<{ at: number; id: string; model: string | undefined; parts: readonly object[] }[]> {
    const root = scratch();
    const sessionFile = path.join(root, "session.jsonl");
    const childFile = path.join(root, "session", "Kid.jsonl");
    mkdirSync(path.dirname(childFile));
    if (file !== undefined) {
      writeFileSync(childFile, file.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
    }
    const { publisher, tools } = session([], sessionFile, undefined, undefined, binding);
    tools.restore([], 0);
    publisher.noteViewer();
    tools.updated(
      TASK,
      "task",
      { details: { progress: [{ assignment: "Fix the build", id: "Kid", status: "running" }] } },
      1_000
    );
    const cursor = publisher.mintCursor(
      JSON.stringify(end === undefined ? ["c", "Kid"] : ["c", "Kid", end])
    );
    if (cursor === undefined) throw new Error("no cursor for the child's page");
    const page = (await publisher.answerHistory("s1", cursor)) as
      | AgentStreamHistoryPage
      | undefined;
    if (page === undefined) throw new Error("the session answered no page of the child");
    return page.frames.flatMap((frame) =>
      frame.kind === "message"
        ? [
            {
              at: frame.message.at,
              id: frame.message.id,
              model: frame.message.model,
              parts: frame.message.parts,
            },
          ]
        : []
    );
  }

  test("a child's reply that failed with an error draws the terminal's Error line right after it, on the child's first page and on an earlier one", async () => {
    const records = [
      message("u1", null, PROMPT),
      message(
        "f1",
        "u1",
        reply(200, { errorMessage: "429 Too Many Requests", errorStatus: 429, stopReason: "error" })
      ),
      message("a2", "f1", DONE),
      message("u3", "a2", said("Go on.", 400)),
    ];
    const notice = NOTICE("Error: 429 Too Many Requests");
    expect(await childPage(records)).toEqual([
      ASKED,
      FAILED,
      notice,
      FIXED,
      { at: 400, id: "u400", model: undefined, parts: [{ text: "Go on.", type: "text" }] },
    ]);
    expect(await childPage(records, {}, 3)).toEqual([ASKED, FAILED, notice]);
  });

  test("a child's reply a person interrupted or that aborted silently draws nothing on its page, and one that aborted for a reason draws the reason", async () => {
    const reason = "Timed out after 600 s";
    const records = [
      message("u1", null, PROMPT),
      message(
        "i1",
        "u1",
        reply(200, { errorMessage: "Interrupted by user", stopReason: "aborted" }, [
          { text: "Hel", type: "text" },
        ])
      ),
      message("u2", "i1", said("Go on.", 300)),
      message(
        "s1",
        "u2",
        reply(400, { errorMessage: "__omp.silent_abort__", stopReason: "aborted" })
      ),
      message("u3", "s1", said("Once more.", 500)),
      message("r1", "u3", reply(600, { errorMessage: reason, stopReason: "aborted" })),
    ];
    const rows = await childPage(records);
    expect(rows.map(({ id }) => id)).toEqual([
      "u100",
      "a200",
      "u300",
      "a400",
      "u500",
      "a600",
      "e:omp:failed:a600",
    ]);
    expect(rows.at(-1)).toEqual(NOTICE(reason, 600));
  });

  // The release stamps an attempt it retried in the entry it holds and in an entry_patch record
  // after it, and the file keeps the reply's line as it was first written
  // (`#writeRecoveryStamps`, `session/turn-recovery.ts:1955-1960`; `patchEntries`,
  // `session/session-manager.ts:10921-10990`, at the pinned tag).
  for (const status of ["recovered", "superseded"] as const) {
    test(`a child's attempt a retry ${status}, read from the child's file, draws on its page as the terminal draws it`, async () => {
      const retryRecovery = {
        attempt: 1,
        kind: "auto-retry",
        note: "rate-limited; switched model; retried",
        recovery: "model",
        status,
        ...(status === "recovered" && { recoveredAt: new Date(400).toISOString() }),
      };
      const records = [
        message("u1", null, PROMPT),
        message(
          "f1",
          "u1",
          reply(200, {
            errorMessage: "429 Too Many Requests",
            errorStatus: 429,
            stopReason: "error",
          })
        ),
        message("a2", "f1", DONE),
        {
          customType: "entry_patch",
          data: { patches: [{ entryId: "f1", message: { retryRecovery } }] },
          id: "p1",
          parentId: "a2",
          timestamp: new Date(400).toISOString(),
          type: "custom",
        },
      ];
      const notice =
        status === "recovered" ? [NOTICE("rate-limited; switched model; retried")] : [];
      expect(await childPage(records)).toEqual([ASKED, FAILED, ...notice, FIXED]);
      expect(await childPage(records, {}, 2 + notice.length)).toEqual([ASKED, FAILED, ...notice]);
    });
  }

  // The release takes a held reply off the branch as it retries the call on another route, and
  // writes an empty branch_summary that names the reply's entry (`discardEntryDurably`,
  // `session/session-manager.ts:11434-11457` at the pinned tag); the child's terminal keeps it.
  test("a child's held reply the release took off its branch stays on its page with its Error line, read from its file and off its binding", async () => {
    const words =
      "The route is cooling; no request goes to anthropic/claude-opus-5 until 2026-12-20T15:04:00.000Z (rate limited).";
    const held = message(
      "h1",
      "u1",
      reply(200, { errorMessage: words, heldByModelCallGuard: true, stopReason: "error" })
    );
    const marker = {
      details: { discardedEntryId: "h1", kind: "discarded-entry-branch" },
      fromId: "u1",
      id: "b1",
      parentId: "u1",
      summary: "",
      timestamp: new Date(250).toISOString(),
      type: "branch_summary",
    };
    const asked = message("u1", null, PROMPT);
    const fixed = message("a2", "b1", DONE);
    const shown = [ASKED, FAILED, NOTICE(`Error: ${words}`), FIXED];
    expect(await childPage([asked, held, marker, fixed])).toEqual(shown);

    const entries = new Map<string, unknown>(
      [asked, held, marker, fixed].map((entry) => [entry.id, entry])
    );
    expect(
      await childPage(undefined, {
        entries: (id) => (id === "Kid" ? [asked, marker, fixed] : undefined),
        entry: (id, entryId) => (id === "Kid" ? entries.get(entryId) : undefined),
        reported: (id) => id === "Kid",
      })
    ).toEqual(shown);
  });
});

describe("the runs this process's events give a child", () => {
  test("an end its work holds as older news leaves the child running, so a later run only a frame reported starts no other run, its start staying its first frame's", () => {
    let runs: OmpLiveRun[] | undefined;
    const { tools } = session([], "", undefined, undefined, {
      runs: (id) => (id === "C" ? runs : undefined),
    });
    tools.restore([], 0);
    const progress = [{ assignment: "Task C", id: "C", status: "running" }];
    tools.updated(TASK, "task", { details: { progress } }, 5_000);
    runs = [
      { current: true, end: 2_000, first: true, index: 0, source: "frame", start: 1_000 },
      { current: true, first: false, index: 1, source: "frame", start: 6_000 },
    ];
    tools.liveChanged("C");
    expect(tools.subagents().find(({ id }) => id === "C")).toMatchObject({
      startedAt: 1_000,
      state: "running",
    });
  });

  test("the first run's work runs on past an agent_end at a terminal yield the release parked on that work, and ends at the run's own end once its end frame came, while a normal end reaps it at once", () => {
    const work = new AgentWork<ChildTimes>({ turnStartedAt: () => undefined });
    for (const id of ["A", "B"]) {
      work.child(id, id, () => ({ since: 1_000 }), { at: 1_000 });
      work.jobStarted(`bg_${id}`, `b${id}`, { at: 1_500, scope: [id] });
    }
    const run = { current: true, first: true, index: 0, source: "hook", start: 1_000 } as const;
    noteRuns(work, "B", [{ ...run, end: 2_000, state: "completed" }]);
    expect(work.state("bg_B")).toMatchObject({ endedAt: 2_000, state: "incomplete" });
    const yielded = { ...run, parked: true, state: "completed" } as const;
    let noted = noteRuns(work, "A", [{ ...yielded, end: 2_000 }]);
    expect(work.state("bg_A")?.state).toBe("running");
    noted = noteRuns(work, "A", [run], noted);
    expect([work.state("A")?.state, work.state("bg_A")?.state]).toEqual(["running", "running"]);
    noted = noteRuns(work, "A", [{ ...yielded, end: 5_000 }], noted);
    expect(work.state("bg_A")?.state).toBe("running");
    noteRuns(work, "A", [{ ...yielded, end: 5_000, framed: true }], noted);
    expect(work.state("bg_A")).toMatchObject({ endedAt: 5_000, state: "incomplete" });
  });
});

describe("a subagent's call results its own binding heard end", () => {
  const SUB = { id: "C", kind: "sub", parentId: "Main" } as const;
  /** A record of the session S, whose subagent C binds over `branch`, and a reader of C's session
   *  through that record, as the session's view reads it. */
  const served = (branch: unknown[]) => {
    const live = new OmpLiveRuns();
    live.bind(() => undefined, 0).sessionStarted(undefined, "S", false);
    const sub = live.bind(() => undefined, 0);
    sub.sessionStarted(SUB, "S-C", true, () => branch);
    const source = live.source("S");
    const reader = new SessionFileCalls(
      "C.jsonl",
      {
        confirmed: (toolCallId) => source.confirmed("C", toolCallId),
        entry: (entryId) => source.entry("C", entryId),
        openedAt: () => source.openedAt("C"),
        live: () => source.entries("C"),
        results: () => source.results("C"),
        storage: () => undefined,
      },
      new AgentWork<ChildTimes>({ turnStartedAt: () => undefined }),
      { make: (_id, _record, since) => ({ since }) },
      ["C"]
    );
    const read = async () =>
      (await reader.calls(() => true))?.map(({ status, toolCallId }) => [toolCallId, status]);
    const kept = () => [...source.results("C")].map(({ toolCallId }) => toolCallId);
    return { kept, read, sub };
  };

  test("a result the binding heard reaches its call before the branch holds it, as the release's own message gives it", async () => {
    const { read, sub } = served([journal(assistantCall("k1", "bash", "Dating", 10))]);
    sub.messageEnded(SUB, toolResult("k1", "bash", 20, {}));
    expect(await read()).toEqual([["k1", "completed"]]);
  });

  test("a result heard for a call a move of the branch cut, as a rewind's, adds no call", async () => {
    const branch: unknown[] = [
      journal(assistantCall("k1", "bash", "Dating", 10)),
      journal(assistantCall("cut", "bash", "Listing", 30)),
    ];
    const { read, sub } = served(branch);
    sub.messageEnded(SUB, toolResult("k1", "bash", 20, {}));
    sub.messageEnded(SUB, toolResult("cut", "bash", 40, {}));
    expect(await read()).toEqual([
      ["k1", "completed"],
      ["cut", "completed"],
    ]);
    branch.splice(1);
    expect(await read()).toEqual([["k1", "completed"]]);
  });

  test("a call the release runs again under its id reads in progress, not with the result of its run before", async () => {
    const branch: unknown[] = [journal(assistantCall("k1", "bash", "Dating", 10))];
    const { read, sub } = served(branch);
    sub.toolStarted(SUB, "S-C", { toolCallId: "k1" });
    sub.messageEnded(SUB, { ...toolResult("k1", "bash", 20, {}), isError: true });
    // The release's tool replay strips that failed result and runs the call again
    // (`session/turn-recovery.ts:345-362`), journaling its start first.
    branch.push(startEntry("k1", "bash", 30));
    sub.toolStarted(SUB, "S-C", { toolCallId: "k1" });
    expect(await read()).toEqual([["k1", "in_progress"]]);
  });

  test("seventeen results heard before any read all read completed, and a read that finds them on the branch lets go of each", async () => {
    const ids = Array.from({ length: 17 }, (_, index) => `k${index}`);
    const branch: unknown[] = ids.map((id, index) =>
      journal(assistantCall(id, "bash", "Listing", 10 + index))
    );
    const { kept, read, sub } = served(branch);
    for (const [index, id] of ids.entries()) {
      sub.messageEnded(SUB, toolResult(id, "bash", 100 + index, {}));
    }
    expect(await read()).toEqual(ids.map((id) => [id, "completed"]));
    branch.push(...ids.map((id, index) => journal(toolResult(id, "bash", 100 + index, {}))));
    await read();
    expect(kept()).toEqual([]);
  });

  test("a binding that stops lets go of the results it heard, its session read from the storage from then on", () => {
    const { kept, sub } = served([journal(assistantCall("k1", "bash", "Dating", 10))]);
    sub.messageEnded(SUB, toolResult("k1", "bash", 20, {}));
    expect(kept()).toEqual(["k1"]);
    sub.stop();
    expect(kept()).toEqual([]);
  });
});

describe("what this process's events say of a session's subagents", () => {
  test("a subagent the session's work forgets goes with every subagent below it, at every depth", () => {
    const live = new OmpLiveRuns();
    live.bind(() => undefined, 0).sessionStarted(undefined, "S", false);
    /** The subagent `id`, spawned by `parentId`, bound, its `task` call `call` starting `next`
     *  by the start frame on its own bus. */
    const spawned = (id: string, parentId: string, call: string, next: string) => {
      const agent = { id, kind: "sub", parentId } as const;
      const binding = live.bind(() => undefined, 0);
      binding.sessionStarted(agent, `${id}-session`, true, () => []);
      binding.toolStarted(agent, `${id}-session`, { toolCallId: call });
      binding.frame({ id: next, parentToolCallId: call, status: "started" }, 1_000);
    };
    spawned("C", "Main", "tc", "G");
    spawned("G", "C", "tg", "L");
    expect(live.record().agents).toEqual(["S:C", "S:G", "S:L"]);
    live.source("S").forgotten("C");
    expect(live.record().agents).toEqual([]);
  });
});
