import { describe, expect, test } from "bun:test";

import type { AgentStreamToolStatus } from "@legion/contracts/agent-stream-tools";

import {
  AgentWork,
  type AgentWorkEnd,
  type AgentWorkResult,
  type AgentWorkState,
} from "./agent-work";
import { settledCallStatus } from "./call-status";

interface Facts {
  readonly title: string;
}

/** A session whose turns these rows do not follow: every child left out stays pinned. */
const NO_TURN = { turnStartedAt: () => undefined } as const;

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
      /** The record says a run of it started. */
      readonly ran?: boolean;
    }
  | { readonly linked: string }
  | { readonly resumed: string; readonly call: string; readonly at?: number }
  /** The runtime judged the completed child's run to have ended so. */
  | { readonly judged: string; readonly end: "failed" | "incomplete"; readonly at?: number }
  | "processGone"
  /** The process ended at this time. */
  | { readonly processGone: number }
  | "clear";

interface Row {
  readonly limit?: number;
  readonly steps: readonly Step[];
  /** Each step's answer: whether `child` kept a child, else the event's own answer. */
  readonly returned?: readonly unknown[];
  readonly calls: Readonly<Record<string, AgentStreamToolStatus | undefined>>;
  readonly states?: Readonly<Record<string, AgentWorkState | undefined>>;
  /** The call each kept child names in the frame: the one that started it. */
  readonly under?: Readonly<Record<string, string>>;
  /** When each call's work ended (`callEndedAt`). */
  readonly ends?: Readonly<Record<string, number | undefined>>;
  readonly kept?: readonly string[];
  readonly omitted?: number;
  readonly runningOmitted?: number;
  readonly open?: readonly string[];
  /** The calls each report of the change hook named, in order. */
  readonly moved?: readonly (readonly string[])[];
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
    const { at, message, ran, state } = step;
    return work.ended(step.ended, { at, message, ran, state });
  }
  if ("linked" in step) return work.linked(step.linked);
  if ("resumed" in step) return work.resumed(step.resumed, step.call, step.at);
  if ("processGone" in step) return work.processGone(step.processGone);
  return work.endJudged(step.judged, step.end, step.at);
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
    "work a record ended that the ended process ran again after reads incomplete at that process's end",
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
      states: { c1: { endedAt: 10, startedAt: 1, state: "incomplete" } },
    },
  ],
  [
    "work that ran on when the process ended ends with it and stays incomplete through an undated run of the ended process",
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
      states: { c1: { endedAt: 10, startedAt: 1, state: "incomplete" } },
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
    "a record of the ended process read after its end leaves the work it ended incomplete at that end",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { processGone: 10 },
        { at: 5, running: "c1" },
        { running: "c1" },
      ],
      returned: [true, true, false, false],
      calls: { A: "incomplete" },
      states: { c1: { endedAt: 10, startedAt: 1, state: "incomplete" } },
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
    "a child a record of the ended process starts, read after its end, ends at once at that end and stays ended",
    {
      steps: [{ processGone: 10 }, { at: 5, call: "A", child: "c1" }, { at: 6, running: "c1" }],
      returned: [false, true, false],
      calls: { A: "incomplete" },
      states: { c1: { endedAt: 10, startedAt: 5, state: "incomplete" } },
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
        j1: { endedAt: 10, startedAt: 5, state: "incomplete" },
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
        c1: { endedAt: 20, startedAt: 15, state: "incomplete" },
        j1: { endedAt: 20, startedAt: 20, state: "incomplete" },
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
    "a call that resumes an ended child that idled runs it as that call's work from the resume, the call that started it keeps the end its run had and stays the one its frame entry names, and only the resuming call is drawn again",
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
      under: { c1: "A" },
      moved: [["A"], ["A"], ["B"], ["B"]],
      ends: { A: 5, B: 20 },
    },
  ],
  [
    "a second resume moves the child's run on to the later call, and each call before keeps the end its run had",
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
      calls: { A: "in_progress", B: "completed", C: "in_progress" },
      under: { c1: "A", c2: "A" },
      ends: { A: undefined, B: 20, C: undefined },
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
    "a resume dated at or before the process's end leaves the child incomplete under the resuming call at that end, and a later one runs it",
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
      under: { c1: "A" },
      ends: { A: 3, B: 10, C: undefined },
    },
  ],
  [
    "a resume of a child that runs, dated at or before the end its records give the run later, went to the run that end ended, and the first one dated after that end takes the next run then",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 3, call: "B", resumed: "c1" },
        { at: 5, call: "C", resumed: "c1" },
        { at: 8, call: "D", resumed: "c1" },
        { at: 5, ended: "c1", state: "completed" },
      ],
      returned: [true, false, false, false, true],
      calls: { A: "completed", B: undefined, C: undefined, D: "in_progress" },
      states: { c1: { startedAt: 8, state: "running" } },
      under: { c1: "A" },
      ends: { A: 5, D: undefined },
    },
  ],
  [
    "a resume hands over no child a process's end ended before any record said it ran, and hands over one that ran before that end and one a record of its end says ran",
    {
      steps: [
        { at: 1, call: "A", child: "never", state: "pending" },
        { at: 1, call: "A", child: "cut" },
        { at: 1, call: "A", child: "said", state: "pending" },
        { processGone: 5 },
        { at: 3, ended: "said", ran: true, state: "completed" },
        { at: 10, call: "B", resumed: "never" },
        { at: 10, call: "C", resumed: "cut" },
        { at: 10, call: "D", resumed: "said" },
      ],
      returned: [true, true, true, true, true, false, true, true],
      calls: { A: "incomplete", B: undefined, C: "in_progress", D: "in_progress" },
      states: { never: { endedAt: 5, state: "incomplete" } },
      under: { cut: "A", never: "A", said: "A" },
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
    "a resumed child forgotten past the limit keeps the end its first call had, and its run under the resuming call ends at the process's end",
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
      states: { c1: { endedAt: 10, startedAt: 3, state: "incomplete" } },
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
    },
  ],
  [
    "a resume dated at the millisecond a child's run ended went to the run that end ended, whether it is read before that end or after it",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 1, call: "A", child: "c2" },
        { at: 5, call: "B", resumed: "c1" },
        { at: 5, ended: "c1", state: "incomplete" },
        { at: 5, ended: "c2", state: "incomplete" },
        { at: 5, call: "C", resumed: "c2" },
      ],
      returned: [true, true, false, true, true, false],
      calls: { A: "incomplete", B: undefined, C: undefined },
      states: {
        c1: { endedAt: 5, startedAt: 1, state: "incomplete" },
        c2: { endedAt: 5, startedAt: 1, state: "incomplete" },
      },
      under: { c1: "A", c2: "A" },
    },
  ],
  [
    "past the bound of resumes kept for all children together, the child kept longest lets go of its oldest, so its end runs no call, while another child's end runs the first of its own dated after that end",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 1, call: "A", child: "c2" },
        { at: 9, call: "B", resumed: "c1" },
        ...Array.from({ length: 4_096 }, (_, index) => ({
          at: 9,
          call: `C${index}`,
          resumed: "c2",
        })),
        { at: 5, ended: "c1", state: "completed" },
        { at: 5, ended: "c2", state: "completed" },
      ],
      calls: { A: "completed", B: undefined, C0: "in_progress", C1: undefined },
      states: {
        c1: { endedAt: 5, startedAt: 1, state: "completed" },
        c2: { startedAt: 9, state: "running" },
      },
      under: { c1: "A", c2: "A" },
    },
  ],
  [
    "a completed child its runtime judged stopped after its run reads incomplete at its old end, with its message",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 5, ended: "c1", message: "done", state: "completed" },
        { at: 7, end: "incomplete", judged: "c1" },
      ],
      returned: [true, true, true],
      calls: { A: "incomplete" },
      states: { c1: { endedAt: 5, message: "done", startedAt: 1, state: "incomplete" } },
    },
  ],
  [
    "a judgment of a child's run read after a later run of it started changes nothing",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 5, ended: "c1", state: "completed" },
        { at: 8, running: "c1" },
        { at: 9, end: "failed", judged: "c1" },
      ],
      returned: [true, true, true, false],
      calls: { A: "in_progress" },
      states: { c1: { startedAt: 1, state: "running" } },
    },
  ],
  [
    "a job of an earlier process kept apart under the id of a job that runs is no open work of its own",
    {
      steps: [
        { at: 5, call: "B", job: "bg" },
        { at: 1, call: "A", job: "bg" },
      ],
      calls: { A: "in_progress", B: "in_progress" },
      open: ["bg"],
    },
  ],
  [
    "a job of an earlier process read after the job that took its id counts once however often its start is read, and takes an end older than the new job",
    {
      steps: [
        { at: 5, call: "B", job: "bg" },
        { at: 1, call: "A", job: "bg" },
        { at: 1, call: "A", job: "bg" },
        { at: 2, ended: "bg", state: "completed" },
      ],
      returned: [true, true, false, true],
      calls: { A: "completed", B: "in_progress" },
      states: { bg: { startedAt: 5, state: "running" } },
    },
  ],
  [
    "a child's end ends the job of an earlier process it owns, kept apart, and not the job that took its id",
    {
      steps: [
        { at: 1, call: "A", child: "c1" },
        { at: 5, call: "K", job: "bg" },
        { at: 2, call: "J", job: "bg", owner: "c1" },
        { at: 10, ended: "c1", state: "completed" },
      ],
      calls: { A: "completed", J: "completed", K: "in_progress" },
      states: { bg: { startedAt: 5, state: "running" } },
    },
  ],
];

describe("the state of a session's work, from its lifecycle events", () => {
  test.each(ROWS)("%s", (_name, row) => {
    const moved: string[][] = [];
    const work = new AgentWork<Facts>({
      ...NO_TURN,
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
      ...(row.open === undefined ? {} : { open: row.open }),
      ...(row.returned === undefined ? {} : { returned: row.returned }),
      ...(row.moved === undefined ? {} : { moved: row.moved }),
    });
  });

  test("the module lets the adapter go of what it holds for each child it forgets, and keeps the facts of the rest", () => {
    const forgotten: string[] = [];
    const work = new AgentWork<Facts>({
      ...NO_TURN,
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

  test("a scoped process end ends the child itself and reaches late descendants, but no unrelated work", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.child("other", "O", () => ({ title: "other" }), { at: 2 });
    work.processGone(20, "parent");
    work.child("nested", "N", () => ({ title: "nested" }), { at: 3, scope: ["parent"] });
    work.child("deep", "D", () => ({ title: "deep" }), { at: 4, scope: ["parent", "nested"] });
    work.running("nested", 10);
    expect(["P", "O", "N", "D"].map((id) => work.callStatus(id))).toEqual([
      "incomplete",
      "in_progress",
      "incomplete",
      "incomplete",
    ]);
    work.child("new", "F", () => ({ title: "new" }), { at: 30, scope: ["parent"] });
    expect(work.callStatus("F")).toBe("in_progress");
  });

  test("a child's own process end ends the child and the work below it at that end, a late read's work too, but no child whose state is newer news, and an end its own record gives, before or after it, replaces it", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.child("grand", "G", () => ({ title: "grand" }), { at: 2, scope: ["kid"] });
    work.jobStarted("job", "J", { at: 3, scope: ["kid"] });
    work.child("late", "L", () => ({ title: "late" }), { at: 20 });
    work.processGone(10, "kid");
    work.processGone(15, "late");
    work.child("read", "R", () => ({ title: "read" }), { at: 5, scope: ["kid"] });
    expect(["kid", "grand", "job", "read", "late"].map((id) => work.state(id))).toEqual([
      { endedAt: 10, startedAt: 1, state: "incomplete" },
      { endedAt: 10, startedAt: 2, state: "incomplete" },
      { endedAt: 10, startedAt: 3, state: "incomplete" },
      { endedAt: 10, startedAt: 5, state: "incomplete" },
      { startedAt: 20, state: "running" },
    ]);
    work.ended("kid", { at: 12, state: "completed" });
    work.ended("read", { at: 7, state: "completed" });
    expect([work.state("kid"), work.state("read")]).toEqual([
      { endedAt: 12, startedAt: 1, state: "completed" },
      { endedAt: 7, startedAt: 5, state: "completed" },
    ]);
  });

  test("a record that says a child runs but not since when gives it no start, and is still older news than its end", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("kid", "K", () => ({ title: "kid" }), { at: 5, startKnown: false });
    work.child("wait", "W", () => ({ title: "wait" }), { at: 5, state: "pending" });
    work.running("wait", 6, { startKnown: false });
    expect([work.state("kid"), work.state("wait")]).toEqual([
      { state: "running" },
      { state: "running" },
    ]);
    work.ended("kid", { at: 8, state: "completed" });
    work.running("kid", 7, { startKnown: false });
    expect(work.state("kid")).toEqual({ endedAt: 8, state: "completed" });
  });

  test("a child's own session's first record dates its first run, in place of a start an event gave, once a pending child runs, and never a later run", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("kid", "K", () => ({ title: "kid" }), { at: 7 });
    work.child("wait", "W", () => ({ title: "wait" }), { at: 1, state: "pending" });
    work.child("again", "A", () => ({ title: "again" }), { at: 2 });
    work.ended("again", { at: 3, state: "completed" });
    work.restarted("again", 9);
    work.opened("kid", 4);
    work.opened("wait", 5);
    work.opened("again", 6);
    expect(["kid", "wait", "again"].map((id) => work.state(id)?.startedAt)).toEqual([
      4,
      undefined,
      9,
    ]);
    work.running("wait", 8);
    expect(work.state("wait")?.startedAt).toBe(5);
  });

  test("a run an event starts takes its child's own session's first record as its start where that record was read, before the event or after it, but for a later run", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    for (const id of ["before", "after", "later"]) {
      work.child(id, id, () => ({ title: id }), { at: 1, state: "pending" });
    }
    work.opened("before", 4);
    work.restarted("before", 6);
    work.restarted("after", 6);
    work.opened("after", 4);
    work.opened("later", 4);
    work.restarted("later", 6);
    work.ended("later", { at: 7, state: "completed" });
    work.restarted("later", 9);
    expect(["before", "after", "later"].map((id) => work.state(id)?.startedAt)).toEqual([4, 4, 9]);
  });

  test("a take-up ends the missing work the serving process never saw start, and the work below it read then or later, and leaves the work it saw start and a listed child's descendants", () => {
    const work = new AgentWork<Facts>(NO_TURN);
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
    const work = new AgentWork<Facts>(NO_TURN);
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

  test("a take-up that ends a child leaves the work below it the serving process saw start, read then or later, and ends the rest", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("A", "T", () => ({ title: "A" }), { at: 1 });
    work.child("H", "G", () => ({ title: "H" }), { at: 5, scope: ["A"] });
    work.child("X", "X", () => ({ title: "X" }), { at: 6, scope: ["A"] });
    work.recorded(10);
    work.takeUp([], 20, (ids) => ids.includes("H"));
    const taken = ["A", "H", "X"].map((id) => work.state(id));
    work.jobStarted("bg", "J", { at: 8, scope: ["A", "H"] });
    work.jobStarted("late", "L", { at: 9, scope: ["A"] });
    expect([taken, work.state("bg"), work.state("late")]).toEqual([
      [
        { endedAt: 10, startedAt: 1, state: "incomplete" },
        { startedAt: 5, state: "running" },
        { endedAt: 10, startedAt: 6, state: "incomplete" },
      ],
      { startedAt: 8, state: "running" },
      { endedAt: 10, startedAt: 9, state: "incomplete" },
    ]);
  });

  test("a run an event starts again after its end has the event's start, and no end of a process before keeps it ended", () => {
    const work = new AgentWork<Facts>(NO_TURN);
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
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.child("nested", "N", () => ({ title: "nested" }), { at: 2, scope: ["parent"] });
    work.ended("parent", { at: 3, state: "completed" });
    expect(work.callStatus("N")).toBe("in_progress");
    work.processGone(4, "parent");
    expect(work.callStatus("N")).toBe("incomplete");
  });

  test("a scoped branch clear removes its old job and omitted children, leaving a sibling and the process boundary", () => {
    const work = new AgentWork<Facts>({ ...NO_TURN, limit: 2 });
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
    expect([work.omitted, work.runningOmitted]).toEqual([1, 0]);
    work.jobStarted("new", "F", { at: 5, scope: ["parent"] });
    expect(work.callStatus("F")).toBe("incomplete");
  });

  test("work a child's records name before the first of two ends of its process ends at that first end, also where a clear of those records reads it again", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    const grand = () =>
      work.child("grand", "G", () => ({ title: "grand" }), {
        at: 3,
        scope: ["kid"],
        state: "pending",
      });
    grand();
    work.jobsCancelled(6);
    work.processGone(8, "kid");
    const before = work.state("grand");
    work.clear("kid");
    grand();
    expect([before, work.state("grand")]).toEqual([
      { endedAt: 6, state: "incomplete" },
      { endedAt: 6, state: "incomplete" },
    ]);
  });

  test("scoped replacement removes omitted counts after child ids and ended calls pass memory, preserving a sibling scope", () => {
    const work = new AgentWork<Facts>({ ...NO_TURN, limit: 2 });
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
    const work = new AgentWork<Facts>({ ...NO_TURN, limit: 3 });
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
    const work = new AgentWork<Facts>({ ...NO_TURN, limit: 1 });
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
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("kept", "K", () => ({ title: "kept" }), { at: 1 });
    work.processGone(10, "kept");
    for (let index = 0; index < 4_100; index += 1) work.processGone(10, `gone${index}`);
    work.child("late", "L", () => ({ title: "late" }), { at: 5, scope: ["kept"] });
    expect(work.state("late")?.state).toBe("incomplete");
  });

  test("the open scopes are worked out once for each change of the work, so a pass over unchanged work walks none of it", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("parent", "P", () => ({ title: "parent" }), { at: 1 });
    work.jobStarted("job", "J", { at: 2, scope: ["parent"] });
    const open = work.openScopes();
    expect([...open]).toEqual(["parent"]);
    expect(work.openScopes()).toBe(open);
    work.ended("job", { at: 3, state: "completed" });
    expect([...work.openScopes()]).toEqual([]);
  });

  test("a process end that ends only work whose ids passed memory leaves no scope open", () => {
    const work = new AgentWork<Facts>({ ...NO_TURN, limit: 1 });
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

  test("a take-up that lists a job's id leaves the job that holds it and ends an earlier process's job kept apart under it", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.jobStarted("bg", "B", { at: 5 });
    work.jobStarted("bg", "A", { at: 1 });
    work.takeUp(["bg"], 10, () => false);
    expect([work.callStatus("A"), work.callStatus("B")]).toEqual(["incomplete", "in_progress"]);
  });

  /** The process serving the session began its serving at 100, and served it in none before. */
  const SERVING_AT_100 = { ...NO_TURN, served: () => ({ earlier: [], start: 100 }) };

  test("a take-up after a read again ends an earlier process's job at the newest record before the serving's start, a record of the serving's own counting for neither", () => {
    const work = new AgentWork<Facts>(SERVING_AT_100);
    work.jobStarted("bg_1", "b0", { at: 1 });
    work.recorded(50);
    work.takeUp([], 100, () => false);
    const first = work.state("bg_1");
    work.clear();
    work.jobStarted("bg_1", "b0", { at: 1 });
    work.recorded(150);
    work.takeUp([], 200, () => false);
    expect([first, work.state("bg_1")]).toEqual([
      { endedAt: 50, startedAt: 1, state: "incomplete" },
      { endedAt: 50, startedAt: 1, state: "incomplete" },
    ]);
  });

  test("an earlier process's record read before or after the take-up, newer than the newest it had, moves the ends it gave on, never back, and a record of this process moves none, also after a read again", () => {
    const work = new AgentWork<Facts>(SERVING_AT_100);
    work.jobStarted("bg", "B", { at: 1 });
    work.child("kid", "K", () => ({ title: "kid" }), { at: 2 });
    work.recorded(12);
    work.recorded(10);
    work.takeUp([], 100, () => false);
    const ends = () => [work.state("bg")?.endedAt, work.state("kid")?.endedAt];
    const taken = ends();
    work.recorded(30);
    work.recorded(20);
    work.recorded(150);
    const moved = ends();
    work.clear();
    work.jobStarted("bg", "B", { at: 1 });
    work.recorded(160);
    work.takeUp([], 200, () => false);
    expect([taken, moved, work.state("bg")?.endedAt]).toEqual([[12, 12], [30, 30], 30]);
  });

  test("an earlier process's open job whose id a later job takes ends at the newest record before the serving's start, live and in a read again", () => {
    const work = new AgentWork<Facts>(SERVING_AT_100);
    const served = (_ids: readonly string[], rootCall: string | undefined) => rootCall === "b1";
    const calls = () => [work.result("b0", { status: "completed" }), work.callStatus("b1")];
    work.jobStarted("bg_1", "b0", { at: 1 });
    work.recorded(50);
    work.takeUp([], 100, served);
    work.jobStarted("bg_1", "b1", { at: 110 });
    const live = calls();
    work.clear();
    work.jobStarted("bg_1", "b0", { at: 1 });
    work.jobStarted("bg_1", "b1", { at: 110 });
    work.recorded(150);
    work.takeUp(["bg_1"], 200, served);
    expect([live, calls()]).toEqual([
      [{ endedAt: 50, status: "incomplete" }, "in_progress"],
      [{ endedAt: 50, status: "incomplete" }, "in_progress"],
    ]);
  });

  test("a job of an earlier process read late from its child's file ends at that process's newest record, not at its own start", () => {
    const work = new AgentWork<Facts>(SERVING_AT_100);
    work.child("p1", "T", () => ({ title: "p1" }), { at: 1 });
    work.recorded(50);
    work.takeUp([], 100, () => false);
    work.jobStarted("bg_1", "c1", { at: 10, scope: ["p1"] });
    expect(work.state("bg_1")).toEqual({ endedAt: 50, startedAt: 10, state: "incomplete" });
  });

  test("a reader made later in the serving, from the same records, ends a replaced job and a job read late at the newest record before the serving's start", () => {
    const work = new AgentWork<Facts>(SERVING_AT_100);
    work.recorded(50);
    work.recorded(150);
    work.jobStarted("bg_1", "b0", { at: 1 });
    work.jobStarted("bg_1", "b1", { at: 110 });
    work.takeUp(["bg_1"], 200, (_ids, rootCall) => rootCall === "b1");
    work.jobStarted("bg_2", "b2", { at: 20 });
    expect([work.callEndedAt("b0"), work.state("bg_2")]).toEqual([
      50,
      { endedAt: 50, startedAt: 20, state: "incomplete" },
    ]);
  });

  test("a child waiting on its running grandchild when the earlier process was killed ends with it at the newest record of any of the session's files, not at its own pause", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("p1", "T", () => ({ title: "p1" }), { at: 0 });
    work.recorded(0);
    work.takeUp([], 200, () => false);
    work.child("g1", "U", () => ({ title: "g1" }), { at: 5, scope: ["p1"] });
    work.recorded(10);
    work.dated("p1", 10);
    work.recorded(90);
    work.dated("g1", 90);
    expect([work.state("p1")?.endedAt, work.state("g1")?.endedAt]).toEqual([90, 90]);
  });

  test("a child's own record read after a take-up ended it moves its call's end with its own, and names that call for a redraw", () => {
    const moved: string[][] = [];
    const work = new AgentWork<Facts>({
      ...NO_TURN,
      callsMoved: (calls) => void moved.push([...calls]),
    });
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.recorded(10);
    work.takeUp([], 20, () => false);
    const before = moved.length;
    work.dated("kid", 30);
    expect([
      work.state("kid"),
      work.result("K", { status: "completed" }),
      moved.slice(before),
    ]).toEqual([
      { endedAt: 30, startedAt: 1, state: "incomplete" },
      { endedAt: 30, status: "incomplete" },
      [["K"]],
    ]);
  });

  test("a child's own end that replaces a process's end at another time, in the same state, moves its call's end and names that call for a redraw", () => {
    const moved: string[][] = [];
    const work = new AgentWork<Facts>({
      ...NO_TURN,
      callsMoved: (calls) => void moved.push([...calls]),
    });
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.running("kid", 1);
    work.processGone(10);
    const before = moved.length;
    work.ended("kid", { at: 15, ran: true, state: "incomplete" });
    expect([work.result("K", { status: "completed" }), moved.slice(before)]).toEqual([
      { endedAt: 15, status: "incomplete" },
      [["K"]],
    ]);
  });

  test("an exit the session's process recorded ends its open work then, a late read's work too, and moves an earlier take-up's ends on to it", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.jobStarted("a", "A", { at: 1 });
    work.processExited(20);
    work.jobStarted("late", "L", { at: 5 });
    const later = new AgentWork<Facts>(NO_TURN);
    later.jobStarted("b", "B", { at: 1 });
    later.recorded(10);
    later.takeUp([], 100, () => false);
    later.processExited(30);
    expect([work.state("a"), work.state("late"), later.state("b")?.endedAt]).toEqual([
      { endedAt: 20, startedAt: 1, state: "incomplete" },
      { endedAt: 20, startedAt: 5, state: "incomplete" },
      30,
    ]);
  });

  test("work a process end ends takes no take-up's end where a take-up at that time leaves it", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.processGone(20);
    work.recorded(15);
    work.takeUp(["late"], 20, () => false);
    work.jobStarted("late", "L", { at: 5 });
    expect(work.state("late")).toEqual({ endedAt: 20, startedAt: 5, state: "incomplete" });
  });

  test("a child left out past the limit that ended leaves the count the frame pins at the turn after the one that took its end, as a kept one leaves the frame, and one that runs stays in it", () => {
    let turn: number | undefined;
    const work = new AgentWork<Facts>({ limit: 1, turnStartedAt: () => turn });
    work.child("c1", "A", () => ({ title: "c1" }), { at: 1 });
    work.ended("c1", { at: 5, state: "completed" });
    work.child("c2", "B", () => ({ title: "c2" }), { at: 6 });
    work.child("c3", "C", () => ({ title: "c3" }), { at: 7 });
    expect([work.omitted, work.runningOmitted]).toEqual([2, 1]);
    turn = 3;
    expect(work.omitted).toBe(2);
    turn = 10;
    expect(work.omitted).toBe(1);
    work.ended("c2", { at: 12, state: "completed" });
    expect([work.omitted, work.runningOmitted]).toEqual([1, 0]);
    turn = 20;
    expect(work.omitted).toBe(0);
  });

  test("an earlier process's end at a known time dates the work it ended then, its call's end with it, so the next turn leaves a child it ended", () => {
    let turn: number | undefined;
    const work = new AgentWork<Facts>({ limit: 1, turnStartedAt: () => turn });
    work.processGone(99);
    work.child("kid", "K", () => ({ title: "kid" }), { at: 50 });
    work.child("next", "N", () => ({ title: "next" }), { at: 120 });
    expect([work.state("kid"), work.callEndedAt("K")]).toEqual([
      { endedAt: 99, startedAt: 50, state: "incomplete" },
      99,
    ]);
    turn = 90;
    expect(work.omitted).toBe(1);
    turn = 100;
    expect(work.omitted).toBe(0);
  });

  test("a job its owner's end ended incomplete, as the owner ended or started after that end, runs again by no undated record, as work the end of a process ended, and a record dated after that end runs it", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.jobStarted("before", "B", { at: 2, owner: "kid" });
    work.ended("kid", { at: 5, state: "failed" });
    work.jobStarted("after", "A", { at: 3, owner: "kid" });
    expect([work.running("before"), work.running("after")]).toEqual([false, false]);
    expect([work.state("before"), work.state("after")]).toEqual([
      { endedAt: 5, startedAt: 2, state: "incomplete" },
      { endedAt: 5, startedAt: 3, state: "incomplete" },
    ]);
    expect(work.running("before", 6)).toBe(true);
  });

  test("a cut ends a child with no end as the end of its process does, with the work below it, and the child's own end, an aborted one too, replaces that end, which no later cut, take-up or exit moves, and reaps that work then", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.jobStarted("job", "J", { at: 2, scope: ["kid"] });
    work.jobsCancelled(10);
    const cut = [work.state("kid"), work.state("job")];
    work.ended("kid", { at: 12, state: "incomplete" });
    work.jobsCancelled(20);
    work.recorded(25);
    work.takeUp([], 30, () => false);
    work.processExited(40);
    expect([cut, work.state("kid"), work.state("job")]).toEqual([
      [
        { endedAt: 10, startedAt: 1, state: "incomplete" },
        { endedAt: 10, startedAt: 2, state: "incomplete" },
      ],
      { endedAt: 12, startedAt: 1, state: "incomplete" },
      { endedAt: 12, startedAt: 2, state: "incomplete" },
    ]);
  });

  test("the host's cancel of a job or of a child's later run keeps its own newest record, so its own end dated before the cancel and read after it replaces the cancel's end, and only a record dated after the cancel runs it again", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.jobStarted("done", "D", { at: 1 });
    work.jobStarted("held", "H", { at: 1 });
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.ended("kid", { at: 2, state: "completed" });
    work.restarted("kid", 4);
    work.jobsCancelled(10);
    work.ended("done", { at: 6, state: "completed" });
    work.ended("kid", { at: 7, state: "failed" });
    const runs = [work.running("held", 10), work.running("held"), work.running("held", 11)];
    expect([work.state("done"), work.state("kid"), runs, work.state("held")]).toEqual([
      { endedAt: 6, startedAt: 1, state: "completed" },
      { endedAt: 7, startedAt: 4, state: "failed" },
      [false, false, true],
      { startedAt: 1, state: "running" },
    ]);
  });

  test("the host's cancel of a child's later run gives way to the end its own last reply or its process gives that run, read after the cancel", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    for (const id of ["replied", "gone"]) {
      work.child(id, id, () => ({ title: id }), { at: 1 });
      work.ended(id, { at: 2, state: "completed" });
      work.restarted(id, 4);
    }
    work.jobsCancelled(10);
    work.replied("replied", { at: 8, state: "completed" });
    work.processGone(9, "gone");
    expect([work.state("replied"), work.state("gone")]).toEqual([
      { endedAt: 8, startedAt: 4, state: "completed" },
      { endedAt: 9, startedAt: 4, state: "incomplete" },
    ]);
  });

  test("a child's reply of an earlier run, read again after a later run started, replaces neither the take-up's end of that run nor its job's cancel", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    for (const id of ["taken", "cancelled"]) {
      work.child(id, id, () => ({ title: id }), { at: 1 });
      work.replied(id, { at: 5, state: "completed" });
      work.ended(id, { at: 6, state: "completed" });
      work.restarted(id, 7);
      work.replied(id, undefined);
    }
    work.recorded(9);
    work.takeUp([], 10, (ids) => ids.includes("cancelled"));
    work.jobsCancelled(13);
    for (const id of ["taken", "cancelled"]) work.replied(id, { at: 5, state: "completed" });
    expect([work.state("taken"), work.state("cancelled")]).toEqual([
      { endedAt: 9, startedAt: 7, state: "incomplete" },
      { endedAt: 13, startedAt: 7, state: "incomplete" },
    ]);
  });

  test("a child whose last record is a reply that ended a turn while work of its own ran was paused on that work, so a take-up ends it as its process's end, read before or after the reply, and a child with no such work at that reply", () => {
    const reads = (replyFirst: boolean) => {
      const work = new AgentWork<Facts>(NO_TURN);
      work.child("paused", "P", () => ({ title: "paused" }), { at: 1 });
      work.jobStarted("job", "J", { at: 2, scope: ["paused"] });
      work.child("done", "D", () => ({ title: "done" }), { at: 1 });
      const replies = () => {
        work.replied("paused", { at: 5, state: "completed" });
        work.replied("done", { at: 6, state: "completed" });
      };
      if (replyFirst) replies();
      work.recorded(50);
      work.takeUp([], 100, () => false);
      if (!replyFirst) replies();
      return ["paused", "job", "done"].map((id) => work.state(id));
    };
    const ended: AgentWorkState[] = [
      { endedAt: 50, startedAt: 1, state: "incomplete" },
      { endedAt: 50, startedAt: 2, state: "incomplete" },
      { endedAt: 6, startedAt: 1, state: "completed" },
    ];
    expect([reads(true), reads(false)]).toEqual([ended, ended]);
  });

  test("a record of an earlier serving of the serving process is no earlier process's, its work no record ended ends as the move left that serving, and each stretch between servings keeps its own newest record", () => {
    const served = { earlier: [{ end: 200, start: 100 }], start: 500 };
    const work = new AgentWork<Facts>({ ...NO_TURN, served: () => served });
    work.jobStarted("bg_0", "b0", { at: 40 });
    work.recorded(50);
    work.jobStarted("bg_c", "bc", { at: 150 });
    work.recorded(190);
    work.jobStarted("bg_x", "bx", { at: 300 });
    work.recorded(400);
    work.takeUp([], 500, () => false);
    expect(["bg_0", "bg_c", "bg_x"].map((id) => work.state(id)?.endedAt)).toEqual([50, 200, 400]);
  });

  test("a pending child a record of an earlier serving named, with no record of its own yet, ends as the move left that serving, not at an earlier process's newest record", () => {
    const served = { earlier: [{ end: 200, start: 100 }], start: 500 };
    const work = new AgentWork<Facts>({ ...NO_TURN, served: () => served });
    work.recorded(50);
    work.child("kid", "K", () => ({ title: "kid" }), {
      at: 150,
      startKnown: false,
      state: "pending",
    });
    work.takeUp([], 500, () => false);
    expect(work.state("kid")).toEqual({ endedAt: 200, state: "incomplete" });
  });

  test("a record of a child's own file between servings is the serving process's own only inside a run that process gave the child, so one dated past that run's end moves a take-up's end on", () => {
    const served = {
      earlier: [{ end: 200, start: 100 }],
      ran: (id: string, at: number) => id === "kid" && at >= 250 && at <= 300,
      start: 500,
    };
    const work = new AgentWork<Facts>({ ...NO_TURN, served: () => served });
    work.jobStarted("bg_x", "bx", { at: 210 });
    work.recorded(220);
    work.recorded(280, "kid");
    work.takeUp([], 500, () => false);
    const inside = work.state("bg_x")?.endedAt;
    work.recorded(350, "kid");
    expect([inside, work.state("bg_x")?.endedAt]).toEqual([220, 350]);
  });

  test("a record of a child's own file between servings is the serving process's own only up to an end the child's own records gave its process, which the adapter's runs are read against", () => {
    const served = {
      earlier: [{ end: 200, start: 100 }],
      ran: (id: string, at: number, ownEnds?: readonly number[]) =>
        id === "kid" && at >= 250 && (ownEnds ?? []).every((end) => end < 250 || at <= end),
      start: 500,
    };
    const work = new AgentWork<Facts>({ ...NO_TURN, served: () => served });
    work.jobStarted("bg_x", "bx", { at: 210 });
    work.recorded(220);
    work.processGone(260, "kid");
    work.recorded(280, "kid");
    work.takeUp([], 500, () => false);
    expect(work.state("bg_x")?.endedAt).toBe(280);
  });

  test("the host's cancel of a later run's job ends that run alone at the cancel, read after the run's start or before it, not a run that started after it, and the work the child started runs on", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    for (const id of ["woken", "early", "late"]) {
      work.child(id, id, () => ({ title: id }), { at: 1 });
      work.ended(id, { at: 5, state: "completed" });
    }
    work.jobStarted("bg_w", "bw", { at: 2, scope: ["woken"] });
    work.restarted("woken", 10);
    work.laterRunCancelled("woken", 12);
    work.laterRunCancelled("early", 12);
    work.restarted("early", 10);
    work.laterRunCancelled("late", 8);
    work.restarted("late", 10);
    expect(["woken", "bg_w", "early", "late"].map((id) => work.state(id))).toEqual([
      { endedAt: 12, startedAt: 10, state: "incomplete" },
      { startedAt: 2, state: "running" },
      { endedAt: 12, startedAt: 10, state: "incomplete" },
      { startedAt: 10, state: "running" },
    ]);
  });

  test("an exit read off the order of the records ends the open work the serving process did not see start at that exit and moves a take-up's end on to it, while work the serving process saw start runs on", () => {
    const served = { earlier: [], start: 100 };
    const work = new AgentWork<Facts>({ ...NO_TURN, served: () => served });
    work.jobStarted("bg_1", "b1", { at: 50 });
    work.recorded(90);
    work.jobStarted("bg_2", "b2", { at: 102 });
    work.lateExit(105, (_ids, rootCall) => rootCall === "b2");
    const later = new AgentWork<Facts>({ ...NO_TURN, served: () => served });
    later.jobStarted("bg_1", "b1", { at: 50 });
    later.recorded(90);
    later.takeUp([], 101, () => false);
    const taken = later.state("bg_1")?.endedAt;
    later.lateExit(105, () => false);
    expect([work.state("bg_1"), work.state("bg_2"), taken, later.state("bg_1")?.endedAt]).toEqual([
      { endedAt: 105, startedAt: 50, state: "incomplete" },
      { startedAt: 102, state: "running" },
      90,
      105,
    ]);
  });

  test("a resume dated after the end a take-up gave a child and before the exit a later read moved that end to went to the run that exit ended, the exit read along the records or apart from them", () => {
    const reads = (exit: (work: AgentWork<Facts>) => void): unknown[] => {
      const work = new AgentWork<Facts>({
        ...NO_TURN,
        served: () => ({ earlier: [], start: 100 }),
      });
      work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
      work.recorded(10);
      work.takeUp([], 100, () => false);
      const taken = work.state("kid")?.endedAt;
      exit(work);
      const resumed = work.resumed("kid", "R", 20);
      const own = { status: "completed" } as const;
      return [taken, resumed, work.state("kid"), work.result("K", own), work.result("R", own)];
    };
    const read = [
      10,
      false,
      { endedAt: 30, startedAt: 1, state: "incomplete" },
      { endedAt: 30, status: "incomplete" },
      { status: "completed" },
    ];
    expect([
      reads((work) => work.processExited(30)),
      reads((work) => work.lateExit(30, () => false)),
    ]).toEqual([read, read]);
  });

  test("an exit read off the order of the records asks whether the serving process owns a child's work by when that work started, so the work a run it saw began runs on and the work of another run ends", () => {
    const work = new AgentWork<Facts>({ ...NO_TURN, served: () => ({ earlier: [], start: 100 }) });
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.jobStarted("inside", "J1", { at: 15, scope: ["kid"] });
    work.jobStarted("outside", "J2", { at: 25, scope: ["kid"] });
    work.lateExit(
      30,
      (ids, _rootCall, child, at) =>
        ids[0] === "kid" && child === undefined && at !== undefined && at >= 10 && at <= 20
    );
    expect([work.state("inside")?.state, work.state("outside")]).toEqual([
      "running",
      { endedAt: 30, startedAt: 25, state: "incomplete" },
    ]);
  });

  test("a child whose last record is an aborted reply ended then though work of its own ran, so a take-up's end gives way to it, and the work below it ends with it", () => {
    const work = new AgentWork<Facts>(NO_TURN);
    work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
    work.jobStarted("job", "J", { at: 2, scope: ["kid"] });
    work.recorded(50);
    work.takeUp([], 100, () => false);
    work.replied("kid", { at: 10, state: "incomplete" });
    expect([work.state("kid"), work.state("job")]).toEqual([
      { endedAt: 10, startedAt: 1, state: "incomplete" },
      { endedAt: 10, startedAt: 2, state: "incomplete" },
    ]);
  });

  test("a child's end a later record gives takes the time of the child's own last reply in that run, read before or after it, and a reply of an earlier run gives a later run's end nothing", () => {
    const reads = (replyFirst: boolean) => {
      const work = new AgentWork<Facts>(NO_TURN);
      work.child("kid", "K", () => ({ title: "kid" }), { at: 1 });
      const reply = () => work.replied("kid", { at: 10, state: "completed" });
      if (replyFirst) reply();
      work.ended("kid", { at: 30, state: "failed" });
      if (!replyFirst) reply();
      const first = work.state("kid");
      work.restarted("kid", 40);
      work.ended("kid", { at: 50, state: "completed" });
      return [first, work.state("kid")];
    };
    const ends: AgentWorkState[] = [
      { endedAt: 10, startedAt: 1, state: "failed" },
      { endedAt: 50, startedAt: 40, state: "completed" },
    ];
    expect([reads(true), reads(false)]).toEqual([ends, ends]);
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
    const work = new AgentWork<Facts>(NO_TURN);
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
});
