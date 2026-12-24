import { afterEach, expect, jest, test } from "bun:test";
import { sweepOnFakeClock } from "../test/sweep-on-fake-clock";
import { DEFAULT_STALL_LIMITS, defaultCallBoundMs, type StallLimits } from "./stall-limits";
import {
  callOverdue,
  createStallWatchdog,
  effectiveDeadlineMs,
  STALL_EXIT_CAP,
  STALL_EXIT_CODE,
  type StallCall,
  type StallEvidence,
  type StallProcessTree,
  type StallStepRecord,
  type StallStopKind,
  type StallWatchdog,
  type StallWatchdogDeps,
} from "./stall-watchdog";

afterEach(() => {
  jest.useRealTimers();
}, 210_000);

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;

const START = 1_793_000_000_000;

function limitsFor(role: string): StallLimits {
  return { ...DEFAULT_STALL_LIMITS, callBoundMs: defaultCallBoundMs(role) };
}

const TREE: StallProcessTree = {
  read: true,
  processes: [
    {
      pid: 4321,
      command: "sh -c sleep 100000",
      startedAt: START,
      state: "S",
      cpuMs: 0,
      toolCallId: "toolu_1",
    },
  ],
};

interface Rig {
  readonly watchdog: StallWatchdog;
  readonly tick: (ms: number) => void;
  readonly now: () => number;
  readonly told: StallEvidence[];
  readonly steps: StallStepRecord[];
  readonly stopped: { call: StallCall; reason: string; kind: StallStopKind }[];
  readonly endedCalls: string[];
  readonly aborts: number[];
  readonly messages: string[];
  readonly exitCodes: number[];
  readonly exitsWritten: number[];
  idle: boolean;
  treeAnswer: StallProcessTree | string;
  endCallAnswer: number | string;
  exitsRead: number | undefined;
  exitsWritable: boolean;
  tellAnswer: { evidenceWritten: boolean; ownerTold: boolean };
  abortThrows: string | undefined;
  abortHangs: boolean;
  duringAbort: (() => void) | undefined;
  readonly settleAbort: () => Promise<void>;
  sendThrows: string | undefined;
}

function rig(
  options: { role?: string; limits?: Partial<StallLimits>; withoutExit?: boolean } = {}
): Rig {
  let clock = START;
  let hung: { readonly promise: Promise<void>; readonly resolve: () => void } | undefined;
  const state: Omit<Rig, "watchdog" | "tick" | "now" | "settleAbort"> = {
    told: [],
    steps: [],
    stopped: [],
    endedCalls: [],
    aborts: [],
    messages: [],
    exitCodes: [],
    exitsWritten: [],
    idle: false,
    treeAnswer: TREE,
    endCallAnswer: 1,
    exitsRead: 0,
    exitsWritable: true,
    tellAnswer: { evidenceWritten: true, ownerTold: true },
    abortThrows: undefined,
    abortHangs: false,
    duringAbort: undefined,
    sendThrows: undefined,
  };
  const deps: StallWatchdogDeps = {
    now: () => clock,
    limits: { ...limitsFor(options.role ?? "tester"), ...options.limits },
    isIdle: () => state.idle,
    processes: {
      tree: () => {
        if (typeof state.treeAnswer === "string") throw new Error(state.treeAnswer);
        return state.treeAnswer;
      },
      endCall: (call) => {
        if (typeof state.endCallAnswer === "string") throw new Error(state.endCallAnswer);
        state.endedCalls.push(call.toolCallId);
        return state.endCallAnswer;
      },
    },
    teller: {
      tellOverdue: (evidence) => {
        state.told.push(evidence);
        return state.tellAnswer;
      },
      recordStep: (record) => {
        state.steps.push(record);
      },
      tellStopped: (call, stop) => {
        state.stopped.push({ call, reason: stop.reason, kind: stop.kind });
      },
    },
    aborter: {
      abortTurn: () => {
        if (state.abortThrows !== undefined) throw new Error(state.abortThrows);
        state.aborts.push(clock);
        state.duringAbort?.();
        if (!state.abortHangs) return;
        const never = Promise.withResolvers<void>();
        hung = { promise: never.promise, resolve: () => never.resolve() };
        return never.promise;
      },
      sendMessage: (text) => {
        if (state.sendThrows !== undefined) throw new Error(state.sendThrows);
        state.messages.push(text);
      },
    },
    exits: options.withoutExit
      ? undefined
      : {
          counter: {
            read: () => state.exitsRead,
            write: (count) => {
              if (!state.exitsWritable) return false;
              state.exitsWritten.push(count);
              state.exitsRead = count;
              return true;
            },
          },
          exitProcess: (code) => state.exitCodes.push(code),
        },
    log: { debug: () => {}, warn: () => {} },
  };
  return Object.assign(state, {
    watchdog: createStallWatchdog(deps),
    tick: (ms: number) => {
      clock += ms;
    },
    now: () => clock,
    settleAbort: async () => {
      hung?.resolve();
      await hung?.promise;
      await Promise.resolve();
    },
  });
}

function running(
  watchdog: StallWatchdog,
  toolName: string,
  input: Record<string, unknown> = {},
  toolCallId = "toolu_1"
): void {
  watchdog.callRequested({ toolName, toolCallId, input });
  watchdog.executionStarted({ toolName, toolCallId, args: input });
}

test("the arguments are taken at tool_call and the clock starts at tool_execution_start", () => {
  const r = rig();
  r.watchdog.callRequested({
    toolName: "bash",
    toolCallId: "toolu_1",
    input: { command: "sleep 100000", timeout: 120 },
  });
  const recorded = r.watchdog.openCalls()[0];
  expect(recorded?.input).toEqual({ command: "sleep 100000", timeout: 120 });
  expect(recorded?.deadlineMs).toBe(120 * SECOND);
  expect(recorded?.startedAt).toBeUndefined();

  r.tick(30 * MINUTE);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limitsFor("tester"))).toBe(
    undefined
  );

  r.watchdog.executionStarted({ toolName: "bash", toolCallId: "toolu_1", args: {} });
  const started = r.watchdog.openCalls()[0] as StallCall;
  expect(started.startedAt).toBe(r.now());
  expect(started.input).toEqual({ command: "sleep 100000", timeout: 120 });
  expect(started.deadlineMs).toBe(120 * SECOND);

  r.tick(MINUTE);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limitsFor("tester"))).toBe(
    undefined
  );
  r.tick(6 * MINUTE + SECOND);
  const overdue = callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limitsFor("tester"));
  expect(overdue?.rule).toEqual({
    kind: "deadline",
    deadlineMs: 120 * SECOND,
    graceMs: 5 * MINUTE,
  });
  expect(overdue?.openMs).toBe(7 * MINUTE + SECOND);
});

test("a bash start whose tool_call the watch never saw opens a watched call from its args, with its deadline", () => {
  const r = rig();
  r.watchdog.executionStarted({
    toolName: "bash",
    toolCallId: "toolu_unpaired",
    args: { command: "sleep 100000", timeout: 120 },
  });
  const opened = r.watchdog.openCalls()[0] as StallCall;
  expect(opened.toolCallId).toBe("toolu_unpaired");
  expect(opened.input).toEqual({ command: "sleep 100000", timeout: 120 });
  expect(opened.startedAt).toBe(r.now());
  expect(opened.deadlineMs).toBe(120 * SECOND);

  r.tick(120 * SECOND + 5 * MINUTE);
  expect(callOverdue(opened, r.now(), limitsFor("tester"))).toBeUndefined();
  r.tick(SECOND);
  expect(callOverdue(opened, r.now(), limitsFor("tester"))?.rule).toEqual({
    kind: "deadline",
    deadlineMs: 120 * SECOND,
    graceMs: 5 * MINUTE,
  });
});

const CLOSERS: readonly { readonly name: string; readonly close: (w: StallWatchdog) => void }[] = [
  { name: "tool_execution_end", close: (w) => w.executionEnded({ toolCallId: "toolu_1" }) },
  {
    name: "tool_result",
    close: (w) =>
      w.resultDelivered({
        toolName: "bash",
        toolCallId: "toolu_1",
        input: {},
        content: [],
        details: {},
        isError: false,
      }),
  },
  {
    name: "an assistant message that ends aborted",
    close: (w) => w.assistantMessage({ role: "assistant", stopReason: "aborted" }),
  },
  {
    name: "a call blocked before it ran, through the host's error tool_execution_end",
    close: (w) => w.executionEnded({ toolCallId: "toolu_1" }),
  },
  { name: "the turn's end", close: (w) => w.turnEnded() },
  { name: "a session switch", close: (w) => w.sessionChanged() },
];

test("each of the six paths closes the record, and a closed call is never overdue", async () => {
  for (const closer of CLOSERS) {
    const r = rig();
    running(r.watchdog, "bash", { command: "sleep 100000" });
    expect(r.watchdog.openCalls()).toHaveLength(1);

    closer.close(r.watchdog);
    expect(r.watchdog.openCalls(), closer.name).toHaveLength(0);

    r.tick(10 * HOUR);
    await r.watchdog.sweep();
    expect(r.told, closer.name).toEqual([]);
    expect(r.steps, closer.name).toEqual([]);
    expect(r.exitCodes, closer.name).toEqual([]);
  }
});

test("an assistant message that did not end aborted closes nothing", () => {
  const r = rig();
  running(r.watchdog, "bash", { command: "sleep 100000" });
  r.watchdog.assistantMessage({ role: "assistant", stopReason: "stop" });
  r.watchdog.assistantMessage({ role: "user" });
  r.watchdog.assistantMessage(undefined);
  expect(r.watchdog.openCalls()).toHaveLength(1);
});

test("the shell tool's deadline is its own number, and 300 seconds where it declares none", () => {
  expect(effectiveDeadlineMs("bash", { command: "ls" })).toBe(300 * SECOND);
  expect(effectiveDeadlineMs("bash", { command: "ls", timeout: 120 })).toBe(120 * SECOND);
  expect(effectiveDeadlineMs("bash", { command: "ls", timeout: 9_000 })).toBe(HOUR);
  expect(effectiveDeadlineMs("bash", { command: "ls", timeout: 0 })).toBeUndefined();
  expect(effectiveDeadlineMs("eval", { code: "1", timeout: 600 })).toBeUndefined();
  expect(effectiveDeadlineMs("task", { prompt: "go" })).toBeUndefined();
});

test("a shell call is overdue past 300 seconds and the grace when it declares none", () => {
  const limits = limitsFor("tester");
  const r = rig();
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true });

  r.tick(10 * MINUTE);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits)).toBeUndefined();
  r.tick(SECOND);
  const overdue = callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits);
  expect(overdue?.rule).toEqual({
    kind: "deadline",
    deadlineMs: 300 * SECOND,
    graceMs: 5 * MINUTE,
  });
  expect(overdue?.pastMs).toBe(SECOND);
});

test("a shell call that declares its own number is judged by that number", () => {
  const limits = limitsFor("tester");
  const r = rig();
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true, timeout: 30 });
  r.tick(5 * MINUTE + 30 * SECOND);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits)).toBeUndefined();
  r.tick(SECOND);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits)?.rule).toEqual({
    kind: "deadline",
    deadlineMs: 30 * SECOND,
    graceMs: 5 * MINUTE,
  });
});

test("an eval call is judged by the role's bound alone, never by a deadline", () => {
  const limits = limitsFor("tester");
  const r = rig();
  running(r.watchdog, "eval", { code: "while True: pass" });

  r.tick(40 * SECOND);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits)).toBeUndefined();
  r.tick(55 * MINUTE - 40 * SECOND);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits)).toBeUndefined();
  r.tick(5 * MINUTE + SECOND);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits)?.rule).toEqual({
    kind: "bound",
    boundMs: HOUR,
  });
});

test("a shell call that declares 0 is judged by the role's bound", () => {
  const limits = limitsFor("tester");
  const r = rig();
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true, timeout: 0 });
  r.tick(5 * MINUTE);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits)).toBeUndefined();
  r.tick(HOUR);
  expect(callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limits)?.rule).toEqual({
    kind: "bound",
    boundMs: HOUR,
  });
});

test("an implementer's subagent call open three hours is inside that role's bound", async () => {
  const r = rig({ role: "implementer" });
  running(r.watchdog, "task", { prompt: "review the change" });
  r.tick(3 * HOUR);
  expect(
    callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limitsFor("implementer"))
  ).toBeUndefined();
  await r.watchdog.sweep();
  expect(r.told).toEqual([]);
  expect(r.steps).toEqual([]);

  r.tick(HOUR + SECOND);
  expect(
    callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limitsFor("implementer"))?.rule
  ).toEqual({ kind: "bound", boundMs: 4 * HOUR });
});

test("a bound of 0 records no call and ends nothing, deadline-judged calls included", async () => {
  const r = rig({ limits: { callBoundMs: 0 } });
  running(r.watchdog, "eval", { code: "while True: pass" }, "toolu_1");
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true, timeout: 30 }, "toolu_2");
  expect(r.watchdog.openCalls()).toEqual([]);

  r.tick(10 * HOUR);
  await r.watchdog.sweep();
  expect(r.told).toEqual([]);
  expect(r.steps).toEqual([]);
  expect(r.endedCalls).toEqual([]);
  expect(r.aborts).toEqual([]);
  expect(r.exitCodes).toEqual([]);
});

async function stuckShellCall(options?: Parameters<typeof rig>[0]): Promise<Rig> {
  const r = rig(options);
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true });
  r.tick(10 * MINUTE + SECOND);
  await r.watchdog.sweep();
  return r;
}

// If this test fails because it is brittle, delete it.
test("the evidence is written and the owner told once, before any step", async () => {
  const r = await stuckShellCall();

  expect(r.told).toHaveLength(1);
  expect(r.told[0]?.call.toolName).toBe("bash");
  expect(r.told[0]?.call.input).toEqual({ command: "sleep 100000", pty: true });
  expect(r.told[0]?.overdue.openMs).toBe(10 * MINUTE + SECOND);
  expect(r.told[0]?.tree).toBe(TREE);
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes"]);
  expect(r.endedCalls).toEqual(["toolu_1"]);

  r.tick(SECOND);
  await r.watchdog.sweep();
  expect(r.told).toHaveLength(1);
  expect(r.steps).toHaveLength(1);
});

test("the ladder runs its three steps, each one step gap after the last", async () => {
  const r = await stuckShellCall();
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes"]);

  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes", "abort-turn"]);
  expect(r.aborts).toHaveLength(1);
  expect(r.messages).toHaveLength(1);
  expect(r.messages[0]).toContain("bash");
  expect(r.messages[0]).toContain("toolu_1");
  expect(r.exitCodes).toEqual([]);

  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes", "abort-turn", "exit-process"]);
  expect(r.exitsWritten).toEqual([1]);
  expect(r.exitCodes).toEqual([STALL_EXIT_CODE]);

  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.steps).toHaveLength(3);
  expect(r.exitCodes).toHaveLength(1);
});

test("without an exit collaborator, an open call takes no step after abort", async () => {
  const r = await stuckShellCall({ role: "controller", withoutExit: true });
  for (let step = 0; step < 3; step += 1) {
    r.tick(2 * MINUTE);
    await r.watchdog.sweep();
  }

  expect(r.steps.map((record) => record.step)).toEqual(["end-processes", "abort-turn"]);
  expect(r.aborts).toHaveLength(1);
  expect(r.messages).toHaveLength(1);
  expect(r.stopped).toEqual([]);
  expect(r.watchdog.openCalls().map((call) => call.toolCallId)).toEqual(["toolu_1"]);
});

test("an abort whose Promise never settles hands back at the step gap, and the ladder goes on", async () => {
  const gap = SECOND;
  const r = rig({ limits: { stepMs: gap } });
  r.abortHangs = true;
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true });
  r.tick(10 * MINUTE + SECOND);
  await r.watchdog.sweep();
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes"]);

  r.tick(2 * MINUTE);
  await sweepOnFakeClock(r.watchdog, async (sweep) => {
    expect(r.aborts).toHaveLength(1);
    await sweep.advance(gap - 1);
    expect(sweep.handedBack()).toBe(false);
    await sweep.advance(1);
    expect(sweep.handedBack()).toBe(true);
  });
  expect(r.steps[1]?.outcome).toContain(
    "the host's abort() had not returned within the 1-second step gap"
  );
  expect(r.messages).toHaveLength(1);

  await r.settleAbort();

  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes", "abort-turn", "exit-process"]);
  expect(r.aborts).toHaveLength(1);
  expect(r.messages).toHaveLength(1);
  expect(r.exitCodes).toEqual([STALL_EXIT_CODE]);
});

test("two calls of one turn overdue together take one abort, one message and one step gap", async () => {
  const gap = SECOND;
  const r = rig({ limits: { stepMs: gap } });
  r.abortHangs = true;
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true }, "toolu_1");
  running(r.watchdog, "bash", { command: "sleep 200000", pty: true }, "toolu_2");
  r.tick(10 * MINUTE + SECOND);

  await r.watchdog.sweep();
  expect(r.told).toHaveLength(2);
  expect(r.endedCalls).toEqual(["toolu_1", "toolu_2"]);
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes", "end-processes"]);

  r.tick(2 * MINUTE);
  await sweepOnFakeClock(r.watchdog, async (sweep) => {
    await sweep.advance(gap - 1);
    expect(sweep.handedBack()).toBe(false);
    await sweep.advance(1);
    expect(sweep.handedBack()).toBe(true);
  });
  expect(r.aborts).toHaveLength(1);
  expect(r.messages).toHaveLength(1);
  expect(r.messages[0]).toContain("toolu_1");
  expect(r.steps.map((step) => step.step)).toEqual([
    "end-processes",
    "end-processes",
    "abort-turn",
    "abort-turn",
  ]);
  expect(r.steps[3]?.outcome).toBe(
    "this turn's abort() had already been run for toolu_1, so this call took no abort and no " +
      "message of its own"
  );

  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.steps.slice(4).map((step) => step.step)).toEqual(["exit-process", "exit-process"]);
  expect(r.exitCodes[0]).toBe(STALL_EXIT_CODE);
});

test("two calls of one turn that reach the abort in sweeps of their own take one abort between them", async () => {
  const gap = SECOND / 2;
  const r = rig({ limits: { stepMs: gap } });
  r.abortHangs = true;
  running(r.watchdog, "eval", { code: "while True: pass" }, "toolu_1");
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true }, "toolu_2");

  r.tick(10 * MINUTE + SECOND);
  await r.watchdog.sweep();
  expect(r.steps.map((step) => [step.call.toolCallId, step.step])).toEqual([
    ["toolu_2", "end-processes"],
  ]);

  r.tick(50 * MINUTE);
  await r.watchdog.sweep();
  expect(r.aborts).toHaveLength(1);
  expect(r.messages).toHaveLength(1);
  expect(r.messages[0]).toContain("toolu_2");
  expect(r.steps.map((step) => [step.call.toolCallId, step.step])).toEqual([
    ["toolu_2", "end-processes"],
    ["toolu_1", "end-processes"],
    ["toolu_2", "abort-turn"],
  ]);

  r.tick(2 * gap);
  await sweepOnFakeClock(r.watchdog, (sweep) => {
    expect({
      aborts: r.aborts.length,
      messages: r.messages.length,
      waitedOnAnAbort: !sweep.handedBack(),
    }).toEqual({ aborts: 1, messages: 1, waitedOnAnAbort: false });
  });
  expect(r.steps.slice(3).map((step) => [step.call.toolCallId, step.step])).toEqual([
    ["toolu_1", "abort-turn"],
    ["toolu_2", "exit-process"],
  ]);
  expect(r.steps[3]?.outcome).toBe(
    "this turn's abort() had already been run for toolu_2, so this call took no abort and no " +
      "message of its own"
  );
  expect(r.exitCodes).toEqual([STALL_EXIT_CODE]);

  r.tick(2 * gap);
  await r.watchdog.sweep();
  expect(r.steps.filter((step) => step.step === "abort-turn")).toHaveLength(2);
  expect(r.steps.slice(5).map((step) => [step.call.toolCallId, step.step])).toEqual([
    ["toolu_1", "exit-process"],
  ]);
});

const TURN_CLEARERS: readonly {
  readonly name: string;
  readonly clear: (w: StallWatchdog) => void;
}[] = [
  { name: "the turn's end", clear: (w) => w.turnEnded() },
  { name: "a session switch", clear: (w) => w.sessionChanged() },
  {
    name: "an assistant message that ends aborted",
    clear: (w) => w.assistantMessage({ role: "assistant", stopReason: "aborted" }),
  },
];

test("the next turn aborts for itself, whichever path ended the turn that was aborted", async () => {
  for (const clearer of TURN_CLEARERS) {
    const r = await stuckShellCall();
    r.tick(2 * MINUTE);
    await r.watchdog.sweep();
    expect(r.aborts, clearer.name).toHaveLength(1);

    clearer.clear(r.watchdog);

    running(r.watchdog, "bash", { command: "sleep 100000", pty: true }, "toolu_2");
    r.tick(10 * MINUTE + SECOND);
    await r.watchdog.sweep();
    r.tick(2 * MINUTE);
    await r.watchdog.sweep();
    expect(r.aborts, clearer.name).toHaveLength(2);
    expect(r.messages[1], clearer.name).toContain("toolu_2");
    expect(r.steps.at(-1)?.outcome, clearer.name).toContain(
      "the turn was ended with the host's abort()"
    );
  }
});

test("a turn ended inside the abort clears it, so the next turn's stuck call aborts for itself", async () => {
  for (const clearer of TURN_CLEARERS) {
    const r = await stuckShellCall();
    r.duringAbort = () => clearer.clear(r.watchdog);
    r.tick(2 * MINUTE);
    await r.watchdog.sweep();
    expect(r.aborts, clearer.name).toHaveLength(1);

    r.duringAbort = undefined;
    running(r.watchdog, "bash", { command: "sleep 100000", pty: true }, "toolu_2");
    r.tick(10 * MINUTE + SECOND);
    await r.watchdog.sweep();
    r.tick(2 * MINUTE);
    await r.watchdog.sweep();
    expect(r.aborts, clearer.name).toHaveLength(2);
    expect(r.messages[1], clearer.name).toContain("toolu_2");
    expect(r.steps.at(-1)?.outcome, clearer.name).toContain(
      "the turn was ended with the host's abort()"
    );
  }
});

test("a call closing clears no turn's abort: a later call of the same turn takes none", async () => {
  const r = await stuckShellCall();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.aborts).toHaveLength(1);

  r.watchdog.executionEnded({ toolCallId: "toolu_1" });
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true }, "toolu_2");
  r.tick(10 * MINUTE + SECOND);
  await r.watchdog.sweep();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.aborts).toHaveLength(1);
  expect(r.messages).toHaveLength(1);
  expect(r.steps.map((step) => [step.call.toolCallId, step.step])).toEqual([
    ["toolu_1", "end-processes"],
    ["toolu_1", "abort-turn"],
    ["toolu_2", "end-processes"],
    ["toolu_2", "abort-turn"],
  ]);
  expect(r.steps.at(-1)?.outcome).toBe(
    "this turn's abort() had already been run for toolu_1, so this call took no abort and no " +
      "message of its own"
  );
});

test("a turn the abort ended never reaches the exit", async () => {
  const r = await stuckShellCall();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.aborts).toHaveLength(1);

  r.watchdog.assistantMessage({ role: "assistant", stopReason: "aborted" });
  r.watchdog.turnEnded();

  r.tick(10 * HOUR);
  await r.watchdog.sweep();
  expect(r.exitCodes).toEqual([]);
  expect(r.steps).toHaveLength(2);
});

test("a call that ends after step one never reaches the abort", async () => {
  const r = await stuckShellCall();
  r.watchdog.executionEnded({ toolCallId: "toolu_1" });
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.aborts).toEqual([]);
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes"]);
});

test("the ladder's record is cleared when the call closes, so a later call starts at step one", async () => {
  const r = await stuckShellCall();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes", "abort-turn"]);

  r.watchdog.executionEnded({ toolCallId: "toolu_1" });
  await r.watchdog.sweep();
  expect(r.watchdog.openCalls()).toEqual([]);

  running(r.watchdog, "bash", { command: "sleep 100000", pty: true }, "toolu_2");
  r.tick(10 * MINUTE + SECOND);
  await r.watchdog.sweep();
  expect(r.told).toHaveLength(2);
  expect(r.steps.map((step) => step.step)).toEqual([
    "end-processes",
    "abort-turn",
    "end-processes",
  ]);
  expect(r.steps[2]?.call.toolCallId).toBe("toolu_2");
});

test("no step runs while the host reports the session idle, or for a turn that is over", async () => {
  const r = await (async () => {
    const idle = rig();
    idle.idle = true;
    running(idle.watchdog, "bash", { command: "sleep 100000", pty: true });
    idle.tick(10 * MINUTE + SECOND);
    await idle.watchdog.sweep();
    return idle;
  })();
  expect(r.told).toEqual([]);
  expect(r.steps).toEqual([]);

  r.idle = false;
  await r.watchdog.sweep();
  expect(r.steps.map((step) => step.step)).toEqual(["end-processes"]);
});

test("a step that fails is recorded and the ladder goes on", async () => {
  const r = await (async () => {
    const broken = rig();
    broken.endCallAnswer = "no /proc on this machine";
    broken.abortThrows = "the host refused the abort";
    broken.sendThrows = "the host refused the message";
    running(broken.watchdog, "bash", { command: "sleep 100000", pty: true });
    broken.tick(10 * MINUTE + SECOND);
    await broken.watchdog.sweep();
    return broken;
  })();
  expect(r.steps[0]?.outcome).toContain("no /proc on this machine");

  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.steps[1]?.outcome).toContain("the host refused the abort");
  expect(r.steps[1]?.outcome).toContain("the host refused the message");

  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.exitCodes).toEqual([STALL_EXIT_CODE]);
});

test("a process tree that cannot be read is told as unread, and the ladder goes on", async () => {
  for (const reader of ["throws", "answers unread"] as const) {
    const r = rig();
    r.treeAnswer =
      reader === "throws"
        ? "/proc is not mounted"
        : { read: false, reason: "/proc is not mounted" };
    running(r.watchdog, "bash", { command: "sleep 100000", pty: true });
    r.tick(10 * MINUTE + SECOND);
    await r.watchdog.sweep();

    expect(r.told[0]?.tree, reader).toEqual({ read: false, reason: "/proc is not mounted" });
    expect(
      r.steps.map((step) => step.step),
      reader
    ).toEqual(["end-processes"]);
  }
});

test("an owner the publish never reached does not stop the ladder", async () => {
  const r = rig();
  r.tellAnswer = { evidenceWritten: true, ownerTold: false };
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true });
  r.tick(10 * MINUTE + SECOND);
  await r.watchdog.sweep();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.exitCodes).toEqual([STALL_EXIT_CODE]);
});

test("a run whose evidence was not written does not reach the exit", async () => {
  const r = rig();
  r.tellAnswer = { evidenceWritten: false, ownerTold: true };
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true });
  r.tick(10 * MINUTE + SECOND);
  await r.watchdog.sweep();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.exitCodes).toEqual([]);
  expect(r.exitsWritten).toEqual([]);
  expect(r.stopped[0]?.reason).toContain("the evidence for this call was not written");
  expect(r.stopped[0]?.kind).toBe("evidence-unwritten");
});

test("a worker at its exit cap ends nothing further and tells its owner", async () => {
  const r = rig();
  r.exitsRead = STALL_EXIT_CAP;
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true });
  r.tick(10 * MINUTE + SECOND);
  await r.watchdog.sweep();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  r.tick(2 * MINUTE);
  await r.watchdog.sweep();
  expect(r.exitCodes).toEqual([]);
  expect(r.exitsWritten).toEqual([]);
  expect(r.stopped).toHaveLength(1);
  expect(r.stopped[0]?.reason).toContain(`cap of ${STALL_EXIT_CAP}`);
  expect(r.stopped[0]?.kind).toBe("exit-cap");
});

test("a counter file that cannot be read or written ends no process and tells the owner", async () => {
  for (const broken of ["unreadable", "unwritable"] as const) {
    const r = rig();
    if (broken === "unreadable") r.exitsRead = undefined;
    else r.exitsWritable = false;
    running(r.watchdog, "bash", { command: "sleep 100000", pty: true });
    r.tick(10 * MINUTE + SECOND);
    await r.watchdog.sweep();
    r.tick(2 * MINUTE);
    await r.watchdog.sweep();
    r.tick(2 * MINUTE);
    await r.watchdog.sweep();
    expect(r.exitCodes, broken).toEqual([]);
    expect(r.stopped[0]?.reason, broken).toContain(
      broken === "unreadable" ? "could not be read" : "could not be written"
    );
    expect(r.stopped[0]?.kind, broken).toBe(
      broken === "unreadable" ? "exit-count-unreadable" : "exit-count-unwritable"
    );
  }
});
