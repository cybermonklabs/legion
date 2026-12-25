import { expect, test } from "bun:test";
import { setImmediate } from "node:timers/promises";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  createStallWatchdog,
  type StallCall,
  type StallStepRecord,
  type StallWatchdog,
} from "@legion/pi-shared/stall-watchdog";
import { DEFAULT_STALL_LIMITS, defaultCallBoundMs } from "@legion/pi-shared/stall-watchdog-limits";
import { createStallAborter, STALL_RESTART_MESSAGE } from "./stall-abort";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const START = 1_793_000_000_000;

type SentMessage = {
  readonly message: Parameters<PiApi["sendMessage"]>[0];
  readonly options: Parameters<PiApi["sendMessage"]>[1];
};

function hostContext(abort?: (this: SessionContext) => void | Promise<void>): SessionContext {
  const prototype = abort === undefined ? {} : { abort };
  return Object.assign(Object.create(prototype), {
    cwd: "/workspace",
    ui: { notify: () => {} },
  }) as SessionContext;
}

test("waits for the host to finish aborting the current turn", async () => {
  let abortedOn: unknown;
  const host = Promise.withResolvers<void>();
  const context = hostContext(function abort(this: SessionContext) {
    abortedOn = this;
    return host.promise;
  });
  expect(Object.keys(context)).not.toContain("abort");

  const aborter = createStallAborter({ context: () => context, sendMessage: () => {} });
  let finished = false;
  const aborting = Promise.resolve(aborter.abortTurn()).then(() => {
    finished = true;
  });
  try {
    expect(abortedOn).toBe(context);
    await setImmediate();
    expect(finished).toBe(false);
  } finally {
    host.resolve();
    await aborting;
  }
  expect(finished).toBe(true);
});

test.each([
  ["no abort method", hostContext(), "abort"],
  ["no session context", undefined, "handler context"],
] as const)("refuses to abort a host with %s", async (_, context, reason) => {
  const aborter = createStallAborter({ context: () => context, sendMessage: () => {} });
  await expect(aborter.abortTurn()).rejects.toThrow(reason);
});

test("the message the worker sends itself is steered, starts a turn and is no user message", async () => {
  const sent: SentMessage[] = [];
  const aborter = createStallAborter({
    context: () => hostContext(),
    sendMessage: (message, options) => {
      sent.push({ message, options });
    },
  });

  await aborter.sendMessage(
    "Your turn was ended because its `bash` call (toolu_stuck) had no result."
  );

  expect(sent).toEqual([
    {
      message: {
        customType: STALL_RESTART_MESSAGE,
        content: "Your turn was ended because its `bash` call (toolu_stuck) had no result.",
        display: true,
      },
      options: { deliverAs: "steer", triggerTurn: true },
    },
  ]);
});

test("a message the host refuses throws, so the step records it", () => {
  const aborter = createStallAborter({
    context: () => hostContext(),
    sendMessage: () => {
      throw new Error("this session is shutting down");
    },
  });
  expect(() => aborter.sendMessage("anything")).toThrow("this session is shutting down");
});

interface LadderRig {
  readonly watchdog: StallWatchdog;
  readonly tick: (ms: number) => void;
  readonly steps: StallStepRecord[];
  readonly stopped: { readonly call: StallCall; readonly reason: string }[];
  readonly ended: string[];
  readonly aborts: number[];
  readonly sent: SentMessage[];
  readonly exitCodes: number[];
  readonly exitsWritten: number[];
}

function ladder(options: { abortsTurn: boolean; exitsRead?: number }): LadderRig {
  let clock = START;
  const steps: StallStepRecord[] = [];
  const stopped: { call: StallCall; reason: string }[] = [];
  const ended: string[] = [];
  const aborts: number[] = [];
  const sent: SentMessage[] = [];
  const exitCodes: number[] = [];
  const exitsWritten: number[] = [];
  let exits = options.exitsRead ?? 0;
  let watchdog: StallWatchdog | undefined;

  const context = options.abortsTurn
    ? hostContext(async () => {
        aborts.push(clock);
        watchdog?.assistantMessage({
          role: "assistant",
          stopReason: "aborted",
          errorMessage: "Interrupted by user",
        });
        watchdog?.turnEnded();
      })
    : hostContext();

  watchdog = createStallWatchdog({
    now: () => clock,
    limits: { ...DEFAULT_STALL_LIMITS, callBoundMs: defaultCallBoundMs("tester") },
    isIdle: () => false,
    processes: {
      tree: () => ({ read: true, processes: [] }),
      endCall: (call) => {
        ended.push(call.toolCallId);
        return 0;
      },
    },
    teller: {
      tellOverdue: () => ({ evidenceWritten: true, ownerTold: true }),
      recordStep: (record) => {
        steps.push(record);
      },
      tellStopped: (call, stop) => {
        stopped.push({ call, reason: stop.reason });
      },
    },
    aborter: createStallAborter({
      context: () => context,
      sendMessage: (message, messageOptions) => {
        sent.push({ message, options: messageOptions });
      },
    }),
    exits: {
      counter: {
        read: () => exits,
        write: (count) => {
          exitsWritten.push(count);
          exits = count;
          return true;
        },
      },
      exitProcess: (code) => {
        exitCodes.push(code);
      },
    },
    log: { debug: () => {}, warn: () => {} },
  });

  return {
    watchdog,
    tick: (ms) => {
      clock += ms;
    },
    steps,
    stopped,
    ended,
    aborts,
    sent,
    exitCodes,
    exitsWritten,
  };
}

function running(watchdog: StallWatchdog, toolCallId = "toolu_stuck"): void {
  const input = { command: "sleep 100000", pty: true };
  watchdog.callRequested({ toolName: "bash", toolCallId, input });
  watchdog.executionStarted({ toolName: "bash", toolCallId, args: input });
}

test("the second step ends the turn and sends the session a message naming the ended call", async () => {
  const rig = ladder({ abortsTurn: true });
  running(rig.watchdog);

  rig.tick(10 * MINUTE + SECOND);
  await rig.watchdog.sweep();
  expect(rig.ended).toEqual(["toolu_stuck"]);
  expect(rig.aborts).toEqual([]);

  rig.tick(2 * MINUTE);
  await rig.watchdog.sweep();
  expect(rig.aborts).toHaveLength(1);
  expect(rig.steps.map((step) => step.step)).toEqual(["end-processes", "abort-turn"]);
  expect(rig.steps[1]?.outcome).toContain("the turn was ended with the host's abort()");
  expect(rig.steps[1]?.outcome).toContain("the session was sent the message");

  expect(rig.sent).toHaveLength(1);
  const message = rig.sent[0]?.message as { customType: string; content: string };
  expect(message.customType).toBe(STALL_RESTART_MESSAGE);
  expect(message.content).toContain("toolu_stuck");
  expect(message.content).toContain("`bash`");
  expect(rig.sent[0]?.options).toEqual({ deliverAs: "steer", triggerTurn: true });

  expect(rig.watchdog.openCalls()).toEqual([]);
  rig.tick(2 * MINUTE);
  await rig.watchdog.sweep();
  expect(rig.exitCodes).toEqual([]);
  expect(rig.exitsWritten).toEqual([]);
  expect(rig.steps.map((step) => step.step)).toEqual(["end-processes", "abort-turn"]);
});

test("a call that ends after the first step never reaches the abort", async () => {
  const rig = ladder({ abortsTurn: true });
  running(rig.watchdog);

  rig.tick(10 * MINUTE + SECOND);
  await rig.watchdog.sweep();
  expect(rig.ended).toEqual(["toolu_stuck"]);

  rig.watchdog.executionEnded({ toolCallId: "toolu_stuck" });

  rig.tick(2 * MINUTE);
  await rig.watchdog.sweep();
  rig.tick(2 * MINUTE);
  await rig.watchdog.sweep();
  expect(rig.aborts).toEqual([]);
  expect(rig.sent).toEqual([]);
  expect(rig.exitCodes).toEqual([]);
  expect(rig.steps.map((step) => step.step)).toEqual(["end-processes"]);
});

test("an abort the host cannot make is recorded, and the ladder goes on to the last step", async () => {
  const rig = ladder({ abortsTurn: false });
  running(rig.watchdog);

  rig.tick(10 * MINUTE + SECOND);
  await rig.watchdog.sweep();
  rig.tick(2 * MINUTE);
  await rig.watchdog.sweep();

  expect(rig.steps[1]?.outcome).toContain(
    "the host's abort() failed: this host has no ctx.abort()"
  );
  expect(rig.sent).toHaveLength(1);
  expect(rig.aborts).toEqual([]);

  rig.tick(2 * MINUTE);
  await rig.watchdog.sweep();
  expect(rig.steps.map((step) => step.step)).toEqual([
    "end-processes",
    "abort-turn",
    "exit-process",
  ]);
  expect(rig.exitsWritten).toEqual([1]);
  expect(rig.exitCodes).toEqual([1]);
  expect(rig.stopped).toEqual([]);
});
