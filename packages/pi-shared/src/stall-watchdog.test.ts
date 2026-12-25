import { expect, test } from "bun:test";
import { DEFAULT_STALL_LIMITS, defaultCallBoundMs, type StallLimits } from "./stall-limits";
import {
  callOverdue,
  createStallWatchdog,
  effectiveDeadlineMs,
  type StallCall,
  type StallEvidence,
  type StallWatchdog,
} from "./stall-watchdog";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;
const START = 1_793_000_000_000;

function limitsFor(role: string): StallLimits {
  return { ...DEFAULT_STALL_LIMITS, callBoundMs: defaultCallBoundMs(role) };
}

function rig(
  options: {
    role?: string;
    limits?: Partial<StallLimits>;
    onOverdue?: (call: StallCall) => void;
  } = {}
) {
  let clock = START;
  const state = { idle: false };
  const told: StallEvidence[] = [];
  return Object.assign(state, {
    watchdog: createStallWatchdog({
      now: () => clock,
      limits: { ...limitsFor(options.role ?? "tester"), ...options.limits },
      isIdle: () => state.idle,
      onOverdue: (call, overdue) => {
        told.push({ call, overdue, tree: { read: true, processes: [] } });
        options.onOverdue?.(call);
      },
      log: { debug: () => {}, warn: () => {} },
    }),
    tick: (ms: number) => {
      clock += ms;
    },
    now: () => clock,
    told,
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

test("the watchdog offers each active overdue call to the host once", () => {
  const attempted: string[] = [];
  const r = rig({
    limits: { callBoundMs: SECOND, stepMs: SECOND },
    onOverdue: (call) => attempted.push(call.toolCallId),
  });
  running(r.watchdog, "eval", {}, "promote-eval");
  running(r.watchdog, "bash", { timeout: 0 }, "promote-bash");
  running(r.watchdog, "eval", {}, "already-returned");
  r.watchdog.executionEnded({ toolCallId: "already-returned" });

  r.tick(SECOND);
  r.watchdog.sweep();
  expect(attempted).toEqual([]);
  r.tick(1);
  r.watchdog.sweep();
  r.tick(SECOND);
  r.watchdog.sweep();
  expect(attempted).toEqual(["promote-eval", "promote-bash"]);
});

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

test("each of the six paths closes the record, and a closed call is never overdue", () => {
  for (const closer of CLOSERS) {
    const r = rig();
    running(r.watchdog, "bash", { command: "sleep 100000" });
    expect(r.watchdog.openCalls()).toHaveLength(1);

    closer.close(r.watchdog);
    expect(r.watchdog.openCalls(), closer.name).toHaveLength(0);

    r.tick(10 * HOUR);
    r.watchdog.sweep();
    expect(r.told, closer.name).toEqual([]);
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

test("an implementer's subagent call open three hours is inside that role's bound", () => {
  const r = rig({ role: "implementer" });
  running(r.watchdog, "task", { prompt: "review the change" });
  r.tick(3 * HOUR);
  expect(
    callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limitsFor("implementer"))
  ).toBeUndefined();
  r.watchdog.sweep();
  expect(r.told).toEqual([]);

  r.tick(HOUR + SECOND);
  expect(
    callOverdue(r.watchdog.openCalls()[0] as StallCall, r.now(), limitsFor("implementer"))?.rule
  ).toEqual({ kind: "bound", boundMs: 4 * HOUR });
});

test("a bound of 0 offers no calls for promotion, deadline-judged calls included", () => {
  const r = rig({ limits: { callBoundMs: 0 } });
  running(r.watchdog, "eval", { code: "while True: pass" }, "toolu_1");
  running(r.watchdog, "bash", { command: "sleep 100000", pty: true, timeout: 30 }, "toolu_2");
  expect(r.watchdog.openCalls()).toEqual([]);

  r.tick(10 * HOUR);
  r.watchdog.sweep();
  expect(r.told).toEqual([]);
});

test("the watchdog leaves calls alone while the host reports itself idle", () => {
  const r = rig({ limits: { callBoundMs: SECOND } });
  running(r.watchdog, "custom_tool");
  r.idle = true;
  r.tick(2 * SECOND);
  r.watchdog.sweep();
  expect(r.told).toEqual([]);
  r.idle = false;
  r.watchdog.sweep();
  expect(r.told.map(({ call }) => call.toolCallId)).toEqual(["toolu_1"]);
});
