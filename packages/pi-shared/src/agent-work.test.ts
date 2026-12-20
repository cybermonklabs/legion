import { describe, expect, test } from "bun:test";

import { AGENT_STREAM_PROTOCOL } from "@legion/contracts";
import type {
  AgentStreamSubagent,
  AgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";

import { fitSubagents } from "./agent-stream";
import {
  AgentWork,
  type AgentWorkEnd,
  type AgentWorkResult,
  type AgentWorkState,
} from "./agent-work";
import { cardCallStatus, settledCallStatus } from "./call-status";

interface Facts {
  readonly title: string;
}

type Step =
  | {
      readonly child: string;
      readonly call: string;
      readonly at?: number;
      readonly state?: "pending" | "running";
    }
  | { readonly running: string; readonly at?: number }
  | { readonly job: string; readonly call: string; readonly owner?: string; readonly at?: number }
  | {
      readonly ended: string;
      readonly state: AgentWorkEnd;
      readonly message?: string;
      readonly at?: number;
    }
  | { readonly linked: string }
  | { readonly resumed: string; readonly call: string; readonly at?: number }
  /** The kept children as a `subagents` frame lists them, each with an outcome of this many
   *  characters, fitted to the frame's bound. */
  | { readonly fit: number }
  | "processGone"
  /** The process ended at this time. */
  | { readonly processGone: number }
  | "clear";

interface Row {
  readonly limit?: number;
  readonly steps: readonly Step[];
  /** Each step's answer: whether `child` kept a child, `fit`'s counts, else the event's own
   *  answer. */
  readonly returned?: readonly unknown[];
  readonly calls: Readonly<Record<string, AgentStreamToolStatus | undefined>>;
  readonly states?: Readonly<Record<string, AgentWorkState | undefined>>;
  /** The call each kept child's run is the work of. */
  readonly under?: Readonly<Record<string, string>>;
  /** When each call's work ended (`callEndedAt`). */
  readonly ends?: Readonly<Record<string, number | undefined>>;
  /** Each call's result: the children it names, then those it lists of them (`listedChildren`). */
  readonly listed?: Readonly<Record<string, readonly [readonly string[], readonly string[]]>>;
  readonly kept?: readonly string[];
  readonly omitted?: number;
  readonly runningOmitted?: number;
  readonly open?: readonly string[];
  /** The calls each report of the change hook named, in order. */
  readonly moved?: readonly (readonly string[])[];
}

function fit(work: AgentWork<Facts>, outcomeChars: number) {
  const subagents: AgentStreamSubagent[] = work.children().map((child) => ({
    id: child.id,
    outcome: "x".repeat(outcomeChars),
    state: child.state,
    title: child.facts.title,
    toolCallId: child.toolCallId,
  }));
  const { omitted, runningOmitted } = fitSubagents(
    subagents,
    work.omitted,
    work.runningOmitted,
    (listed, left, running) => ({
      kind: "subagents",
      seq: 1,
      subagents: listed,
      v: AGENT_STREAM_PROTOCOL,
      ...(left === 0 ? {} : { omitted: left, runningOmitted: running }),
    })
  );
  return { omitted, runningOmitted };
}

function apply(work: AgentWork<Facts>, step: Step): unknown {
  if (step === "processGone") return work.processGone();
  if (step === "clear") return work.clear();
  if ("child" in step) {
    const { at, state } = step;
    return (
      work.child(step.child, step.call, () => ({ title: step.child }), { at, state }) !== undefined
    );
  }
  if ("running" in step) return work.running(step.running, step.at);
  if ("job" in step)
    return work.jobStarted(step.job, step.call, { at: step.at, owner: step.owner });
  if ("ended" in step) {
    const { at, message, state } = step;
    return work.ended(step.ended, { at, message, state });
  }
  if ("linked" in step) return work.linked(step.linked);
  if ("resumed" in step) return work.resumed(step.resumed, step.call, step.at);
  if ("processGone" in step) return work.processGone(step.processGone);
  return fit(work, step.fit);
}

/** More children than the module remembers by id, each running, started by the call `S`. */
const PAST_MEMORY: readonly Step[] = Array.from({ length: 4_097 }, (_, index) => ({
  call: "S",
  child: `s${index}`,
}));

const ROWS: readonly (readonly [string, Row])[] = [
  [
    "a child that runs, ends, runs again as it waits on work of its own, then ends, moves its call each time",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 10, ended: "c1", state: "completed" },
        { at: 11, running: "c1" },
        { at: 20, ended: "c1", state: "completed" },
      ],
      returned: [true, true, true, true],
      calls: { A: "completed" },
      states: { c1: { endedAt: 20, startedAt: 1, state: "completed" } },
      kept: ["c1"],
      moved: [["A"], ["A"], ["A"], ["A"]],
    },
  ],
  [
    "a child that waits on work of its own after its end runs again, with no end and no message",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 10, ended: "c1", message: "done", state: "completed" },
        { at: 11, running: "c1" },
      ],
      returned: [true, true, true],
      calls: { A: "in_progress" },
      states: { c1: { startedAt: 1, state: "running" } },
      open: ["c1"],
    },
  ],
  [
    "an event dated before the one that last named a child's state changes nothing, and an end is final",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 20, ended: "c1", state: "completed" },
        { at: 15, running: "c1" },
        { at: 30, ended: "c1", state: "failed" },
        { at: 31, ended: "nobody", state: "completed" },
      ],
      returned: [true, true, false, false, false],
      calls: { A: "completed" },
      states: { c1: { endedAt: 20, startedAt: 1, state: "completed" }, nobody: undefined },
    },
  ],
  [
    "a pending child starts at its first run, and only a change of its call's status is named",
    {
      steps: [
        { at: 1, call: "A", child: "c1", state: "pending" },
        { at: 3, running: "c1" },
        { at: 4, running: "c1" },
      ],
      returned: [true, true, false],
      calls: { A: "in_progress" },
      states: { c1: { startedAt: 3, state: "running" } },
      moved: [["A"]],
    },
  ],
  [
    "a background job holds its call in progress until its end",
    {
      steps: [
        { at: 5, call: "B", job: "j1" },
        { at: 9, ended: "j1", state: "completed" },
        { at: 10, call: "B", job: "j1" },
      ],
      returned: [true, true, false],
      calls: { B: "completed" },
      states: { j1: { endedAt: 9, startedAt: 5, state: "completed" } },
      kept: [],
      moved: [["B"], ["B"]],
    },
  ],
  [
    "a child's end ends each job it owns that has no end, with the same end",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "J", job: "j1", owner: "c1" },
        { at: 3, call: "K", job: "j2", owner: "c1" },
        { at: 4, ended: "j2", message: "exit 1", state: "failed" },
        { at: 10, ended: "c1", state: "completed" },
      ],
      returned: [true, true, true, true, true],
      calls: { A: "completed", J: "completed", K: "failed" },
      states: {
        j1: { endedAt: 10, startedAt: 2, state: "completed" },
        j2: { endedAt: 4, message: "exit 1", startedAt: 3, state: "failed" },
      },
      moved: [["A"], ["J"], ["K"], ["K"], ["A", "J"]],
    },
  ],
  [
    "a failed child fails its call, with its message",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 5, ended: "c1", message: "boom", state: "failed" },
      ],
      calls: { A: "failed" },
      states: { c1: { endedAt: 5, message: "boom", startedAt: 1, state: "failed" } },
    },
  ],
  [
    "a failed child's job reads incomplete",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "J", job: "j1", owner: "c1" },
        { at: 5, ended: "c1", message: "boom", state: "failed" },
      ],
      calls: { A: "failed", J: "incomplete" },
      states: { j1: { endedAt: 5, startedAt: 2, state: "incomplete" } },
    },
  ],
  [
    "a job whose owner ended at or after its start ends at once as the owner's end ends it, and a later one runs",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 4, call: "J", job: "j1", owner: "c1" },
        { at: 6, call: "K", job: "j2", owner: "c1" },
      ],
      calls: { A: "completed", J: "completed", K: "in_progress" },
      states: {
        j1: { endedAt: 5, startedAt: 4, state: "completed" },
        j2: { startedAt: 6, state: "running" },
      },
      open: ["j2"],
    },
  ],
  [
    "a child forgotten past the limit while it runs counts apart and holds its call until it ends",
    {
      limit: 1,
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "B", child: "c2" },
        { at: 9, ended: "c1", state: "completed" },
        { at: 10, call: "A", child: "c1" },
      ],
      returned: [true, true, true, false],
      calls: { A: "completed", B: "in_progress" },
      states: { c1: { endedAt: 9, startedAt: 1, state: "completed" } },
      kept: ["c2"],
      omitted: 1,
      runningOmitted: 0,
    },
  ],
  [
    "a child forgotten while it runs and not ended yet holds its call in progress",
    {
      limit: 1,
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "B", child: "c2" },
        { at: 3, ended: "c2", state: "completed" },
      ],
      calls: { A: "in_progress", B: "completed" },
      kept: ["c2"],
      omitted: 1,
      runningOmitted: 1,
      open: ["c1"],
    },
  ],
  [
    "a child the frame's bound drops while it runs keeps its call in progress and counts among the running left out",
    {
      steps: [
        { at: 1, call: "A1", child: "c1" },
        { at: 2, call: "A2", child: "c2" },
        { at: 3, call: "A3", child: "c3" },
        { fit: 20_000 },
      ],
      returned: [true, true, true, { omitted: 1, runningOmitted: 1 }],
      calls: { A1: "in_progress", A2: "in_progress", A3: "in_progress" },
      states: { c1: { startedAt: 1, state: "running" } },
      kept: ["c1", "c2", "c3"],
    },
  ],
  [
    "the end of the process ends every child and job with no end, kept or forgotten, as incomplete",
    {
      limit: 1,
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "B", child: "c2" },
        { at: 3, call: "J", job: "j1", owner: "c2" },
        { at: 4, call: "K", job: "j2" },
        { at: 5, ended: "j2", state: "completed" },
        "processGone",
        "processGone",
      ],
      returned: [true, true, true, true, true, true, false],
      calls: { A: "incomplete", B: "incomplete", J: "incomplete", K: "completed" },
      states: {
        c1: { startedAt: 1, state: "incomplete" },
        c2: { startedAt: 2, state: "incomplete" },
        j1: { startedAt: 3, state: "incomplete" },
      },
      kept: ["c2"],
      omitted: 1,
      runningOmitted: 0,
      open: [],
      moved: [["A"], ["B"], ["J"], ["K"], ["K"], ["B", "A", "J"]],
    },
  ],
  [
    "a child still waiting on work of its own when the process ends reads incomplete",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 6, running: "c1" },
        "processGone",
      ],
      calls: { A: "incomplete" },
      states: { c1: { startedAt: 1, state: "incomplete" } },
    },
  ],
  [
    "a recorded end replaces the end the process gave work with no record of it, and its jobs' too",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "J", job: "j1", owner: "c1" },
        "processGone",
        { at: 9, ended: "c1", state: "completed" },
        { at: 10, ended: "c1", state: "incomplete" },
      ],
      returned: [true, true, true, true, false],
      calls: { A: "completed", J: "completed" },
      states: {
        c1: { endedAt: 9, startedAt: 1, state: "completed" },
        j1: { endedAt: 9, startedAt: 2, state: "completed" },
      },
    },
  ],
  [
    "a stop a dated record says is final: neither its child's end nor a later recorded end replaces it",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "J", job: "j1", owner: "c1" },
        { at: 3, ended: "j1", state: "incomplete" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 6, ended: "j1", state: "completed" },
      ],
      returned: [true, true, true, true, false],
      calls: { A: "completed", J: "incomplete" },
      states: {
        c1: { endedAt: 5, startedAt: 1, state: "completed" },
        j1: { endedAt: 3, startedAt: 2, state: "incomplete" },
      },
    },
  ],
  [
    "a failed child's job, which its end says nothing of, takes its own later recorded end",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "J", job: "j1", owner: "c1" },
        { at: 5, ended: "c1", state: "failed" },
        { at: 6, ended: "j1", state: "completed" },
      ],
      returned: [true, true, true, true],
      calls: { A: "failed", J: "completed" },
      states: {
        c1: { endedAt: 5, startedAt: 1, state: "failed" },
        j1: { endedAt: 6, startedAt: 2, state: "completed" },
      },
    },
  ],
  [
    "work a record ended that the ended process ran again after reads incomplete",
    {
      steps: [
        { processGone: 10 },
        { at: 1, call: "A", child: "c1" },
        { at: 3, ended: "c1", state: "completed" },
        { at: 5, running: "c1" },
        { at: 4, running: "c1" },
      ],
      returned: [false, true, true, true, false],
      calls: { A: "incomplete" },
      states: { c1: { startedAt: 1, state: "incomplete" } },
    },
  ],
  [
    "work that ran on when the process ended stays incomplete through an undated run of the ended process",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 3, ended: "c1", state: "completed" },
        { processGone: 10 },
        { at: 5, running: "c1" },
        { running: "c1" },
      ],
      returned: [true, true, false, true, false],
      calls: { A: "incomplete" },
      states: { c1: { startedAt: 1, state: "incomplete" } },
    },
  ],
  [
    "a run the ended process recorded, read after its end, leaves ended work incomplete, and the next process runs it",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 3, ended: "c1", state: "completed" },
        { processGone: 10 },
        { at: 5, running: "c1" },
        { at: 12, running: "c1" },
      ],
      returned: [true, true, false, true, true],
      calls: { A: "in_progress" },
      states: { c1: { startedAt: 1, state: "running" } },
    },
  ],
  [
    "a record of the ended process read after its end leaves the work it ended incomplete",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { processGone: 10 },
        { at: 5, running: "c1" },
        { running: "c1" },
      ],
      returned: [true, true, false, false],
      calls: { A: "incomplete" },
      states: { c1: { startedAt: 1, state: "incomplete" } },
    },
  ],
  [
    "a record of the next process runs the work the last one's end ended",
    {
      steps: [{ at: 1, call: "A", child: "c1" }, { processGone: 10 }, { at: 12, running: "c1" }],
      returned: [true, true, true],
      calls: { A: "in_progress" },
      states: { c1: { startedAt: 1, state: "running" } },
    },
  ],
  [
    "work a process's end of no known time ended runs again by no record",
    {
      steps: [{ at: 1, call: "A", child: "c1" }, "processGone", { at: 99, running: "c1" }],
      returned: [true, true, false],
      calls: { A: "incomplete" },
      states: { c1: { startedAt: 1, state: "incomplete" } },
    },
  ],
  [
    "a child a record of the ended process starts, read after its end, ends at once and stays ended",
    {
      steps: [{ processGone: 10 }, { at: 5, call: "A", child: "c1" }, { at: 6, running: "c1" }],
      returned: [false, true, false],
      calls: { A: "incomplete" },
      states: { c1: { startedAt: 5, state: "incomplete" } },
    },
  ],
  [
    "a job a record of the ended process starts ends at once, and one of the next process runs",
    {
      steps: [
        { processGone: 10 },
        { at: 5, call: "J", job: "j1" },
        { at: 12, call: "K", job: "j2" },
      ],
      returned: [false, true, true],
      calls: { J: "incomplete", K: "in_progress" },
      states: {
        j1: { startedAt: 5, state: "incomplete" },
        j2: { startedAt: 12, state: "running" },
      },
    },
  ],
  [
    "a clear forgets the end of the process, so work it starts after runs",
    {
      steps: [{ processGone: 10 }, "clear", { at: 5, call: "A", child: "c1" }],
      returned: [false, false, true],
      calls: { A: "in_progress" },
      states: { c1: { startedAt: 5, state: "running" } },
    },
  ],
  [
    "after two ends of the process, a start dated between them, or exactly at the newest, ends at once",
    {
      steps: [
        { processGone: 10 },
        { processGone: 20 },
        { at: 15, call: "A", child: "c1" },
        { at: 20, call: "J", job: "j1" },
        { at: 21, call: "K", job: "j2" },
      ],
      returned: [false, false, true, true, true],
      calls: { A: "incomplete", J: "incomplete", K: "in_progress" },
      states: {
        c1: { startedAt: 15, state: "incomplete" },
        j1: { startedAt: 20, state: "incomplete" },
        j2: { startedAt: 21, state: "running" },
      },
    },
  ],
  [
    "a record of the ended process that says work ran gives it its start, and a recorded end then its end",
    {
      steps: [
        { processGone: 10 },
        { at: 3, call: "A", child: "c1", state: "pending" },
        { at: 4, running: "c1" },
        { at: 6, ended: "c1", state: "completed" },
      ],
      returned: [false, true, false, true],
      calls: { A: "completed" },
      states: { c1: { endedAt: 6, startedAt: 4, state: "completed" } },
    },
  ],
  [
    "a pending child runs by its own record dated before the record of the call that started it",
    {
      steps: [
        { at: 10, call: "A", child: "c1", state: "pending" },
        { at: 9, running: "c1" },
      ],
      returned: [true, true],
      calls: { A: "in_progress" },
      states: { c1: { startedAt: 9, state: "running" } },
    },
  ],
  [
    "work whose id the module no longer remembers holds its call in progress until the process ends",
    {
      limit: 1,
      steps: [
        { at: 1, call: "F", child: "first" },
        ...PAST_MEMORY,
        { at: 2, ended: "first", state: "completed" },
      ],
      calls: { F: "in_progress", S: "in_progress" },
      states: { first: undefined },
      kept: ["s4096"],
      omitted: 4_097,
      runningOmitted: 4_097,
    },
  ],
  [
    "work whose id the module no longer remembers ends incomplete with the process",
    {
      limit: 1,
      steps: [{ at: 1, call: "F", child: "first" }, ...PAST_MEMORY, "processGone"],
      calls: { F: "incomplete", S: "incomplete" },
      kept: ["s4096"],
      omitted: 4_097,
      runningOmitted: 0,
    },
  ],
  [
    "a call whose work the module no longer remembers ended with the process has no end time, though the work it holds by id ended at a known time",
    {
      limit: 1,
      steps: [
        { at: 1, call: "F", child: "first" },
        ...PAST_MEMORY,
        { at: 2, call: "F", job: "jf" },
        { at: 3, ended: "jf", state: "completed" },
        "processGone",
      ],
      calls: { F: "incomplete" },
      states: { first: undefined, jf: { endedAt: 3, startedAt: 2, state: "completed" } },
      ends: { F: undefined },
      kept: ["s4096"],
      omitted: 4_097,
    },
  ],
  [
    "a link to a thread the session did not start is refused, one to a child it started, kept or forgotten, is made, and a call that only links started no work",
    {
      limit: 1,
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "B", child: "c2" },
        { at: 3, call: "J", job: "j1" },
        { linked: "c2" },
        { linked: "c1" },
        { linked: "elsewhere" },
        { linked: "j1" },
      ],
      returned: [true, true, true, true, true, false, false],
      calls: { A: "in_progress", B: "in_progress", L: undefined },
      kept: ["c2"],
      omitted: 1,
      runningOmitted: 1,
      moved: [["A"], ["B"], ["J"]],
    },
  ],
  [
    "a clear forgets every child, job and count, names no call, and a child may be made again",
    {
      limit: 1,
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "B", child: "c2" },
        { at: 3, call: "J", job: "j1", owner: "c2" },
        "clear",
        "clear",
        { at: 7, call: "A", child: "c1" },
        { at: 8, ended: "c2", state: "completed" },
      ],
      returned: [true, true, true, true, false, true, false],
      calls: { A: "in_progress", B: undefined, J: undefined },
      states: { c2: undefined, j1: undefined },
      kept: ["c1"],
      moved: [["A"], ["B"], ["J"], ["A"]],
    },
  ],
  [
    "a call that resumes an ended child that idled runs it as that call's work from the resume, the call that started it keeps the end its run had and lists it no more, and both results are drawn again",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 10, call: "B", resumed: "c1" },
        { at: 20, ended: "c1", state: "completed" },
      ],
      returned: [true, true, true, true],
      calls: { A: "completed", B: "completed" },
      states: { c1: { endedAt: 20, startedAt: 10, state: "completed" } },
      under: { c1: "B" },
      moved: [["A"], ["A"], ["B", "A"], ["B"]],
      ends: { A: 5, B: 20 },
      listed: { A: [["c1"], []], B: [["c1"], ["c1"]] },
    },
  ],
  [
    "a call lists each child it started that runs under it again, a link lists a child it did not start, and a second resume moves the listing on",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 1, call: "A", child: "c2" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 6, ended: "c2", state: "completed" },
        { at: 7, running: "c2" },
        { at: 10, call: "B", resumed: "c1" },
        { at: 20, ended: "c1", state: "completed" },
        { at: 30, call: "C", resumed: "c1" },
      ],
      calls: { A: "in_progress", B: "completed", C: "in_progress", L: undefined },
      under: { c1: "C", c2: "A" },
      listed: {
        A: [["c1", "c2"], ["c2"]],
        B: [["c1"], []],
        C: [["c1"], ["c1"]],
        L: [
          ["c1", "c2"],
          ["c1", "c2"],
        ],
      },
    },
  ],
  [
    "a resumed child runs while its new call is in progress",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 10, call: "B", resumed: "c1" },
      ],
      calls: { A: "completed", B: "in_progress" },
      states: { c1: { startedAt: 10, state: "running" } },
      open: ["c1"],
      ends: { A: 5, B: undefined },
    },
  ],
  [
    "a resume of a child that runs, of the call it runs under, of older news, of an unknown id or of a job moves nothing",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "B", resumed: "c1" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 6, call: "A", resumed: "c1" },
        { at: 4, call: "B", resumed: "c1" },
        { at: 7, call: "B", resumed: "x" },
        { at: 1, call: "J", job: "j1" },
        { at: 2, ended: "j1", state: "completed" },
        { at: 8, call: "B", resumed: "j1" },
      ],
      returned: [true, false, true, false, false, false, true, true, false],
      calls: { A: "completed", B: undefined, J: "completed" },
      states: { c1: { endedAt: 5, startedAt: 1, state: "completed" } },
      under: { c1: "A" },
    },
  ],
  [
    "a resume dated at or before the process's end leaves the child incomplete under the resuming call, and a later one runs it",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 3, ended: "c1", state: "completed" },
        { processGone: 10 },
        { at: 5, call: "B", resumed: "c1" },
        { at: 12, call: "C", resumed: "c1" },
      ],
      returned: [true, true, false, true, true],
      calls: { A: "completed", B: "incomplete", C: "in_progress" },
      states: { c1: { startedAt: 12, state: "running" } },
      under: { c1: "C" },
      ends: { A: 3, B: undefined, C: undefined },
    },
  ],
  [
    "a call's work ended at the newest end of it, in whatever order its ends are read, and a call whose work ran again and ended with the process at no known time has no end time",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, call: "A", job: "j1" },
        { at: 9, ended: "j1", state: "completed" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 1, call: "B", child: "c2" },
        { at: 4, ended: "c2", state: "completed" },
        { at: 8, running: "c2" },
        "processGone",
      ],
      calls: { A: "completed", B: "incomplete" },
      ends: { A: 9, B: undefined },
    },
  ],
  [
    "a call one of whose children ended with the process at no known time has no end time, whether a recorded end of another came before the process's end or after it",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 1, call: "A", child: "c2" },
        { at: 1, call: "B", child: "c3" },
        { at: 1, call: "B", child: "c4" },
        { at: 9, ended: "c3", state: "completed" },
        "processGone",
        { at: 9, ended: "c1", state: "completed" },
      ],
      calls: { A: "incomplete", B: "incomplete" },
      states: {
        c1: { endedAt: 9, startedAt: 1, state: "completed" },
        c2: { startedAt: 1, state: "incomplete" },
      },
      ends: { A: undefined, B: undefined },
    },
  ],
  [
    "a resumed child forgotten past the limit keeps the end its first call had, and its run under the resuming call ends with the process",
    {
      limit: 1,
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, ended: "c1", state: "completed" },
        { at: 3, call: "B", resumed: "c1" },
        { at: 4, call: "C", child: "c2" },
        { processGone: 10 },
      ],
      returned: [true, true, true, true, true],
      calls: { A: "completed", B: "incomplete", C: "incomplete" },
      states: { c1: { startedAt: 3, state: "incomplete" } },
      kept: ["c2"],
      omitted: 1,
    },
  ],
  [
    "past the bound of calls, the module lets go of a call whose child a later call resumed, as of one whose work it forgot, and keeps the resuming call",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 2, ended: "c1", state: "completed" },
        { at: 3, call: "B", resumed: "c1" },
        { at: 4, ended: "c1", state: "completed" },
        ...Array.from({ length: 4_095 }, (_, index) => ({ call: `J${index}`, job: `j${index}` })),
      ],
      calls: { A: undefined, B: "completed" },
      listed: { A: [["c1"], []], B: [["c1"], ["c1"]] },
    },
  ],
];

describe("the state of a session's work, from its lifecycle events", () => {
  test.each(ROWS)("%s", (_name, row) => {
    const moved: string[][] = [];
    const work = new AgentWork<Facts>({
      callsMoved: (calls) => void moved.push([...calls]),
      ...(row.limit === undefined ? {} : { limit: row.limit }),
    });
    const returned = row.steps.map((step) => apply(work, step));
    const actual = {
      calls: Object.fromEntries(
        Object.keys(row.calls).map((call) => [call, work.callStatus(call)])
      ),
      omitted: work.omitted,
      runningOmitted: work.runningOmitted,
      ...(row.states === undefined
        ? {}
        : {
            states: Object.fromEntries(Object.keys(row.states).map((id) => [id, work.state(id)])),
          }),
      ...(row.kept === undefined ? {} : { kept: work.children().map((child) => child.id) }),
      ...(row.under === undefined
        ? {}
        : {
            under: Object.fromEntries(
              work
                .children()
                .filter((child) => Object.hasOwn(row.under ?? {}, child.id))
                .map((child) => [child.id, child.toolCallId])
            ),
          }),
      ...(row.ends === undefined
        ? {}
        : {
            ends: Object.fromEntries(
              Object.keys(row.ends).map((call) => [call, work.callEndedAt(call)])
            ),
          }),
      ...(row.listed === undefined
        ? {}
        : {
            listed: Object.fromEntries(
              Object.entries(row.listed).map(([call, [names]]) => [
                call,
                [names, work.listedChildren(call, names)],
              ])
            ),
          }),
      ...(row.open === undefined ? {} : { open: work.open() }),
      ...(row.returned === undefined ? {} : { returned }),
      ...(row.moved === undefined ? {} : { moved }),
    };
    expect<unknown>(actual).toEqual({
      calls: row.calls,
      omitted: row.omitted ?? 0,
      runningOmitted: row.runningOmitted ?? 0,
      ...(row.states === undefined ? {} : { states: row.states }),
      ...(row.kept === undefined ? {} : { kept: row.kept }),
      ...(row.under === undefined ? {} : { under: row.under }),
      ...(row.ends === undefined ? {} : { ends: row.ends }),
      ...(row.listed === undefined ? {} : { listed: row.listed }),
      ...(row.open === undefined ? {} : { open: row.open }),
      ...(row.returned === undefined ? {} : { returned: row.returned }),
      ...(row.moved === undefined ? {} : { moved: row.moved }),
    });
  });

  test("the module lets the adapter go of what it holds for each child it forgets, and keeps the facts of the rest", () => {
    const forgotten: string[] = [];
    const work = new AgentWork<Facts>({
      forget: (id, facts) => void forgotten.push(`${id}:${facts.title}`),
      limit: 1,
    });
    work.child("c1", "A", () => ({ title: "first" }));
    work.child("c2", "B", () => ({ title: "second" }));
    expect(forgotten).toEqual(["c1:first"]);
    expect([work.facts("c1"), work.facts("c2")]).toEqual([undefined, { title: "second" }]);
    expect(work.children()).toEqual([
      { facts: { title: "second" }, id: "c2", state: "running", toolCallId: "B" },
    ]);
  });

  test("a scoped process end reaches late descendants but no unrelated work", () => {
    const work = new AgentWork<Facts>();
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.child("other", "O", () => ({ title: "other" }), { at: 2 });
    work.processGone(20, "parent");
    work.child("nested", "N", () => ({ title: "nested" }), { at: 3, scope: ["parent"] });
    work.child("deep", "D", () => ({ title: "deep" }), { at: 4, scope: ["parent", "nested"] });
    work.running("nested", 10);
    expect(["P", "O", "N", "D"].map((id) => work.callStatus(id))).toEqual([
      "in_progress",
      "in_progress",
      "incomplete",
      "incomplete",
    ]);
    work.child("new", "F", () => ({ title: "new" }), { at: 30, scope: ["parent"] });
    expect(work.callStatus("F")).toBe("in_progress");
  });

  test("a take-up ends the missing work the serving process never saw start, and the work below it read then or later, and leaves the work it saw start and a listed child's descendants", () => {
    const work = new AgentWork<Facts>();
    work.child("kept", "K", () => ({ title: "kept" }), { at: 1 });
    work.child("lost", "L", () => ({ title: "lost" }), { at: 2 });
    work.child("known", "A", () => ({ title: "known" }), { at: 3, scope: ["lost"] });
    work.child("safe", "S", () => ({ title: "safe" }), { at: 4, scope: ["kept"] });
    work.child("seen", "V", () => ({ title: "seen" }), { at: 6 });
    work.takeUp(["kept"], 20, (_ids, rootCall) => rootCall === "V");
    work.child("late", "N", () => ({ title: "late" }), { at: 3, scope: ["lost"] });
    work.running("late", 10);
    expect(["K", "L", "N", "A", "S", "V"].map((id) => work.callStatus(id))).toEqual([
      "in_progress",
      "incomplete",
      "incomplete",
      "incomplete",
      "in_progress",
      "in_progress",
    ]);
    work.child("earlier", "E", () => ({ title: "earlier" }), { at: 5 });
    work.child("later", "F", () => ({ title: "later" }), { at: 25 });
    expect([work.callStatus("E"), work.callStatus("F")]).toEqual(["incomplete", "in_progress"]);
    work.running("late", 30);
    expect(work.callStatus("N")).toBe("in_progress");
    work.clear();
    work.child("late", "N", () => ({ title: "late" }), { at: 3 });
    expect(work.callStatus("N")).toBe("in_progress");
  });

  test("a take-up leaves pending and undated work under a call the serving process saw start, whatever its date, and ends the rest", () => {
    const work = new AgentWork<Facts>();
    work.child("old", "O", () => ({ title: "old" }), { at: 5, state: "pending" });
    work.child("new", "N", () => ({ title: "new" }), { at: 1, state: "pending" });
    work.child("blank", "B", () => ({ title: "blank" }), { state: "pending" });
    work.jobStarted("job", "J");
    work.takeUp([], 20, (_ids, rootCall) => rootCall !== "O");
    expect(["O", "N", "B", "J"].map((call) => work.callStatus(call))).toEqual([
      "incomplete",
      "in_progress",
      "in_progress",
      "in_progress",
    ]);
  });

  test("a run an event starts again after its end has the event's start, and no end of a process before keeps it ended", () => {
    const work = new AgentWork<Facts>();
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.ended("kid", { at: 5, state: "completed" });
    work.processGone(6);
    work.restarted("kid", 8);
    expect([work.state("kid"), work.callStatus("K")]).toEqual([
      { startedAt: 8, state: "running" },
      "in_progress",
    ]);
    work.ended("kid", { at: 9, state: "completed" });
    expect(work.result("K", { status: "completed" })).toEqual({ endedAt: 9, status: "completed" });
  });

  test("a child's recorded completion is no process end for its background child", () => {
    const work = new AgentWork<Facts>();
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.child("nested", "N", () => ({ title: "nested" }), { at: 2, scope: ["parent"] });
    work.ended("parent", { at: 3, state: "completed" });
    expect(work.callStatus("N")).toBe("in_progress");
    work.processGone(4, "parent");
    expect(work.callStatus("N")).toBe("incomplete");
  });

  test("a scoped branch clear removes its old job and omitted children, leaving a sibling and the process boundary", () => {
    const work = new AgentWork<Facts>({ limit: 2 });
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.child("sibling", "S", () => ({ title: "sibling" }), { at: 2 });
    work.jobStarted("old", "J", { at: 3, scope: ["parent"] });
    work.child("nested", "N", () => ({ title: "nested" }), { at: 4, scope: ["parent"] });
    work.processGone(10, "parent");
    work.clear("parent");
    expect([work.callStatus("J"), work.callStatus("N"), work.state("sibling")?.state]).toEqual([
      undefined,
      undefined,
      "running",
    ]);
    expect([work.omitted, work.runningOmitted]).toEqual([1, 1]);
    work.jobStarted("new", "F", { at: 5, scope: ["parent"] });
    expect(work.callStatus("F")).toBe("incomplete");
  });

  test("scoped replacement removes omitted counts after child ids and ended calls pass memory, preserving a sibling scope", () => {
    const work = new AgentWork<Facts>({ limit: 2 });
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.child("sibling", "S", () => ({ title: "sibling" }), { at: 2 });
    for (let index = 0; index < 4_100; index += 1) {
      const id = `old${index}`;
      work.child(id, `C${index}`, () => ({ title: id }), { at: 3, scope: ["parent"] });
      work.ended(id, { at: 4, state: "completed" });
    }
    work.child("safe", "Safe", () => ({ title: "safe" }), { at: 5, scope: ["sibling"] });
    work.child("running", "Run", () => ({ title: "running" }), { at: 6, scope: ["parent"] });
    work.child("more", "More", () => ({ title: "more" }), { at: 7, scope: ["sibling"] });
    work.clear("parent");
    expect([work.omitted, work.runningOmitted]).toEqual([3, 3]);
    expect(work.callStatus("Safe")).toBe("in_progress");
    expect(work.callStatus("Run")).toBeUndefined();
  });

  test("past the bound of scopes a forgotten child's count moves to its parent scope, so a move of that parent's file still takes it out, and a kept sibling's count stays its own", () => {
    const work = new AgentWork<Facts>({ limit: 3 });
    work.child("A", "PA", () => ({ title: "A" }), { at: 1 });
    work.child("S", "PS", () => ({ title: "S" }), { at: 2 });
    work.child("y", "Y", () => ({ title: "y" }), { at: 3, scope: ["S"] });
    work.ended("y", { at: 4, state: "completed" });
    for (let index = 0; index < 4_100; index += 1) {
      const id = `a${index}`;
      work.child(id, `CA${index}`, () => ({ title: id }), { at: 5, scope: ["A"] });
      work.ended(id, { at: 6, state: "completed" });
      work.child(`x${index}`, `CX${index}`, () => ({ title: "x" }), { at: 7, scope: ["A", id] });
      work.ended(`x${index}`, { at: 8, state: "completed" });
    }
    expect([work.omitted, work.runningOmitted]).toEqual([8_200, 0]);
    work.clear("A");
    expect([work.omitted, work.runningOmitted]).toEqual([1, 0]);
    work.clear("S");
    expect(work.omitted).toBe(0);
  });

  test("a child's process end ends its running children whose ids passed memory and counts them out of the running left out, leaving a sibling's", () => {
    const work = new AgentWork<Facts>({ limit: 1 });
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.child("sibling", "S", () => ({ title: "sibling" }), { at: 2 });
    for (let index = 0; index < 4_100; index += 1) {
      work.child(`run${index}`, "N", () => ({ title: "run" }), { at: 3, scope: ["parent"] });
    }
    work.child("safe", "Safe", () => ({ title: "safe" }), { at: 4, scope: ["sibling"] });
    expect([work.omitted, work.runningOmitted]).toEqual([4_102, 4_102]);
    work.processGone(10, "parent");
    expect([work.omitted, work.runningOmitted]).toEqual([4_102, 2]);
    expect(["N", "Safe", "P"].map((call) => work.callStatus(call))).toEqual([
      "incomplete",
      "in_progress",
      "in_progress",
    ]);
  });

  test("past the bound of process ends a kept child's end stays, so a late read of its file runs nothing that process ran", () => {
    const work = new AgentWork<Facts>();
    work.child("kept", "K", () => ({ title: "kept" }), { at: 1 });
    work.processGone(10, "kept");
    for (let index = 0; index < 4_100; index += 1) work.processGone(10, `gone${index}`);
    work.child("late", "L", () => ({ title: "late" }), { at: 5, scope: ["kept"] });
    expect(work.state("late")?.state).toBe("incomplete");
  });

  test("the open scopes are worked out once for each change of the work, so a pass over unchanged work walks none of it", () => {
    const work = new AgentWork<Facts>();
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.jobStarted("job", "J", { at: 2, scope: ["parent"] });
    const open = work.openScopes();
    expect([...open]).toEqual(["parent"]);
    expect(work.openScopes()).toBe(open);
    work.ended("job", { at: 3, state: "completed" });
    expect([...work.openScopes()]).toEqual([]);
  });

  test("a process end that ends only work whose ids passed memory leaves no scope open", () => {
    const work = new AgentWork<Facts>({ limit: 1 });
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    for (let index = 0; index < 4_100; index += 1) {
      work.child(`run${index}`, "N", () => ({ title: "run" }), { at: 3, scope: ["parent"] });
    }
    for (let index = 0; index < 4_100; index += 1) {
      work.ended(`run${index}`, { at: 4, state: "completed" });
    }
    expect([...work.openScopes()]).toEqual(["parent"]);
    work.processGone(10, "parent");
    expect([...work.openScopes()]).toEqual([]);
  });
});

describe("the status and end of a call's result", () => {
  const own: AgentWorkResult = { endedAt: 5, status: "completed" };
  // Each row reads the result of the call `A`.
  const rows: readonly (readonly [string, readonly Step[], AgentWorkResult])[] = [
    [
      "a call that started work takes its work's status and end, not its own record's end",
      [
        { at: 1, call: "A", child: "c1" },
        { at: 20, ended: "c1", state: "failed" },
      ],
      { endedAt: 20, status: "failed" },
    ],
    [
      "a call whose work still runs has no end",
      [{ at: 1, call: "A", child: "c1" }],
      { status: "in_progress" },
    ],
    [
      "a call whose work the process's end ended has no known end",
      [{ at: 1, call: "A", child: "c1" }, "processGone"],
      { status: "incomplete" },
    ],
    [
      "a call that started no work keeps its own status and end",
      [{ at: 1, call: "B", child: "c1" }],
      own,
    ],
  ];

  test.each(rows)("%s", (_name, steps, expected) => {
    const work = new AgentWork<Facts>();
    for (const step of steps) apply(work, step);
    expect(work.result("A", own)).toEqual(expected);
  });

  test("a call with no result reads incomplete once its turn ended only where its own status is open", () => {
    const statuses = [
      undefined,
      "pending",
      "in_progress",
      "completed",
      "failed",
      "incomplete",
    ] as const;
    expect(statuses.map((status) => settledCallStatus(status, true))).toEqual([
      "incomplete",
      "incomplete",
      "incomplete",
      "completed",
      "failed",
      "incomplete",
    ]);
    expect(statuses.map((status) => settledCallStatus(status, false))).toEqual([...statuses]);
  });

  test("a subagent's card reads a call by its work, else its own, and incomplete once the subagent ended with no result to it", () => {
    const work = new AgentWork<Facts>();
    work.jobStarted("j1", "J", { at: 1 });
    expect([
      cardCallStatus(work, "J", "completed", true, false),
      cardCallStatus(work, "J", "completed", true, true),
      cardCallStatus(work, "B", "failed", true, true),
      cardCallStatus(work, "B", "in_progress", true, true),
      cardCallStatus(work, "B", "in_progress", false, false),
      cardCallStatus(work, "B", "in_progress", false, true),
      cardCallStatus(work, "B", undefined, false, true),
    ]).toEqual([
      "in_progress",
      "in_progress",
      "failed",
      "in_progress",
      "in_progress",
      "incomplete",
      "incomplete",
    ]);
  });

  test("a subagent's card reads a call with no result to it as its page does, incomplete once the subagent ended, though the work the call started completed", () => {
    const work = new AgentWork<Facts>();
    work.child("c1", "K", () => ({ title: "nested" }), { at: 1 });
    work.ended("c1", { at: 2, state: "completed" });
    expect(work.callStatus("K")).toBe("completed");
    expect([
      cardCallStatus(work, "K", "in_progress", false, true),
      cardCallStatus(work, "K", undefined, false, true),
      cardCallStatus(work, "K", "in_progress", false, false),
      cardCallStatus(work, "K", "completed", true, true),
    ]).toEqual(["incomplete", "incomplete", "in_progress", "completed"]);
  });
});
