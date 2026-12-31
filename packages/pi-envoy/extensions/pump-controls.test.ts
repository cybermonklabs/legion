import { expect, spyOn, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_REPLAY_WAIT_MS,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { LoopSlice } from "@legion/pi-shared/loop-slice";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { replayAnswer, sendStreamControl } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
  type PassClock,
  rowProbe,
  rowSessionShutdown,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import { natsState } from "../test/listener-stand-in";

useExtensionHarness();

const SESSION = "ses_pump";
const LAST_LONG_ROW = "a1199";
const replayNotice = z.object({ kind: z.literal("replay-needed"), seq: z.number() });

function branchWithMessages(count: number) {
  return Array.from({ length: count }, (_, index) => ({
    id: `entry-${index}`,
    message: {
      content: [{ type: "text", text: `Transcript row ${index}` }],
      role: "assistant",
      timestamp: 100 + index,
    },
    parentId: index === 0 ? null : `entry-${index - 1}`,
    type: "message",
  }));
}

const compactedBranch = () => [
  ...branchWithMessages(1_100),
  { firstKeptEntryId: "entry-800", id: "compaction", parentId: "entry-1099", type: "compaction" },
];

async function boot(branch: readonly unknown[], onCommands?: () => void) {
  const restoreEnv = captureEnvironment(["ENVOY_RESUBSCRIBE_DELAY_MS"]);
  process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
  const fixture = createPi();
  try {
    const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?agent-stream-pump");
    await envoyExtension({
      ...fixture.pi,
      ...(onCommands === undefined
        ? {}
        : {
            getCommands: () => {
              onCommands();
              return [];
            },
            sendUserInput: async () => ({ handled: true }),
          }),
    });
  } finally {
    restoreEnv();
  }
  const base = sessionContext(SESSION);
  let context = {
    ...base,
    sessionManager: {
      ...base.sessionManager,
      getBranch: () => branch,
      getEntries: () => [...branch, ...fixture.lines],
    },
  };
  const stop = rowSessionShutdown(fixture, () => context);
  const start = fixture.handlers.get("session_start");
  if (start === undefined) throw new Error("The extension did not register session_start");
  await start({}, context);
  return {
    stop,
    switchSession: async (session: string) => {
      const move = fixture.handlers.get("session_switch");
      if (move === undefined) throw new Error("The extension did not register session_switch");
      const next = sessionContext(session);
      const nextBranch = branchWithMessages(1);
      context = {
        ...next,
        sessionManager: {
          ...next.sessionManager,
          getBranch: () => nextBranch,
          getEntries: () => [...nextBranch, ...next.sessionManager.getEntries()],
        },
      };
      await move({ reason: "new" }, context);
    },
  };
}

function holdFirstOrderingYield() {
  const started = Promise.withResolvers<void>();
  let streamCalls = 0;
  let state: "armed" | "yielding" | "held" | "released" = "armed";
  let resume: (() => void) | undefined;
  const during = <T>(work: () => T): T => {
    streamCalls += 1;
    try {
      return work();
    } finally {
      streamCalls -= 1;
    }
  };
  const spent = Object.getOwnPropertyDescriptor(LoopSlice.prototype, "spent");
  const readSpent = spent?.get;
  if (spent === undefined || readSpent === undefined) {
    throw new Error("LoopSlice keeps no spent getter");
  }
  Object.defineProperty(LoopSlice.prototype, "spent", {
    configurable: true,
    get(this: LoopSlice): boolean {
      if (streamCalls === 0 || state !== "armed") return readSpent.call(this);
      state = "yielding";
      return true;
    },
  });
  const hold = (continuation: () => void): void => {
    state = "held";
    resume = continuation;
    started.resolve();
  };
  const originalRequest = AgentStreamPublisher.prototype.requestReplay;
  const request = spyOn(AgentStreamPublisher.prototype, "requestReplay").mockImplementation(
    function (this: AgentStreamPublisher, session: string) {
      return during(() => originalRequest.call(this, session));
    }
  );
  const originalViewer = AgentStreamPublisher.prototype.noteViewer;
  const viewer = spyOn(AgentStreamPublisher.prototype, "noteViewer").mockImplementation(function (
    this: AgentStreamPublisher
  ) {
    during(() => originalViewer.call(this));
  });
  const originalNext = LoopSlice.prototype.next;
  const next = spyOn(LoopSlice.prototype, "next").mockImplementation(function (this: LoopSlice) {
    if (state !== "yielding") return originalNext.call(this);
    const resumed = Promise.withResolvers<void>();
    hold(resumed.resolve);
    return resumed.promise.then(() => originalNext.call(this));
  });
  const originalTimeout = globalThis.setTimeout;
  const timeout = spyOn(globalThis, "setTimeout").mockImplementation(((
    callback: (...args: unknown[]) => void,
    delay?: number,
    ...args: unknown[]
  ) => {
    if (state !== "yielding" || delay !== 0) return originalTimeout(callback, delay, ...args);
    hold(() => callback(...args));
    return originalTimeout(() => undefined, 0);
  }) as typeof setTimeout);
  const release = (): void => {
    const continuation = resume;
    resume = undefined;
    state = "released";
    continuation?.();
  };
  return {
    started: started.promise,
    requests: () => request.mock.calls.length,
    during,
    release,
    restore: (): void => {
      timeout.mockRestore();
      next.mockRestore();
      viewer.mockRestore();
      request.mockRestore();
      Object.defineProperty(LoopSlice.prototype, "spent", spent);
      release();
    },
  };
}

interface ReplayReply {
  readonly frames: readonly unknown[];
  readonly earlier?: string | null;
}

function replyOn(inbox: string): ReplayReply | undefined {
  const reply = natsState.published.find(({ subject }) => subject === inbox);
  return reply === undefined ? undefined : JSON.parse(new TextDecoder().decode(reply.data));
}

async function answerOn(clock: PassClock, inbox: string): Promise<ReplayReply> {
  await clock.wait(`the replay answer on ${inbox}`, () => publishedOn(inbox));
  const answer = replyOn(inbox);
  if (answer === undefined) throw new Error(`no answer on ${inbox}`);
  return answer;
}

function notices(from = 0) {
  const subject = agentStreamFramesSubject(SESSION);
  return natsState.published.slice(from).flatMap((entry) => {
    if (entry.subject !== subject) return [];
    const parsed = replayNotice.safeParse(JSON.parse(new TextDecoder().decode(entry.data)));
    return parsed.success ? [parsed.data.seq] : [];
  });
}

const publishedOn = (inbox: string) => natsState.published.some(({ subject }) => subject === inbox);

function expectMessage(answer: ReplayReply, id: string) {
  expect(answer.frames).toContainEqual(
    expect.objectContaining({ kind: "message", message: expect.objectContaining({ id }) })
  );
}

async function bootWithAnnouncedHistory(onCommands?: () => void) {
  let restoreAgain: (() => void) | undefined;
  const original = AgentStreamPublisher.prototype.restore;
  const capture = spyOn(AgentStreamPublisher.prototype, "restore").mockImplementation(function (
    this: AgentStreamPublisher,
    ...args: Parameters<typeof original>
  ) {
    if (args[2] !== undefined) restoreAgain = () => void original.apply(this, args);
    return original.apply(this, args);
  });
  try {
    const host = await boot(compactedBranch(), onCommands);
    const restore = restoreAgain;
    if (restore === undefined) throw new Error("The compaction did not attach a whole-branch walk");
    sendStreamControl(SESSION, "watch");
    const earlier = await until(
      "the previous replay-needed notice on the attached history",
      rowProbe(() => (notices().length > 0 ? notices() : undefined))
    );
    return { ...host, restore, earlier };
  } finally {
    capture.mockRestore();
  }
}

test("T15a first replay includes the retained tail and cursor during a yielding restore", async () => {
  const host = await boot(compactedBranch());
  try {
    await onPassClock(async (clock) => {
      const walk = holdFirstOrderingYield();
      const inbox = "inbox-pump-yield";
      try {
        sendStreamControl(SESSION, "watch");
        sendStreamControl(SESSION, "replay", inbox);
        await clock.waitOn("the first ordering continuation to be held", walk.started);
        walk.release();
        const answer = await answerOn(clock, inbox);
        expectMessage(answer, LAST_LONG_ROW);
        expect(answer.earlier).toEqual(expect.any(String));
      } finally {
        walk.restore();
      }
    });
  } finally {
    await host.stop();
  }
});

test("T15b first replay arms a warm branch without a watch", async () => {
  const host = await boot(branchWithMessages(1));
  try {
    const answer = await replayAnswer(SESSION, "inbox-pump-warm", { watch: false });
    expectMessage(answer, "a100");
  } finally {
    await host.stop();
  }
});

test("T15c first replay after the watch expires re-arms the branch", async () => {
  const host = await boot(branchWithMessages(1));
  const at = Date.now();
  const clock = spyOn(Date, "now").mockReturnValue(at);
  try {
    expectMessage(await replayAnswer(SESSION, "inbox-pump-arm"), "a100");
    clock.mockReturnValue(at + 30_001);
    const answer = await replayAnswer(SESSION, "inbox-pump-expired", { watch: false });
    expectMessage(answer, "a100");
  } finally {
    clock.mockRestore();
    await host.stop();
  }
});

test("T15d a timed-out replay advances the previously announced recovery watermark", async () => {
  const host = await bootWithAnnouncedHistory();
  const inbox = "inbox-pump-deadline";
  try {
    await onPassClock(async (clock) => {
      const walk = holdFirstOrderingYield();
      try {
        const before = natsState.published.length;
        walk.during(() => host.restore());
        await clock.waitOn("the deadline walk to have reached its first yield", walk.started);
        sendStreamControl(SESSION, "replay", inbox);
        await clock.wait("the replay to wait on the held walk", () => walk.requests() === 1);

        await clock.advance(AGENT_STREAM_REPLAY_WAIT_MS - 1);
        expect(publishedOn(inbox)).toBe(false);
        await clock.advance(1);
        expect(replyOn(inbox)?.frames).toEqual([]);
        expect(notices(before)).toEqual([]);

        walk.release();
        await clock.wait(
          "a recovery notice after the pending replay reply",
          () => notices(before).length > 0
        );
        const [recovered] = notices(before);
        expect(recovered).toBeGreaterThan(Math.max(...host.earlier));
        sendStreamControl(SESSION, "replay", "inbox-pump-recovered");
        expectMessage(await answerOn(clock, "inbox-pump-recovered"), LAST_LONG_ROW);
        expect(notices(before)).toEqual([recovered]);
      } finally {
        walk.restore();
      }
    });
  } finally {
    await host.stop();
  }
});

test("T15d a timed-out viewer receives one fresh notice while another replay waits", async () => {
  let reads = 0;
  const host = await bootWithAnnouncedHistory(() => {
    reads += 1;
  });
  const firstInbox = "inbox-pump-concurrent-a";
  const secondInbox = "inbox-pump-concurrent-b";
  try {
    await onPassClock(async (clock) => {
      const walk = holdFirstOrderingYield();
      try {
        const before = natsState.published.length;
        walk.during(() => host.restore());
        await clock.waitOn("the shared walk to reach its first yield", walk.started);
        const readsBefore = reads;
        sendStreamControl(SESSION, "replay", firstInbox);
        await clock.wait("the first replay to wait on the held walk", () => walk.requests() === 1);
        await clock.advance(1_000);
        sendStreamControl(SESSION, "replay", secondInbox);
        await clock.wait("the second replay to wait on the held walk", () => walk.requests() === 2);
        expect(reads).toBe(readsBefore + 2);
        expect(publishedOn(firstInbox)).toBe(false);
        expect(publishedOn(secondInbox)).toBe(false);

        await clock.advance(AGENT_STREAM_REPLAY_WAIT_MS - 1_000 - 1);
        expect(publishedOn(firstInbox)).toBe(false);
        await clock.advance(1);
        expect(replyOn(firstInbox)?.frames).toEqual([]);
        expect(publishedOn(secondInbox)).toBe(false);

        walk.release();
        expectMessage(await answerOn(clock, secondInbox), LAST_LONG_ROW);
        await clock.wait("the shared recovery notice", () => notices(before).length > 0);
        const [recovered] = notices(before);
        expect(recovered).toBeGreaterThan(Math.max(...host.earlier));
        expect(notices(before)).toEqual([recovered]);
      } finally {
        walk.restore();
      }
    });
  } finally {
    await host.stop();
  }
});

test.each(["session switch", "same-session transport replacement"] as const)(
  "T15d %s invalidates a deferred replay before it can publish",
  async (move) => {
    const host = await boot(compactedBranch());
    const oldInbox = "inbox-pump-obsolete";
    const old = natsState.controls.get(agentStreamControlSubject(SESSION));
    try {
      await onPassClock(async (clock) => {
        const walk = holdFirstOrderingYield();
        try {
          const requestedAt = performance.now();
          sendStreamControl(SESSION, "replay", oldInbox);
          await clock.waitOn("the original replay to wait on ordering", walk.started);
          expect(publishedOn(oldInbox)).toBe(false);

          const currentSession = move === "session switch" ? "ses_pump_after_switch" : SESSION;
          const moving = async () => {
            if (move === "session switch") {
              await host.switchSession(currentSession);
              return;
            }
            const connection = natsState.connections[0];
            if (connection === undefined || old === undefined)
              throw new Error("Expected the original transport");
            await connection.close();
            old.end();
          };
          await clock.stepping("the move", moving(), AGENT_STREAM_REPLAY_WAIT_MS / 2);
          await clock.steppingUntil(
            "the active control subscription after the move",
            () => {
              const current = natsState.controls.get(agentStreamControlSubject(currentSession));
              return current !== old && current?.active() === true;
            },
            AGENT_STREAM_REPLAY_WAIT_MS / 2
          );
          expect(performance.now() - requestedAt).toBeLessThan(AGENT_STREAM_REPLAY_WAIT_MS);

          walk.release();
          await clock.advance(AGENT_STREAM_REPLAY_WAIT_MS);
          sendStreamControl(currentSession, "replay", "inbox-pump-current");
          const current = await answerOn(clock, "inbox-pump-current");
          expectMessage(current, move === "session switch" ? "a100" : LAST_LONG_ROW);
          await clock.turns(25, "the old replay to have had its chance to publish");
          expect(publishedOn(oldInbox)).toBe(false);
        } finally {
          walk.restore();
        }
      });
    } finally {
      await host.stop();
    }
  }
);

test("T15d the Pi pump answers history and Interrupt while a replay waits", async () => {
  const original = AgentStreamPublisher.prototype.requestReplay;
  const readiness = Promise.withResolvers<void>();
  const host = await boot(branchWithMessages(1));
  const capture = spyOn(AgentStreamPublisher.prototype, "requestReplay");
  const replyOn = (subject: string): unknown => {
    const reply = natsState.published.find((message) => message.subject === subject);
    return reply === undefined ? undefined : JSON.parse(new TextDecoder().decode(reply.data));
  };
  try {
    await replayAnswer(SESSION, "inbox-pump-watched");
    capture.mockImplementation(function (this: AgentStreamPublisher, session: string) {
      this.trackReady(readiness.promise);
      return original.call(this, session);
    });
    const control = natsState.controls.get(agentStreamControlSubject(SESSION));
    if (control === undefined) throw new Error("Expected the real Pi pump subscription");
    sendStreamControl(SESSION, "replay", "inbox-pump-awaiting");
    control.push(
      JSON.stringify({
        before: AGENT_STREAM_HISTORY_PROBE,
        type: "history",
        v: AGENT_STREAM_PROTOCOL,
      }),
      "inbox-pump-history"
    );
    control.push(
      JSON.stringify({ turnId: "old-turn", type: "interrupt", v: AGENT_STREAM_PROTOCOL }),
      "inbox-pump-interrupt"
    );
    await settle();
    expect(replyOn("inbox-pump-history")).toMatchObject({ kind: "history", session_id: SESSION });
    expect(replyOn("inbox-pump-interrupt")).toEqual({
      outcome: "nothing_to_stop",
      v: AGENT_STREAM_PROTOCOL,
    });
    expect(replyOn("inbox-pump-awaiting")).toBeUndefined();
    readiness.resolve();
    await until(
      "the deferred replay after both later replies",
      rowProbe(() => publishedOn("inbox-pump-awaiting"))
    );
  } finally {
    readiness.resolve();
    capture.mockRestore();
    await host.stop();
  }
});
