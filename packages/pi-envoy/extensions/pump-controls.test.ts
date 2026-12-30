import { expect, spyOn, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { LOOP_SLICE_MS, LoopSlice } from "@legion/pi-shared/loop-slice";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { settled, span, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { replayAnswer, sendStreamControl } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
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
const realNow = performance.now.bind(performance);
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

function holdFirstOrderingYield(ms: number) {
  const started = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  let spent = false;
  let holding = false;
  const clock = spyOn(performance, "now").mockImplementation(() => {
    const now = realNow();
    if (spent) return now;
    const stack = new Error().stack;
    if (!stack?.includes("spent") || !stack.includes("agent-stream.ts:")) return now;
    spent = true;
    return now + LOOP_SLICE_MS;
  });
  const claim = (caller: string) => {
    if (!spent || holding || !new Error().stack?.includes(caller)) return false;
    holding = true;
    started.resolve();
    return true;
  };
  const originalNext = LoopSlice.prototype.next;
  const next = spyOn(LoopSlice.prototype, "next").mockImplementation(async function (
    this: LoopSlice
  ) {
    if (!claim("agent-stream.ts:")) return originalNext.call(this);
    await Bun.sleep(ms);
    try {
      await originalNext.call(this);
    } finally {
      released.resolve();
    }
  });
  const originalTimeout = globalThis.setTimeout;
  const timeout = spyOn(globalThis, "setTimeout").mockImplementation(((
    callback: (...args: unknown[]) => void,
    delay?: number,
    ...args: unknown[]
  ) => {
    if (delay !== 0 || !claim("continueOrdering")) {
      return originalTimeout(callback, delay, ...args);
    }
    return originalTimeout(() => {
      try {
        callback(...args);
      } finally {
        released.resolve();
      }
    }, ms);
  }) as typeof setTimeout);
  return {
    started: started.promise,
    released: released.promise,
    restore: async () => {
      timeout.mockRestore();
      next.mockRestore();
      clock.mockRestore();
      if (holding) await released.promise;
      await settle();
    },
  };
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

function expectMessage(answer: Awaited<ReturnType<typeof replayAnswer>>, id: string) {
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
  const walk = holdFirstOrderingYield(1_000);
  try {
    const answer = await replayAnswer(SESSION, "inbox-pump-yield");
    await settled("the first ordering continuation to be held", walk.started);
    expectMessage(answer, LAST_LONG_ROW);
    expect(answer.earlier).toEqual(expect.any(String));
  } finally {
    await walk.restore();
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
  const walk = holdFirstOrderingYield(2_000);
  const inbox = "inbox-pump-deadline";
  let answeredAt: number | undefined;
  natsState.onPublish = (subject) => {
    if (subject === inbox) answeredAt ??= realNow();
  };
  try {
    const before = natsState.published.length;
    host.restore();
    const requestedAt = realNow();
    const answer = await replayAnswer(SESSION, inbox, { watch: false });
    await settled("the deadline walk to have reached its first yield", walk.started);
    expect(answer.frames).toEqual([]);
    expect((answeredAt ?? Infinity) - requestedAt).toBeLessThanOrEqual(1_600);
    expect(notices(before)).toEqual([]);

    const recovered = await until(
      "a recovery notice after the pending replay reply",
      rowProbe(() => notices(before)[0])
    );
    expect(recovered).toBeGreaterThan(Math.max(...host.earlier));
    const next = await replayAnswer(SESSION, "inbox-pump-recovered", { watch: false });
    expectMessage(next, LAST_LONG_ROW);
    expect(notices(before)).toEqual([recovered]);
  } finally {
    natsState.onPublish = undefined;
    await walk.restore();
    await host.stop();
  }
});

test("T15d a timed-out viewer receives one fresh notice while another replay waits", async () => {
  let reads = 0;
  const host = await bootWithAnnouncedHistory(() => {
    reads += 1;
  });
  const walk = holdFirstOrderingYield(2_000);
  const firstInbox = "inbox-pump-concurrent-a";
  const secondInbox = "inbox-pump-concurrent-b";
  try {
    const before = natsState.published.length;
    host.restore();
    const readsBefore = reads;
    sendStreamControl(SESSION, "replay", firstInbox);
    await settled("the shared walk to reach its first yield", walk.started);
    await span(1_000, "stagger the two replay deadlines across the held continuation");
    sendStreamControl(SESSION, "replay", secondInbox);
    await until(
      "both replay requests to reach command refresh",
      rowProbe(() => reads >= readsBefore + 2)
    );
    expect(publishedOn(firstInbox)).toBe(false);
    expect(publishedOn(secondInbox)).toBe(false);

    const answer = await until(
      "both viewer replies",
      rowProbe(() => {
        const first = natsState.published.find(({ subject }) => subject === firstInbox);
        const second = natsState.published.find(({ subject }) => subject === secondInbox);
        return first === undefined || second === undefined ? undefined : ([first, second] as const);
      })
    );
    const decoder = new TextDecoder();
    expect(JSON.parse(decoder.decode(answer[0].data))).toMatchObject({ frames: [] });
    expect(JSON.parse(decoder.decode(answer[1].data))).toMatchObject({
      frames: expect.arrayContaining([
        expect.objectContaining({
          kind: "message",
          message: expect.objectContaining({ id: LAST_LONG_ROW }),
        }),
      ]),
    });
    const recovered = await until(
      "the shared recovery notice",
      rowProbe(() => notices(before)[0])
    );
    expect(recovered).toBeGreaterThan(Math.max(...host.earlier));
    expect(notices(before)).toEqual([recovered]);
  } finally {
    await walk.restore();
    await host.stop();
  }
});

test.each(["session switch", "same-session transport replacement"] as const)(
  "T15d %s invalidates a deferred replay before it can publish",
  async (move) => {
    const host = await boot(compactedBranch());
    const walk = holdFirstOrderingYield(2_000);
    const oldInbox = "inbox-pump-obsolete";
    const old = natsState.controls.get(agentStreamControlSubject(SESSION));
    try {
      const requestedAt = realNow();
      sendStreamControl(SESSION, "replay", oldInbox);
      await settled("the original replay to wait on ordering", walk.started);
      expect(publishedOn(oldInbox)).toBe(false);

      const currentSession = move === "session switch" ? "ses_pump_after_switch" : SESSION;
      if (move === "session switch") {
        await host.switchSession(currentSession);
      } else {
        const connection = natsState.connections[0];
        if (connection === undefined || old === undefined)
          throw new Error("Expected the original transport");
        await connection.close();
        old.end();
      }
      await until(
        "the active control subscription after the move",
        rowProbe(() => {
          const current = natsState.controls.get(agentStreamControlSubject(currentSession));
          return current !== old && current?.active() === true;
        })
      );
      expect(realNow() - requestedAt).toBeLessThan(1_500);
      await settled("the old ordering continuation to resume", walk.released);
      const current = await replayAnswer(currentSession, "inbox-pump-current", { watch: false });
      expectMessage(current, move === "session switch" ? "a100" : LAST_LONG_ROW);
      await settle();
      expect(publishedOn(oldInbox)).toBe(false);
    } finally {
      await walk.restore();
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
