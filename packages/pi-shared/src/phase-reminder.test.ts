import { afterEach, expect, jest, test } from "bun:test";
import { EnvelopeSchema } from "@legion/contracts";
import type { LegionClaimTask, LegionOwed, LegionWaitNews } from "@legion/contracts/legion-api";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { brokerCredential, forgetBrokerClients } from "@legion/envoy-client/broker-credential";
import {
  createEnvoyClient,
  EnvoyApiError,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { brokerStandIns } from "../../envoy-client/src/__tests__/broker-stand-ins";
import {
  rateLimitedReminderEntry,
  reminderRateLimit,
  reminderReplies,
} from "../test/phase-reminder-replies";
import {
  createLegionDaemonClient,
  type OwedInput,
  type TaskInput,
  type WaitNewsInput,
} from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import {
  createPhaseReminder,
  type EnvoyPublish,
  OWED_READ_BOUND_MS,
  ompReminderSender,
  type PhaseReminder,
} from "./phase-reminder";
import {
  type PhaseStallEntry,
  phaseStallEntryFrom,
  quietReminderText,
  reminderText,
} from "./phase-stall";
import { DEFAULT_STALL_LIMITS } from "./stall-limits";
import { TaskReportStore, taskReportWaits } from "./task-report-store";

const brokerFixtures = brokerStandIns("phase-reminder-r7-");

afterEach(() => {
  jest.useRealTimers();
});

const CONTRACT = 60;
const reportState = temporaryDirectories("legion-reminder-report");

const implementer = {
  sessionID: "ses_implementer",
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  secret: "secret",
  claimToken: "legion-legion-legion-208-implementer",
  generation: 1,
} as const;

const architect: ClaimCapability = {
  ...implementer,
  role: "architect",
  claimToken: "legion-legion-legion-208-architect",
};

const WORK = "the implementing phase of LEGION-208";
const OWES: LegionOwed = { owes: true, work: WORK };
const OWES_NOTHING: LegionOwed = { owes: false, work: "" };

const said = (text: string) => ({ kind: "settle", lastAssistantText: text }) as const;

const inBackground = (text: string) =>
  ({ kind: "settle", lastAssistantText: text, backgroundWork: true }) as const;

const UNREAD_LINE = "legion: the daemon did not say what this claim owes; no reminder is sent";

const unreachable = async (): Promise<LegionOwed> => {
  throw new Error("connect ECONNREFUSED");
};

const TASK =
  "Working copy: /workspace/LEGION-208\n\nImplement task a of the plan. Resume the existing phase work.";
const NO_TASK: LegionClaimTask = { task: "" };
const recordedTask = (task: string) =>
  `You are between turns. This is the task Legion holds for your current step. Do it now:\n\n${task}`;
const TASK_UNREAD_LINE = "legion: the daemon did not say what task it records for this claim";

// If this test fails because it is brittle, delete it.
test("the owed check aborts a daemon request that outlives its bound, and reminds no one", async () => {
  const handed: AbortSignal[] = [];
  const asked: OwedInput[] = [];
  const warned: string[] = [];
  const reminder = createPhaseReminder({
    sendReminder: () => {},
    armTimer: () => {},
    saveEntry: () => {},
    claim: () => implementer,
    readOwed: (input, signal) => {
      asked.push(input);
      handed.push(signal);
      return new Promise<LegionOwed>(() => {});
    },
    readTask: async () => {
      throw new Error("no task is read in this case");
    },
    reportNews: async () => {
      throw new Error("no wait was declared in this case");
    },
    publisher: async () => undefined,
    project: "LEGION",
    limits: DEFAULT_STALL_LIMITS,
    log: { debug: () => {}, warn: (message) => warned.push(message), error: () => {} },
    wakeChanged: () => {},
    owedBoundMs: 20,
  });

  const continuation = await reminder.settle(said("Pushed."));

  expect(continuation).toBeUndefined();
  expect(asked).toEqual([
    {
      claimToken: "legion-legion-legion-208-implementer",
      sessionId: "ses_implementer",
      secret: "secret",
    },
  ]);
  expect(handed).toHaveLength(1);
  expect(handed[0]?.aborted).toBe(true);
  expect((handed[0]?.reason as Error | undefined)?.message).toBe("no answer within 20ms");
  expect(warned).toEqual([UNREAD_LINE]);
});

function overDaemon(answer: typeof fetch) {
  const routes: string[] = [];
  const warned: string[] = [];
  const recording = (async (input, init) => {
    routes.push(new URL(input.toString()).pathname);
    return answer(input, init);
  }) as typeof fetch;
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: recording,
  });
  const reminder = createPhaseReminder({
    sendReminder: () => {},
    armTimer: () => {},
    saveEntry: () => {},
    claim: () => implementer,
    readOwed: (input, signal) => daemon.owed(input, { signal }),
    readTask: (input, signal) => daemon.task(input, { signal }),
    reportNews: (input, signal) => daemon.waitNews(input, { signal }),
    publisher: async () => undefined,
    project: "LEGION",
    limits: DEFAULT_STALL_LIMITS,
    log: { debug: () => {}, warn: (message) => warned.push(message), error: () => {} },
    wakeChanged: () => {},
  });
  return { reminder, routes, warned };
}

// If this test fails because it is brittle, delete it.
test("the owed check asks one route: the answer names the work, a transport failure is the read that failed", async () => {
  const answered = overDaemon((async (_input, _init) => Response.json(OWES)) as typeof fetch);

  expect(await answered.reminder.settle(said("Pushed."))).toBe(reminderText("Pushed.", WORK));
  expect(answered.routes).toEqual(["/legion/v1/claims/owed"]);
  expect(answered.warned).toEqual([]);

  const failed = overDaemon((async (_input, _init): Promise<Response> => {
    throw new TypeError("fetch failed");
  }) as typeof fetch);

  expect(await failed.reminder.settle(said("Pushed."))).toBeUndefined();
  expect(failed.routes).toEqual(["/legion/v1/claims/owed"]);
  expect(failed.warned).toEqual([UNREAD_LINE]);
});

test("a retired claim's empty owed answer causes no warning, unlike a live claim's 403", async () => {
  const retired = overDaemon((async (_input, _init) =>
    Response.json(OWES_NOTHING)) as typeof fetch);
  expect(await retired.reminder.settle(said("Pushed."))).toBeUndefined();
  expect(retired.routes).toEqual(["/legion/v1/claims/owed"]);
  expect(retired.warned).toEqual([]);

  const live = overDaemon((async (_input, _init) =>
    Response.json({ error: "Invalid session secret" }, { status: 403 })) as typeof fetch);
  expect(await live.reminder.settle(said("Pushed."))).toBeUndefined();
  expect(live.routes).toEqual(["/legion/v1/claims/owed"]);
  expect(live.warned).toEqual([UNREAD_LINE]);
});

interface ArmedTimer {
  readonly callback: () => void | Promise<void>;
  readonly delayMs: number;
}

interface WarnLine {
  readonly message: string;
  readonly context: Record<string, unknown> | undefined;
}

interface Rig {
  readonly reminder: PhaseReminder;
  readonly timers: ArmedTimer[];
  readonly sent: string[];
  readonly entries: PhaseStallEntry[];
  readonly published: PublishInput[];
  readonly warnings: WarnLine[];
  readonly errors: WarnLine[];
  readonly asked: () => number;
  readonly wakesChanged: () => number;
  readonly taskReads: TaskInput[];
}

const forgetOf = (input: TaskInput): string | undefined =>
  "forget" in input ? input.forget : undefined;

const carriedOf = (input: TaskInput): string | undefined =>
  "carried" in input ? input.carried : undefined;

const listed = (values: readonly (string | undefined)[]): string[] =>
  values.filter((value) => value !== undefined);

function rig(options: {
  readonly sendReminder?: (
    reminder: string,
    failed: (error: unknown) => void,
    deliveryId: string | undefined
  ) => void | Promise<void>;
  readonly turnPending?: () => boolean;
  readonly retainsCards?: boolean;
  readonly publish?: EnvoyPublish;
  readonly owed?: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly observeOwedWait?: (waitId: string | undefined) => void;
  readonly restore?: PhaseStallEntry;
  readonly reportNews?: (input: WaitNewsInput, signal: AbortSignal) => Promise<LegionWaitNews>;
  readonly task?: (input: TaskInput, signal: AbortSignal) => Promise<LegionClaimTask>;
  readonly taskBoundMs?: number;
  readonly architectAfter?: number;
  readonly owedBoundMs?: number;
  readonly buildPublisher?: () => Promise<void>;
  readonly claim?: () => ClaimCapability | undefined;
  readonly now?: () => number;
}): Rig {
  const timers: ArmedTimer[] = [];
  const sent: string[] = [];
  const entries: PhaseStallEntry[] = [];
  const published: PublishInput[] = [];
  const warnings: WarnLine[] = [];
  const errors: WarnLine[] = [];
  const taskReads: TaskInput[] = [];
  let asked = 0;
  let wakesChanged = 0;
  const reminder = createPhaseReminder({
    sendReminder: (text, failed, deliveryId) => {
      sent.push(text);
      return options.sendReminder?.(text, failed, deliveryId);
    },
    armTimer: (callback, delayMs) => {
      timers.push({ callback, delayMs });
    },
    saveEntry: (entry) => entries.push(entry),
    claim: options.claim ?? (() => implementer),
    readOwed: (input, signal) => {
      asked += 1;
      return options.owed === undefined ? Promise.resolve(OWES) : options.owed(input, signal);
    },
    ...(options.observeOwedWait === undefined ? {} : { observeOwedWait: options.observeOwedWait }),
    readTask: (input, signal) => {
      taskReads.push(input);
      return options.task === undefined ? Promise.resolve(NO_TASK) : options.task(input, signal);
    },
    reportNews: (input, signal) => {
      if (options.reportNews === undefined) throw new Error("no wait was declared in this case");
      return options.reportNews(input, signal);
    },
    publisher: async () => {
      await options.buildPublisher?.();
      return async (input) => {
        published.push(input);
        return options.publish === undefined ? {} : options.publish(input);
      };
    },
    project: "legion",
    limits: { ...DEFAULT_STALL_LIMITS, architectAfter: options.architectAfter ?? 2 },
    log: {
      debug: () => {},
      warn: (message, context) => {
        warnings.push({ message, context });
      },
      error: (message, context) => {
        errors.push({ message, context });
      },
    },
    wakeChanged: () => {
      wakesChanged += 1;
    },
    ...(options.owedBoundMs === undefined ? {} : { owedBoundMs: options.owedBoundMs }),
    ...(options.taskBoundMs === undefined ? {} : { taskBoundMs: options.taskBoundMs }),
    ...(options.now === undefined ? {} : { now: options.now }),
    ...(options.turnPending === undefined ? {} : { turnPending: options.turnPending }),
    ...(options.retainsCards === undefined ? {} : { retainsCards: options.retainsCards }),
  });
  if (options.restore !== undefined) reminder.restore(options.restore);
  return {
    reminder,
    timers,
    sent,
    entries,
    published,
    warnings,
    errors,
    asked: () => asked,
    wakesChanged: () => wakesChanged,
    taskReads,
  };
}

function fireLast(timers: readonly ArmedTimer[]): void | Promise<void> {
  const timer = timers.at(-1);
  if (timer === undefined) throw new Error("no timer is armed");
  return timer.callback();
}

// If this test fails because it is brittle, delete it.
test("a claim the daemon says owes work is reminded of the work the daemon named", async () => {
  const { reminder, timers, sent } = rig({});

  const continuation = await reminder.settle(said("Pushed."));
  expect(continuation).toBe(reminderText("Pushed.", WORK));
  expect(continuation).toContain(`Your turn ended with ${WORK} still owed`);

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(sent).toEqual([reminderText("Still here.", WORK)]);
});

// If this test fails because it is brittle, delete it.
test("a dropped continuation is uncounted and delivered once by the next reminder timer", async () => {
  const now = Date.UTC(2026, 10, 30, 12);
  const { reminder, timers, sent, entries } = rig({ now: () => now });
  const text = '<invoke name="read">';
  const continuation = await reminder.settle(said(text));
  expect(continuation).toBe(reminderText(text, WORK));
  expect(continuation).toContain("written as text");
  expect(entries.map((entry) => entry.count)).toEqual([0, 1]);
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });

  expect(reminder.continuationDropped()).toBe(true);
  expect(entries.map((entry) => entry.count)).toEqual([0, 1, 0]);
  const delay = DEFAULT_STALL_LIMITS.reminderMs;
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: new Date(now + delay).toISOString() });

  expect(reminder.continuationDropped()).toBe(false);
  expect(timers.map((timer) => timer.delayMs)).toEqual([delay]);
  await fireLast(timers);
  expect(sent).toEqual([reminderText(text, WORK)]);
  expect(entries.at(-1)?.count).toBe(1);
});

// If this test fails because it is brittle, delete it.
test("a continuation is not dropped once its turn starts", async () => {
  const { reminder, timers, entries } = rig({});
  expect(await reminder.settle(said("Pushed."))).toBe(reminderText("Pushed.", WORK));

  reminder.turnStarted();

  expect(reminder.continuationDropped()).toBe(false);
  expect(entries.at(-1)?.count).toBe(1);
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(timers).toEqual([]);
});

test("a claim the daemon says owes nothing is reminded of nothing, at the continuation or a timer", async () => {
  const { reminder, timers, sent, asked } = rig({ owed: async () => OWES_NOTHING });

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  expect(await reminder.settle(inBackground("Started the build."))).toBeUndefined();
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(asked()).toBe(3);
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
});

test("work is reminded of nothing while its agent knows that its report waits for Dispatch", async () => {
  const owed = async () => ({ ...OWES, workId: "task-1" });
  const { reminder, sent, timers } = rig({ owed });
  const session = implementer.sessionID;
  const store = new TaskReportStore({ DISPATCH_STATE_DIR: reportState() }, session);
  const work = { launch: 1, binding_id: "00000000-0000-4000-8000-000000000402" };
  const run = "00000000-0000-4000-8000-000000000401";
  const report = store.save(
    [session, implementer.issue, run, work.launch, work.binding_id, null],
    "reports",
    "",
    { ...work, summary: "Implemented." }
  );
  const { promise: retry, resolve: tryAgain } = Promise.withResolvers<void>();
  let tries = 0;
  const options = {
    dispatch: async () => {
      tries += 1;
      if (tries === 1) throw new Error("Dispatch does not answer");
      return undefined;
    },
    signal: undefined,
    tellAgent: undefined,
    sleep: () => retry,
  };
  const waiting = {
    unconfirmed: { commit: undefined, reason: "Dispatch does not answer", hasPullRequest: false },
  };
  expect(await store.send(report, "replay", options)).toEqual(waiting);
  expect(await rig({ owed }).reminder.settle(said("Started."))).toBe(
    reminderText("Started.", WORK)
  );
  expect(await store.send(report, "agent", options)).toEqual(waiting);

  expect(await reminder.settle(said("Reported."))).toBeUndefined();
  await fireLast(timers);
  expect(sent).toEqual([]);

  tryAgain();
  await until("the wait to end", () => !taskReportWaits(session, "task-1"));
  expect(await reminder.settle(said("Still here."))).toBe(reminderText("Still here.", WORK));
});

test("an architect's claim is never asked what it owes, and a timer whose task read finds none sends nothing", async () => {
  const { reminder, timers, sent, asked, warnings, taskReads } = rig({ claim: () => architect });

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  expect(await reminder.settle(inBackground("Waiting on the children."))).toBeUndefined();
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(asked()).toBe(0);
  expect(taskReads).toHaveLength(1);
  expect(warnings).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("a daemon that does not answer sends no reminder, and the log names each cause", async () => {
  const failures: Record<string, { readonly fetch: typeof fetch; readonly cause: string }> = {
    unreachable: {
      fetch: (async () => {
        throw new TypeError("fetch failed");
      }) as unknown as typeof fetch,
      cause: "fetch failed",
    },
    "a hang past the bound": {
      fetch: (async (_input: unknown, init?: RequestInit) => {
        const aborted = Promise.withResolvers<Response>();
        init?.signal?.addEventListener("abort", () => aborted.reject(init.signal?.reason));
        return aborted.promise;
      }) as unknown as typeof fetch,
      cause: "no answer within 20ms",
    },
    "a refusal": {
      fetch: (async () =>
        Response.json(
          { error: "Invalid session secret" },
          { status: 403 }
        )) as unknown as typeof fetch,
      cause: "Invalid session secret",
    },
    "a failure to read the record": {
      fetch: (async () =>
        Response.json(
          { error: "read the issue record: connection refused" },
          { status: 500 }
        )) as unknown as typeof fetch,
      cause: "read the issue record: connection refused",
    },
    "an answer the contract refuses": {
      fetch: (async () => Response.json({ owes: true, work: "" })) as unknown as typeof fetch,
      cause: "work names the owed work exactly when owes is true",
    },
  };
  for (const [failure, { fetch: fetchFn, cause }] of Object.entries(failures)) {
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: fetchFn,
    });
    const { reminder, timers, sent, warnings } = rig({
      owed: (input, signal) => client.owed(input, { signal }),
      owedBoundMs: 20,
    });

    expect(await reminder.settle(said("Pushed.")), failure).toBeUndefined();
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(sent, failure).toEqual([]);
    expect(
      timers.map((timer) => timer.delayMs),
      failure
    ).toEqual([
      DEFAULT_STALL_LIMITS.reminderMs,
      DEFAULT_STALL_LIMITS.resumeMs,
      DEFAULT_STALL_LIMITS.reminderMs,
    ]);

    expect(warnings, failure).toEqual([
      {
        message: UNREAD_LINE,
        context: {
          claimToken: implementer.claimToken,
          issue: implementer.issue,
          cause: expect.stringContaining(cause),
        },
      },
    ]);
  }
});

const tester: ClaimCapability = {
  ...implementer,
  role: "tester",
  claimToken: "legion-legion-legion-208-tester",
};
const TESTING = "the testing phase of LEGION-208";

interface StandInDaemon {
  readonly owed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly move: () => void;
  readonly stateReads: () => number;
}

function standInDaemon(owed: LegionOwed): StandInDaemon {
  let answer = owed;
  let stateReads = 0;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: (async (input: string | URL | Request) => {
      const path = new URL(input instanceof Request ? input.url : input).pathname;
      if (path === "/legion/v1/state") {
        stateReads += 1;
        return new Promise<Response>(() => {});
      }
      if (path === "/legion/v1/claims/owed") return Response.json(answer);
      return Response.json({ error: "no stand-in route" }, { status: 404 });
    }) as unknown as typeof fetch,
  });
  return {
    owed: (input, signal) => client.owed(input, { signal }),
    move: () => {
      answer = OWES_NOTHING;
    },
    stateReads: () => stateReads,
  };
}

test("a record of another role phase sends no reminder", async () => {
  const daemon = standInDaemon(OWES_NOTHING);
  const { reminder, timers, sent, asked } = rig({ claim: () => tester, owed: daemon.owed });

  expect(await reminder.settle(said("Tested the change."))).toBeUndefined();
  expect(await reminder.settle(inBackground("Started the suite."))).toBeUndefined();
  await fireLast(timers);
  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(asked()).toBe(3);
  expect(daemon.stateReads()).toBe(0);
});

// If this test fails because it is brittle, delete it.
test("the role own open phase is reminded", async () => {
  const daemon = standInDaemon({ owes: true, work: TESTING });
  const { reminder, timers, sent } = rig({ claim: () => tester, owed: daemon.owed });

  const continuation = await reminder.settle(said("Tested the change."));
  expect(continuation).toBe(reminderText("Tested the change.", TESTING));
  expect(continuation).toContain(`Your turn ended with ${TESTING} still owed`);
  expect(await reminder.settle(said("Still testing."))).toBeUndefined();
  await fireLast(timers);

  expect(sent).toEqual([reminderText("Still testing.", TESTING)]);
  expect(daemon.stateReads()).toBe(0);
});

// If this test fails because it is brittle, delete it.
test("a read past its bound sends no reminder, and arms the next timer", async () => {
  const handed: AbortSignal[] = [];
  const { reminder, timers, sent } = rig({
    owed: (_input, signal) => {
      handed.push(signal);
      return new Promise<LegionOwed>(() => {});
    },
    owedBoundMs: 20,
  });

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(handed.map((signal) => signal.aborted)).toEqual([true, true]);
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(reminder.phaseWake().nextReminderAt).not.toBeNull();
});

test("a failed read logs its cause once per claim per hour", async () => {
  const start = Date.parse("2026-11-19T12:00:00Z");
  let clock = start;
  let claim: ClaimCapability | undefined;
  const { reminder, sent, warnings } = rig({
    claim: () => claim,
    owed: unreachable,
    now: () => clock,
  });

  expect(await reminder.settle(said("Booting."))).toBeUndefined();
  expect(await reminder.settle(said("Still booting."))).toBeUndefined();
  expect(warnings).toEqual([{ message: UNREAD_LINE, context: { cause: "no claim yet" } }]);

  claim = implementer;
  const line: WarnLine = {
    message: UNREAD_LINE,
    context: {
      claimToken: implementer.claimToken,
      issue: implementer.issue,
      cause: "connect ECONNREFUSED",
    },
  };
  for (const minutes of [0, 30, 59]) {
    clock = start + minutes * 60_000;
    expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  }
  expect(warnings.slice(1)).toEqual([line]);

  clock = start + 60 * 60_000;
  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(warnings.slice(1)).toEqual([line, line]);
  expect(sent).toEqual([]);
});

test("a check that decides not to remind asks again with no wake reported; a failed read arms the next timer and reports its wake", async () => {
  const nothing = rig({ owed: async () => OWES_NOTHING });
  await nothing.reminder.armResumeReminder();
  expect(nothing.reminder.phaseWake().nextReminderAt).not.toBeNull();
  await fireLast(nothing.timers);
  expect(nothing.reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(nothing.wakesChanged()).toBe(1);
  expect(nothing.sent).toEqual([]);
  expect(nothing.timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);

  const now = Date.UTC(2026, 11, 22, 1);
  const failed = rig({ owed: unreachable, now: () => now });
  await failed.reminder.armResumeReminder();
  await fireLast(failed.timers);
  expect(failed.reminder.phaseWake()).toEqual({
    nextReminderAt: new Date(now + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
  });
  expect(failed.wakesChanged()).toBe(1);
  expect(failed.sent).toEqual([]);
  expect(failed.timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);

  const owing = rig({});
  await owing.reminder.armResumeReminder();
  await fireLast(owing.timers);
  expect(owing.sent).toEqual([reminderText("", WORK)]);
  expect(owing.wakesChanged()).toBe(0);
});

test("a check answered after a newer timer was armed leaves that timer's wake live", async () => {
  const answer = Promise.withResolvers<LegionOwed>();
  let reads = 0;
  const { reminder, timers, wakesChanged } = rig({
    owed: () => (++reads === 1 ? answer.promise : Promise.resolve(OWES)),
  });
  await reminder.armResumeReminder();
  const firing = fireLast(timers);

  reminder.turnStarted();
  expect(await reminder.settle(inBackground("Started the build."))).toBeUndefined();
  const wake = reminder.phaseWake();
  expect(wake.nextReminderAt).not.toBeNull();

  answer.resolve(OWES_NOTHING);
  await firing;

  expect(reminder.phaseWake()).toEqual(wake);
  expect(wakesChanged()).toBe(0);
});

test("a role woken by a role-topic message after its accepted completion is reminded of nothing", async () => {
  let owed: LegionOwed = OWES;
  const { reminder, timers, sent, published } = rig({ owed: async () => owed });

  reminder.apply({ kind: "tool-call" });
  owed = OWES_NOTHING;
  expect(await reminder.settle(said("Handed off."))).toBeUndefined();

  reminder.turnStarted();
  reminder.apply({ kind: "inbound" });
  expect(await reminder.settle(said("Answered the architect's question."))).toBeUndefined();
  expect(await reminder.settle(inBackground("Waiting on the architect's reply."))).toBeUndefined();
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(published).toEqual([]);
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
});

test("a read that times out sends no reminder and no notice", async () => {
  jest.useFakeTimers();
  const release = Promise.withResolvers<void>();
  let reached = Promise.withResolvers<void>();
  const routes: string[] = [];
  const taken: Promise<void>[] = [];
  let answered = 0;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: (async (input: string | URL | Request) => {
      routes.push(new URL(input instanceof Request ? input.url : input).pathname);
      reached.resolve();
      const answer = release.promise.then(() => {
        answered += 1;
        return Response.json(OWES);
      });
      taken.push(answer.then(() => undefined));
      return answer;
    }) as unknown as typeof fetch,
  });
  const { reminder, timers, sent, published } = rig({
    owed: (input, signal) => client.owed(input, { signal }),
  });

  const settling = reminder.settle(said("Pushed."));
  await reached.promise;
  jest.advanceTimersByTime(OWED_READ_BOUND_MS);
  expect(await settling).toBeUndefined();
  reached = Promise.withResolvers<void>();
  await reminder.armResumeReminder();
  const firing = fireLast(timers);
  await reached.promise;
  jest.advanceTimersByTime(OWED_READ_BOUND_MS);
  await firing;
  expect(sent).toEqual([]);
  expect(published).toEqual([]);
  expect(answered).toBe(0);

  release.resolve();
  await Promise.all(taken);
  expect(routes).toEqual(["/legion/v1/claims/owed", "/legion/v1/claims/owed"]);
  expect(sent).toEqual([]);
  expect(published).toEqual([]);
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(reminder.phaseWake().nextReminderAt).not.toBeNull();
});

const child = {
  ...implementer,
  claimToken: "legion-legion-legion-209-implementer",
  issue: "LEGION-209",
};

const CHILD_ARCHITECT = "legion-legion-legion-209-architect";
const TREE_ARCHITECT = "legion-legion-legion-208-architect";

const childOwes = (architect?: string): LegionOwed => ({
  owes: true,
  work: "the implementing phase of LEGION-209",
  ...(architect === undefined ? {} : { architect }),
});

test("a child whose own architect claim is live has its worker's notice go to that architect", async () => {
  const { reminder, timers, published, asked } = rig({
    claim: () => child,
    owed: async () => childOwes(CHILD_ARCHITECT),
  });
  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still pushing the change."))).toBeUndefined();
  await fireLast(timers);

  expect(published.map((input) => input.topic)).toEqual([`notifications.role.${CHILD_ARCHITECT}`]);
  expect(String(published[0]?.message)).toContain("The implementer of LEGION-209");
  expect(asked()).toBe(2);
});

test("a child whose own architect is not live has its worker's notice go to the architect the daemon names, else the tree's", async () => {
  let reads = 0;
  const cases: readonly {
    readonly label: string;
    readonly owed: () => Promise<LegionOwed>;
    readonly topic: string;
  }[] = [
    {
      label: "the daemon names the tree's architect, the child's own retired",
      owed: async () => childOwes(TREE_ARCHITECT),
      topic: TREE_ARCHITECT,
    },
    {
      label: "an answer that names no architect",
      owed: async () => childOwes(),
      topic: TREE_ARCHITECT,
    },
    {
      label:
        "the continuation's answer named the child's architect, the notice's answer named none",
      owed: async () => {
        reads += 1;
        return reads === 1 ? childOwes(CHILD_ARCHITECT) : childOwes();
      },
      topic: CHILD_ARCHITECT,
    },
  ];
  for (const { label, owed, topic } of cases) {
    const { reminder, timers, published } = rig({ claim: () => child, owed });
    expect(await reminder.settle(said("Pushed.")), label).toBeString();
    expect(await reminder.settle(said("Still pushing the change.")), label).toBeUndefined();
    await fireLast(timers);

    expect(
      published.map((input) => input.topic),
      label
    ).toEqual([`notifications.role.${topic}`]);
  }

  const failing = rig({ claim: () => child, owed: unreachable });
  expect(await failing.reminder.settle(said("Pushed."))).toBeUndefined();
  expect(await failing.reminder.settle(said("Still pushing the change."))).toBeUndefined();
  await failing.reminder.armResumeReminder();
  await fireLast(failing.timers);
  expect(failing.sent).toEqual([]);
  expect(failing.published).toEqual([]);
});

test("the architect notice names the work the daemon gave", async () => {
  const named = rig({});
  expect(await named.reminder.settle(said("Pushed."))).toBeString();
  expect(await named.reminder.settle(said("Still pushing the change."))).toBeUndefined();
  await fireLast(named.timers);

  expect(named.published).toHaveLength(1);
  expect(named.published[0]?.topic).toBe("notifications.role.legion-legion-legion-208-architect");
  expect(named.published[0]?.message).toBe(
    `The implementer of LEGION-208 has let 2 reminders go unanswered: its turns keep ending with ${WORK} still owed, and nothing it does clears the reminder. What it last said was: Still pushing the change.`
  );
  expect(JSON.parse(String(named.published[0]?.payload))).toEqual({
    issue: "LEGION-208",
    role: "implementer",
    work: WORK,
    reminders: 2,
    lastMessage: "Still pushing the change.",
  });
});

test("the architect notice's last message does not split a surrogate pair at the limit", async () => {
  const emoji = String.fromCodePoint(0x1f600);
  const long = `${"a".repeat(499)}${emoji}rest of message`;
  const named = rig({});
  expect(await named.reminder.settle(said("Pushed."))).toBeString();
  expect(await named.reminder.settle(said(long))).toBeUndefined();
  await fireLast(named.timers);
  expect(named.published).toHaveLength(1);
  const payload = JSON.parse(String(named.published[0]?.payload));
  expect(payload.lastMessage).not.toMatch(/[\uD800-\uDFFF]/u);
  expect(payload.lastMessage.length).toBeLessThanOrEqual(500);
  expect(payload.lastMessage.startsWith("a".repeat(499))).toBe(true);
});

test("Oh My Pi's sender returns nothing, so the notice at the threshold does not wait for the turn its reminder starts", async () => {
  const sends: unknown[] = [];
  const sendReminder = ompReminderSender({
    sendMessage: (message, options) => {
      sends.push({ message, options });
      return new Promise<void>(() => {});
    },
  });
  const run = rig({ sendReminder });
  expect(await run.reminder.settle(said("Pushed."))).toBeString();
  expect(await run.reminder.settle(said("Still pushing the change."))).toBeUndefined();
  await fireLast(run.timers);

  expect(sends).toEqual([
    {
      message: { customType: "legion-phase-reminder", content: run.sent[0], display: true },
      options: { deliverAs: "steer", triggerTurn: true },
    },
  ]);
  expect(run.published).toHaveLength(1);
  expect(run.published[0]?.topic).toBe("notifications.role.legion-legion-legion-208-architect");
});

const PAST_THE_THRESHOLD = [
  said("Pushed."),
  said("Still here."),
  inBackground("Started the build."),
  said("Still here."),
] as const;

async function settlePastTheThreshold({ reminder, timers }: Rig): Promise<void> {
  for (const turn of PAST_THE_THRESHOLD) {
    const armed = timers.length;
    await reminder.settle(turn);
    if (timers.length > armed) await fireLast(timers);
  }
}

test("tells the architect nothing for a role whose claim does not work the current phase", async () => {
  const daemon = standInDaemon(OWES_NOTHING);
  const run = rig({ claim: () => tester, owed: daemon.owed });

  await settlePastTheThreshold(run);

  expect(run.sent).toEqual([]);
  expect(run.published).toEqual([]);
  expect(run.asked()).toBe(6);
  expect(daemon.stateReads()).toBe(0);
});

test("still tells the architect for a role that works the current phase", async () => {
  const daemon = standInDaemon({ owes: true, work: TESTING });
  const run = rig({ claim: () => tester, owed: daemon.owed });

  await settlePastTheThreshold(run);

  expect(run.sent).toHaveLength(3);
  expect(run.published).toHaveLength(1);
  expect(run.published[0]?.sourceSessionID).toBe(tester.sessionID);
  expect(JSON.parse(String(run.published[0]?.payload))).toMatchObject({
    role: "tester",
    work: TESTING,
  });
  expect(daemon.stateReads()).toBe(0);
});

test("a tester the daemon moved out of its phase while in a turn ends that turn with no reminder, having made no handoff_complete call", async () => {
  const daemon = standInDaemon({ owes: true, work: TESTING });
  const run = rig({ claim: () => tester, owed: daemon.owed });

  run.reminder.turnStarted();
  run.reminder.apply({ kind: "inbound" });
  run.reminder.apply({ kind: "tool-call" });
  daemon.move();

  expect(await run.reminder.settle(said("Ran the suite; two tests fail."))).toBeUndefined();
  await settlePastTheThreshold(run);

  expect(run.sent).toEqual([]);
  expect(run.published).toEqual([]);
  expect(run.asked()).toBe(7);
  expect(new Set(run.timers.map((timer) => timer.delayMs))).toEqual(
    new Set([DEFAULT_STALL_LIMITS.reminderMs])
  );
  expect(run.reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(daemon.stateReads()).toBe(0);
});

const reviewer: ClaimCapability = {
  ...implementer,
  role: "reviewer",
  claimToken: "legion-legion-legion-208-reviewer",
};
const REVIEWING = "the reviewing phase of LEGION-208";

test("a reviewer moved out of its phase by its own request_backward_move is reminded of nothing", async () => {
  const daemon = standInDaemon({ owes: true, work: REVIEWING });
  const run = rig({ claim: () => reviewer, owed: daemon.owed });

  run.reminder.turnStarted();
  run.reminder.apply({ kind: "inbound" });
  run.reminder.apply({ kind: "tool-call" });
  daemon.move();

  expect(
    await run.reminder.settle(said("Sent the change back to implementing: the retry never ends."))
  ).toBeUndefined();
  await settlePastTheThreshold(run);

  expect(run.sent).toEqual([]);
  expect(run.published).toEqual([]);
  expect(run.asked()).toBe(7);
  expect(run.reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(daemon.stateReads()).toBe(0);
});

// If this test fails because it is brittle, delete it.
test("a tester not moved out of its phase is still reminded when its turn ends with no completion", async () => {
  const daemon = standInDaemon({ owes: true, work: TESTING });
  const run = rig({ claim: () => tester, owed: daemon.owed });

  run.reminder.turnStarted();
  run.reminder.apply({ kind: "inbound" });
  run.reminder.apply({ kind: "tool-call" });

  expect(await run.reminder.settle(said("Ran the suite; two tests fail."))).toBe(
    reminderText("Ran the suite; two tests fail.", TESTING)
  );
  await settlePastTheThreshold(run);

  expect(run.sent).toEqual(
    PAST_THE_THRESHOLD.map((turn) => reminderText(turn.lastAssistantText, TESTING))
  );
  expect(run.published).toHaveLength(1);
  expect(JSON.parse(String(run.published[0]?.payload))).toMatchObject({
    role: "tester",
    work: TESTING,
  });
  expect(daemon.stateReads()).toBe(0);
});

test("a reminder timer armed before the daemon moved the issue out of its phase fires after the move, sends no reminder and reports no wake", async () => {
  const daemon = standInDaemon({ owes: true, work: TESTING });
  const run = rig({ claim: () => tester, owed: daemon.owed });

  expect(await run.reminder.settle(said("Ran the suite; two tests fail."))).toBe(
    reminderText("Ran the suite; two tests fail.", TESTING)
  );
  run.reminder.turnStarted();
  expect(await run.reminder.settle(said("Still running the suite."))).toBeUndefined();
  expect(run.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  expect(run.reminder.phaseWake().nextReminderAt).not.toBeNull();

  daemon.move();
  await fireLast(run.timers);

  expect(run.sent).toEqual([]);
  expect(run.published).toEqual([]);
  expect(run.timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(run.reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(run.wakesChanged()).toBe(1);
  expect(run.asked()).toBe(2);
});

test("three failed reads send no report to the architect", async () => {
  const { reminder, timers, sent, published, entries, asked } = rig({
    owed: unreachable,
    restore: { state: "active", count: 1, reported: false },
  });

  for (const text of ["Still here.", "Still here.", "Still here."]) {
    expect(await reminder.settle(said(text))).toBeUndefined();
    await fireLast(timers);
  }

  expect(asked()).toBe(3);
  expect(sent).toEqual([]);
  expect(published).toEqual([]);
  expect(entries.at(-1)).toMatchObject({ count: 1, reported: false });
});

test("a reminder machine made afresh reports nothing while the daemon answers that the claim owes nothing", async () => {
  const records = [
    undefined,
    { state: "active", count: 0, reported: false },
    { state: "closed", count: 0, reported: false },
    { state: "open", count: 3, reported: true },
  ].map((data) => ({
    label: JSON.stringify(data ?? "no record"),
    entry: phaseStallEntryFrom(data),
  }));
  expect(
    records.filter(({ entry }) => entry !== undefined).map(({ entry }) => entry?.state)
  ).toEqual(["active", "active", "active"]);
  for (const { label, entry } of records) {
    const { reminder, timers, sent, published } = rig({
      owed: async () => OWES_NOTHING,
      ...(entry === undefined ? {} : { restore: entry }),
    });

    await reminder.armResumeReminder();
    await fireLast(timers);
    for (const text of ["Done; handed off.", "Nothing left.", "Idle."]) {
      expect(await reminder.settle(said(text)), label).toBeUndefined();
      if (timers.length > 1) await fireLast(timers);
    }

    expect(sent, label).toEqual([]);
    expect(published, label).toEqual([]);

    const owing = rig(entry === undefined ? {} : { restore: entry });
    await owing.reminder.armResumeReminder();
    await fireLast(owing.timers);
    expect(owing.sent, label).toEqual([reminderText("", WORK)]);
  }
});

test("an update message sent to a role whose phase is closed produces no reminder", async () => {
  const { reminder, timers, sent } = rig({ owed: async () => OWES_NOTHING });

  reminder.apply({ kind: "tool-call" });
  expect(await reminder.settle(said("Handed off."))).toBeUndefined();

  reminder.turnStarted();
  reminder.apply({ kind: "inbound" });
  expect(await reminder.settle(said("Nothing of mine to push."))).toBeUndefined();
  expect(await reminder.settle(said("Still nothing."))).toBeUndefined();
  for (const timer of [...timers]) await timer.callback();

  expect(sent).toEqual([]);
});

test("a notice accepted after its run ended acknowledges nothing of the next run", async () => {
  const listener = Promise.withResolvers<Pick<PublishResult, "kept">>();
  const reached = Promise.withResolvers<void>();
  let attempt = 0;
  const { reminder, timers, entries, published } = rig({
    publish: () => {
      attempt += 1;
      if (attempt > 1) return Promise.resolve({});
      reached.resolve();
      return listener.promise;
    },
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  const delivered = fireLast(timers);
  await settled("the architect notice to reach its publisher", reached.promise);
  const firstKey = published[0]?.idempotencyKey;
  expect(firstKey).toMatch(/^[0-9a-f-]{36}$/);

  reminder.apply({ kind: "tool-call" });
  expect(await reminder.settle(said("Working on it."))).toBeString();

  listener.resolve({});
  await delivered;
  expect(entries.at(-1)).toEqual({
    state: "active",
    count: 1,
    reported: false,
    lastMessage: "Working on it.",
  });

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(2);
  expect(published[1]?.idempotencyKey).toMatch(/^[0-9a-f-]{36}$/);
  expect(published[1]?.idempotencyKey).not.toBe(firstKey);
  expect(entries.at(-1)).toMatchObject({ count: 2, reported: true });
});

test("a notice whose publisher was still being built when the run ended tells nothing, and the next run is told", async () => {
  const building = Promise.withResolvers<void>();
  const built = Promise.withResolvers<void>();
  let builds = 0;
  const { reminder, timers, entries, published } = rig({
    buildPublisher: () => {
      builds += 1;
      if (builds > 1) return Promise.resolve();
      building.resolve();
      return built.promise;
    },
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  const delivered = fireLast(timers);
  await settled("the architect notice to start building its publisher", building.promise);

  reminder.apply({ kind: "tool-call" });
  built.resolve();
  await delivered;
  expect(published).toEqual([]);
  expect(entries.at(-1)).toMatchObject({ count: 0, reported: false });

  expect(await reminder.settle(said("Working on it."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(1);
  expect(published[0]?.message).toContain("has let 2 reminders go unanswered");
  expect(entries.at(-1)).toMatchObject({ count: 2, reported: true });
});

test("a notice whose publisher was still being built when its run ended does not tell the next run's work", async () => {
  const firstBuilding = Promise.withResolvers<void>();
  const secondBuilding = Promise.withResolvers<void>();
  const built = Promise.withResolvers<void>();
  let builds = 0;
  let work = "old work";
  const { reminder, timers, entries, published } = rig({
    owed: async () => ({ owes: true, work }),
    buildPublisher: () => {
      builds += 1;
      (builds === 1 ? firstBuilding : secondBuilding).resolve();
      return built.promise;
    },
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  const first = fireLast(timers);
  await settled("the first run's notice to start building its publisher", firstBuilding.promise);

  reminder.apply({ kind: "tool-call" });
  work = "new work";
  expect(await reminder.settle(said("Working on it."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  const second = fireLast(timers);
  await settled("the next run's notice to start building its publisher", secondBuilding.promise);

  built.resolve();
  await Promise.all([first, second]);
  expect(published.map((input) => JSON.parse(input.payload ?? "{}").work)).toEqual(["new work"]);
  expect(published[0]?.message).toContain("has let 2 reminders go unanswered");
  expect(entries.at(-1)).toMatchObject({ count: 2, reported: true });
});

test("a run whose claim has ended builds no publisher for its notice", async () => {
  let claimed = true;
  let builds = 0;
  const { reminder, timers, published } = rig({
    claim: () => (claimed ? implementer : undefined),
    buildPublisher: async () => {
      builds += 1;
    },
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  claimed = false;
  await fireLast(timers);
  expect(builds).toBe(0);
  expect(published).toEqual([]);
});

function listenerAnswered(status: number, body: Record<string, unknown>): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener.test/v1/messages/publish",
    status,
    responseBody: JSON.stringify(body),
  });
}

test("a notice the listener failed is published again by the run's next reminder, under the same key", async () => {
  for (const failure of [
    listenerAnswered(503, { error: "the listener is restarting" }),
    listenerAnswered(504, {
      error: "no forward the stream stored for the holder",
      reason: "delivery_failed",
    }),
    listenerAnswered(408, { error: "request timeout" }),
    listenerAnswered(429, {
      error:
        "Your sending is rate limited. This message was not sent. You can send it again after 2 seconds.",
      reason: "sender_rate_limited",
      retry_after_seconds: 2,
    }),
    new TypeError("fetch failed"),
  ]) {
    let attempt = 0;
    let clock = 1_793_000_000_000;
    const { reminder, timers, entries, published, warnings, errors } = rig({
      now: () => clock,
      publish: async () => {
        attempt += 1;
        if (attempt > 1) return {};
        throw failure;
      },
    });

    expect(await reminder.settle(said("Pushed."))).toBeString();
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(1);
    expect(warnings).toMatchObject([
      { message: "legion: the architect was not told its worker is stalled" },
    ]);
    expect(errors).toEqual([]);
    const failed = entries.at(-1);
    expect(failed).toMatchObject({ count: 2, reported: false });
    expect(failed?.reportKey).toBe(published[0]?.idempotencyKey);

    clock += DEFAULT_STALL_LIMITS.reminderMs;
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(2);
    expect(published[1]?.idempotencyKey).toBe(failed?.reportKey);
    expect(entries.at(-1)).toMatchObject({
      count: 3,
      reported: true,
      reportKey: failed?.reportKey,
    });

    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(2);
  }

  {
    const BASE = 1_793_000_000_000;
    let clock = BASE;
    let attempt = 0;
    const httpDate = new Date(BASE + 15_000).toUTCString();
    const { reminder, timers, sent, entries, published, warnings, errors } = rig({
      now: () => clock,
      publish: async () => {
        attempt += 1;
        if (attempt === 1) {
          throw new EnvoyApiError(
            {
              method: "POST",
              url: "http://listener.test/v1/messages/publish",
              status: 429,
              responseBody: JSON.stringify({
                error: "too many access tokens checked from this address",
              }),
            },
            { retryAfterHeader: "30" }
          );
        }
        if (attempt === 2) {
          throw new EnvoyApiError(
            {
              method: "POST",
              url: "http://listener.test/v1/messages/publish",
              status: 429,
              responseBody: JSON.stringify({ error: "too many requests" }),
            },
            { retryAfterHeader: httpDate }
          );
        }
        return {};
      },
    });

    expect(await reminder.settle(said("Pushed."))).toBeString();
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(1);
    expect(errors).toEqual([]);
    expect(warnings).toHaveLength(1);
    const keyK = published[0]?.idempotencyKey;
    expect(entries.at(-1)).toMatchObject({
      count: 2,
      reported: false,
      reportKey: keyK,
      reportNotBefore: BASE + 30_000,
    });

    clock = BASE + 29_999;
    const sentBefore = sent.length;
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(sent).toHaveLength(sentBefore + 1);
    expect(published).toHaveLength(1);
    expect(entries.at(-1)).toMatchObject({
      count: 3,
      reported: false,
      reportKey: keyK,
      reportNotBefore: BASE + 30_000,
    });

    const savedForRestore = entries.at(-1);
    if (savedForRestore === undefined) throw new Error("expected saved entry with reportNotBefore");
    let restoredClock = BASE + 25_000;
    const restoredRig = rig({
      now: () => restoredClock,
      restore: savedForRestore,
      publish: async () => ({}),
    });
    expect(await restoredRig.reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(restoredRig.timers);
    expect(restoredRig.sent).toHaveLength(1);
    expect(restoredRig.published).toHaveLength(0);
    restoredClock = BASE + 30_000;
    expect(await restoredRig.reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(restoredRig.timers);
    expect(restoredRig.published).toHaveLength(1);
    expect(restoredRig.published[0]?.idempotencyKey).toBe(keyK);
    expect(restoredRig.entries.at(-1)).toMatchObject({ reported: true, reportKey: keyK });

    clock = BASE + 30_000;
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(2);
    expect(published[1]?.idempotencyKey).toBe(keyK);
    expect(entries.at(-1)?.reportNotBefore).toBe(BASE + 30_000);

    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(3);
    expect(published[2]?.idempotencyKey).toBe(keyK);
    expect(entries.at(-1)).toMatchObject({ reported: true, reportKey: keyK });

    const inFlight = Promise.withResolvers<Pick<PublishResult, "kept">>();
    const started = Promise.withResolvers<void>();
    let resetAttempt = 0;
    const resetClock = BASE;
    const resetRig = rig({
      now: () => resetClock,
      publish: () => {
        resetAttempt += 1;
        if (resetAttempt === 1) {
          started.resolve();
          return inFlight.promise;
        }
        return Promise.resolve({});
      },
    });
    expect(await resetRig.reminder.settle(said("Pushed."))).toBeString();
    expect(await resetRig.reminder.settle(said("Still here."))).toBeUndefined();
    const firstFire = fireLast(resetRig.timers);
    await started.promise;
    resetRig.reminder.apply({ kind: "tool-call" });
    inFlight.reject(
      new EnvoyApiError(
        {
          method: "POST",
          url: "http://listener.test/v1/messages/publish",
          status: 429,
          responseBody: JSON.stringify({ error: "too many requests" }),
        },
        { retryAfterHeader: "60" }
      )
    );
    await firstFire;
    expect(resetRig.entries.at(-1)).toMatchObject({ count: 0, reported: false });
    expect(resetRig.entries.at(-1)?.reportNotBefore).toBeUndefined();

    expect(await resetRig.reminder.settle(said("Working."))).toBeString();
    expect(await resetRig.reminder.settle(said("Still working."))).toBeUndefined();
    await fireLast(resetRig.timers);
    expect(resetRig.published).toHaveLength(2);
    expect(resetRig.published[1]?.idempotencyKey).not.toBe(resetRig.published[0]?.idempotencyKey);
    expect(resetRig.entries.at(-1)).toMatchObject({ reported: true });

    const buildGate = Promise.withResolvers<void>();
    const building = Promise.withResolvers<void>();
    const buildClock = BASE;
    let builds = 0;
    const buildRig = rig({
      now: () => buildClock,
      buildPublisher: () => {
        builds += 1;
        if (builds === 1) {
          building.resolve();
          return buildGate.promise;
        }
        return Promise.resolve();
      },
      publish: async () => ({}),
    });
    expect(await buildRig.reminder.settle(said("Pushed."))).toBeString();
    expect(await buildRig.reminder.settle(said("Still here."))).toBeUndefined();
    buildRig.reminder.restore({
      state: "active",
      count: 1,
      reported: false,
      reportKey: "restored-mid-build",
    });
    const pendingFire = fireLast(buildRig.timers);
    await building.promise;
    buildRig.reminder.restore({
      state: "active",
      count: 2,
      reported: false,
      reportKey: "restored-mid-build",
      reportNotBefore: BASE + 60_000,
    });
    buildGate.resolve();
    await pendingFire;
    expect(buildRig.published).toHaveLength(0);
  }

  for (const late of [
    reminderRateLimit(60),
    listenerAnswered(409, { error: "stream refused", code: "stream_refused" }),
    listenerAnswered(404, { reason: "unclaimed", error: "nobody holds the role" }),
    new TypeError("late transport error"),
  ]) {
    const run = await reminderReplies(1_793_000_000_000);
    const older = run.fire();
    await run.entered(0);
    run.reminder.apply({ kind: "tool-call" });
    await run.reminder.settle(said("New work."));
    const newer = run.fire();
    await run.entered(1);
    run.reply(1).resolve({});
    await newer;
    const saved = run.entries.at(-1);
    const lines = [...run.lines];
    run.reply(0).reject(late);
    await older;
    expect(run.entries.at(-1)).toEqual(saved);
    expect(run.lines).toEqual(lines);
    await run.fire();
    expect(run.published).toHaveLength(2);
  }

  {
    const BASE = 1_793_000_000_000;
    const longest = `179${"0".repeat(303)}`;
    for (const { retryAfter, floor } of [
      { retryAfter: longest, floor: BASE + Number(longest) * 1_000 },
      { retryAfter: "9".repeat(400), floor: Number.MAX_VALUE },
    ]) {
      const digits = `a Retry-After of ${retryAfter.length} digits`;
      const saved = await rateLimitedReminderEntry(BASE, retryAfter);
      const restored = phaseStallEntryFrom(JSON.parse(JSON.stringify(saved)));
      if (restored === undefined) throw new Error(`the record after ${digits} did not restore`);
      const relaunched = rig({
        now: () => BASE + DEFAULT_STALL_LIMITS.reminderMs,
        restore: restored,
      });
      expect(await relaunched.reminder.settle(said("Still here.")), digits).toBeUndefined();
      await fireLast(relaunched.timers);
      expect(relaunched.published, digits).toEqual([]);
      expect(relaunched.sent, digits).toEqual([reminderText("Still here.", WORK)]);
      expect(saved.reportKey, digits).toBeString();
      expect(saved, digits).toMatchObject({ count: 2, reported: false, reportNotBefore: floor });
      expect(Number.isFinite(restored.reportNotBefore), digits).toBe(true);
      expect(restored.reportNotBefore, digits).toBe(floor);
      expect(relaunched.entries.at(-1), digits).toMatchObject({
        count: 3,
        reported: false,
        reportKey: saved.reportKey,
        reportNotBefore: floor,
      });
    }
  }
});

test("a reminder that comes while the architect notice has no answer publishes nothing, and the answer's wait holds the next publication", async () => {
  const base = 1_793_000_000_000;
  const run = await reminderReplies(base);
  const first = run.fire();
  await run.entered(0);
  const reminded = run.sent.length;

  const during = await Promise.race([
    run.fire().then(() => "reminded" as const),
    run.entered(1).then(() => "published again" as const),
  ]);
  expect(during).toBe("reminded");
  expect(run.sent).toHaveLength(reminded + 1);
  expect(run.published).toHaveLength(1);

  run.reply(0).reject(reminderRateLimit(60));
  await first;
  const key = run.published[0]?.idempotencyKey;
  expect(run.entries.at(-1)).toMatchObject({
    reported: false,
    reportKey: key,
    reportNotBefore: base + 60_000,
  });

  run.setTime(base + 59_999);
  await run.fire();
  expect(run.published).toHaveLength(1);

  run.setTime(base + 60_000);
  const eligible = run.fire();
  await run.entered(1);
  expect(run.published[1]?.idempotencyKey).toBe(key);
  run.reply(1).resolve({});
  await eligible;
  expect(run.entries.at(-1)).toMatchObject({ reported: true, reportKey: key });
});

test("an unread refusal body leaves an architect reminder pending", async () => {
  for (const status of [404, 429, 409]) {
    for (const unread of [true, false]) {
      const requests: { readonly topic: string; readonly idempotency_key: string }[] = [];
      const client = createEnvoyClient({
        baseUrl: "http://listener.test",
        retry: false,
        fetch: async (_input, init) => {
          const request = JSON.parse(String(init?.body)) as (typeof requests)[number];
          requests.push(request);
          if (requests.length > 1) {
            return Response.json({
              event_id: "event-stored",
              source: "agent",
              source_event_id: "agent.ses_implementer.event-stored",
              source_session: "ses_implementer",
              topic: request.topic,
              dedupe_key: "agent.architect.event-stored",
              issued_at: 1,
              payload_summary: "stalled",
              trace_id: "trace-stored",
              holder: "ses_architect",
            });
          }
          if (!unread) {
            return Response.json(
              {
                error: "the notice was refused",
                ...(status === 409 ? { code: "stream_refused" } : {}),
              },
              { status }
            );
          }
          return new Response(
            new ReadableStream({
              pull(controller) {
                controller.error(new TypeError("body lost"));
              },
            }),
            { status }
          );
        },
      });
      const { reminder, timers, entries, published, errors } = rig({ publish: client.publish });
      expect(await reminder.settle(said("Pushed."))).toBeString();
      expect(await reminder.settle(said("Still here."))).toBeUndefined();
      await fireLast(timers);
      expect(requests).toHaveLength(1);
      const first = entries.at(-1);
      const shouldRetry = unread || status === 429;
      expect({ status, errors: errors.length }).toEqual({ status, errors: shouldRetry ? 0 : 1 });
      expect(first).toMatchObject({ count: 2, reported: !shouldRetry });
      expect(first?.reportKey).toBe(published[0]?.idempotencyKey);

      expect(await reminder.settle(said("Still here."))).toBeUndefined();
      await fireLast(timers);
      expect(requests).toHaveLength(shouldRetry ? 2 : 1);
      if (shouldRetry) {
        expect(requests[1]).toMatchObject({
          topic: requests[0]?.topic,
          idempotency_key: requests[0]?.idempotency_key,
        });
        expect(entries.at(-1)).toMatchObject({ reported: true, reportKey: first?.reportKey });
      }
      expect(await reminder.settle(said("Still here."))).toBeUndefined();
      await fireLast(timers);
      expect(requests).toHaveLength(shouldRetry ? 2 : 1);
    }
  }
});

test("the owner notice is kept", async () => {
  const requests: Record<string, unknown>[] = [];
  const answers: Record<string, unknown>[] = [
    { kept_until: 1_793_003_600_000 },
    {},
    { kept_until: 1_793_003_900_000 },
  ];
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch: async (_input, init) => {
      const body = JSON.parse(String(init?.body)) as { readonly topic: string };
      requests.push(body);
      return new Response(
        JSON.stringify({
          event_id: "event-kept",
          source: "agent",
          source_event_id: "agent.ses_implementer.event-kept",
          source_session: "ses_implementer",
          topic: body.topic,
          dedupe_key: "agent.architect.event-kept",
          issued_at: 1,
          payload_summary: "stalled",
          trace_id: "trace-kept",
          kept: true,
          kept_reason: "unclaimed",
          ...answers.shift(),
        }),
        { status: 202, headers: { "Content-Type": "application/json" } }
      );
    },
  });
  const { reminder, timers, entries, published, warnings } = rig({
    publish: (input) => client.publish(input),
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);

  expect(published).toHaveLength(1);
  expect(published[0]).not.toHaveProperty("keep");
  expect(requests[0]).not.toHaveProperty("keep");
  expect(warnings).toEqual([]);
  const kept = entries.at(-1);
  expect(kept).toMatchObject({ count: 2, reported: false });
  expect(kept?.reportKey).toBe(published[0]?.idempotencyKey);

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(2);
  expect(published[1]?.idempotencyKey).toBe(kept?.reportKey);
  expect(requests[1]).not.toHaveProperty("keep");
  const timeless = entries.at(-1);
  expect(timeless).toMatchObject({ count: 3, reported: false });
  expect(timeless).not.toHaveProperty("reportKey");

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(3);
  expect(published[2]?.idempotencyKey).toMatch(/^[0-9a-f-]{36}$/);
  expect(published[2]?.idempotencyKey).not.toBe(kept?.reportKey);
  expect(entries.at(-1)).toMatchObject({
    count: 4,
    reported: false,
    reportKey: published[2]?.idempotencyKey,
  });
  expect(warnings).toEqual([]);
});

test("a notice whose key another sender's message holds is sent again under a new key", async () => {
  const taken = {
    event_id: "event-other",
    source: "",
    source_event_id: "",
    topic: "notifications.role.legion-legion-208-architect",
    dedupe_key: "publish.key",
    issued_at: 1,
    payload_summary: "",
    trace_id: "",
    duplicate: true,
  };
  expect(() => EnvelopeSchema.parse(taken)).toThrow();
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch: async () => Response.json(taken),
  });
  const { reminder, timers, entries, published, warnings } = rig({
    publish: (input) => client.publish(input),
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);

  expect(published).toHaveLength(1);
  expect(warnings.map((line) => line.message)).toEqual([
    "legion: another sender's message holds the architect notice's key; telling it again later",
  ]);
  const cleared = entries.at(-1);
  expect(cleared).toMatchObject({ count: 2, reported: false });
  expect(cleared).not.toHaveProperty("reportKey");

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(2);
  expect(published[1]?.idempotencyKey).not.toBe(published[0]?.idempotencyKey);
});

test("a notice no session held the architect role for is published again by the run's next reminder, under the same key", async () => {
  const unclaimed = { error: "no holder for role architect", reason: "unclaimed" };
  const lapsed = {
    error: "role architect holder ses_former lapsed; claim retained",
    reason: "holder_lapsed",
  };
  for (const { body, wrapped = false } of [
    { body: unclaimed },
    { body: { ...lapsed, holder: "ses_former", holder_state: "gone" } },
    { body: { ...lapsed, holder: "ses_former", holder_state: "unresponsive" } },
    { body: unclaimed, wrapped: true },
  ]) {
    let attempt = 0;
    const { reminder, timers, entries, published, warnings, errors } = rig({
      publish: async () => {
        attempt += 1;
        if (attempt > 1) return {};
        const refusal = listenerAnswered(404, body);
        if (!wrapped) throw refusal;
        const earlier = listenerAnswered(503, { error: "may be stored", code: "maybe_stored" });
        earlier.cause = refusal;
        throw earlier;
      },
    });

    expect(await reminder.settle(said("Pushed."))).toBeString();
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(1);
    const holderState = "holder_state" in body ? body.holder_state : undefined;
    expect({ holderState, wrapped, warnings, errors }).toEqual({
      holderState,
      wrapped,
      warnings: [],
      errors: [],
    });
    const refused = entries.at(-1);
    expect(refused).toMatchObject({ count: 2, reported: false });

    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(2);
    expect(published[1]?.idempotencyKey).toBe(refused?.reportKey);
    expect(entries.at(-1)).toMatchObject({ count: 3, reported: true });
    expect(errors).toEqual([]);
  }
});

test("a notice the listener refuses for good leaves one ERROR line that names the status and code", async () => {
  for (const { status, body, code } of [
    {
      status: 409,
      body: {
        code: "stream_refused",
        error:
          "envoy: the message bus stream refused the message, and refuses it however often it is sent: " +
          "bus: the stream did not acknowledge storing the forward: nats: invalid operation on sealed stream",
      },
      code: "stream_refused",
    },
    {
      status: 403,
      body: {
        error: "the role's holder does not advertise the delivery mode",
        reason: "capability",
        holder: "ses_architect",
      },
      code: "capability",
    },
    { status: 404, body: { error: "no holder" }, code: undefined },
  ]) {
    const { reminder, timers, entries, published, warnings, errors } = rig({
      publish: async () => {
        throw listenerAnswered(status, body);
      },
    });

    expect(await reminder.settle(said("Pushed."))).toBeString();
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);

    expect(published).toHaveLength(1);
    expect(warnings).toEqual([]);
    expect(errors).toEqual([
      {
        message: "legion: the listener refused the architect notice; it is not published again",
        context: expect.objectContaining({ status, code, issue: "LEGION-208", reminders: 2 }),
      },
    ]);
    expect(entries.at(-1)).toMatchObject({ reported: true });
  }
});

test("a notice the listener refuses with a final 4xx is not published again", async () => {
  for (const refusal of [
    { status: 400, body: { error: "message is required", expected: ["message"] } },
  ]) {
    const { reminder, timers, sent, published } = rig({
      publish: async () => {
        throw new EnvoyApiError({
          method: "POST",
          url: "http://listener.test/v1/messages/publish",
          status: refusal.status,
          responseBody: JSON.stringify(refusal.body),
        });
      },
    });

    expect(await reminder.settle(said("Pushed."))).toBeString();
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(1);

    const delivered = sent.length;
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(sent).toHaveLength(delivered + 1);
    expect({ status: refusal.status, published: published.length }).toEqual({
      status: refusal.status,
      published: 1,
    });
  }
});

function architectRetryClient(refusal: Response) {
  const keys: (string | undefined)[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    retryDelayMs: 0,
    fetch: async (_input, init) => {
      const request = JSON.parse(String(init?.body)) as {
        readonly topic: string;
        readonly idempotency_key: string;
      };
      keys.push(request.idempotency_key);
      if (keys.length === 1) throw new DOMException("The operation timed out.", "TimeoutError");
      if (keys.length === 2) return refusal;
      return Response.json({
        event_id: "event-stored",
        source: "agent",
        source_event_id: "agent.ses_implementer.event-stored",
        source_session: "ses_implementer",
        topic: request.topic,
        dedupe_key: "agent.architect.event-stored",
        issued_at: 1,
        payload_summary: "stalled",
        trace_id: "trace-stored",
        holder: "ses_architect",
      });
    },
  });
  return { keys, publish: client.publish };
}

test("an unanswered architect notice followed by HTTP 429 keeps its key and waits for Retry-After", async () => {
  const start = 1_793_000_000_000;
  let now = start;
  const { keys, publish } = architectRetryClient(
    Response.json(
      { error: "too many access tokens checked from this address" },
      { status: 429, headers: { "Retry-After": "600" } }
    )
  );
  const { reminder, timers, entries, published, warnings, errors } = rig({
    publish,
    now: () => now,
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  const key = published[0]?.idempotencyKey;
  expect(key).toBeString();
  expect(keys).toEqual([key, key]);
  expect(entries.at(-1)).toMatchObject({
    reported: false,
    reportKey: key,
    reportNotBefore: start + 600_000,
  });
  expect(warnings).toHaveLength(1);
  expect(errors).toEqual([]);

  now = start + 599_999;
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(keys).toEqual([key, key]);
  expect(published).toHaveLength(1);

  now = start + 600_000;
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(keys).toEqual([key, key, key]);
  expect(entries.at(-1)).toMatchObject({ reported: true, reportKey: key });
});

test("an unanswered architect notice followed by HTTP 403 ends under its key", async () => {
  const { keys, publish } = architectRetryClient(
    Response.json(
      { error: "the role's holder does not advertise the delivery mode", reason: "capability" },
      { status: 403 }
    )
  );
  const { reminder, timers, entries, published, warnings, errors } = rig({ publish });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  const key = published[0]?.idempotencyKey;
  expect(key).toBeString();
  expect(keys).toEqual([key, key]);
  expect(entries.at(-1)).toMatchObject({ reported: true, reportKey: key });
  expect(warnings).toEqual([]);
  expect(errors).toEqual([
    {
      message: "legion: the listener refused the architect notice; it is not published again",
      context: expect.objectContaining({ status: 403, code: "capability" }),
    },
  ]);

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(keys).toEqual([key, key]);
  expect(published).toHaveLength(1);
});

test("a reminder the host failed to deliver is not counted, and the next is armed", async () => {
  let deliveries = 0;
  const { reminder, timers, sent, entries, published, warnings } = rig({
    sendReminder: async () => {
      deliveries += 1;
      if (deliveries === 1) throw new Error("the bridge closed the socket");
    },
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  expect(timers).toHaveLength(1);
  await fireLast(timers);

  expect(warnings).toMatchObject([
    { message: "legion: a phase reminder did not reach this worker; it comes again later" },
  ]);
  expect(entries.at(-1)).toMatchObject({ state: "active", count: 1 });
  expect(published).toEqual([]);
  expect(timers).toHaveLength(2);
  expect(timers[1]?.delayMs).toBe(DEFAULT_STALL_LIMITS.reminderMs);

  await fireLast(timers);
  expect(sent).toHaveLength(2);
  expect(sent[1]).toBe(sent[0]);
  expect(entries.at(-1)).toMatchObject({ state: "active", count: 2 });
  expect(published).toHaveLength(1);
});

test("a failed delivery arms nothing once a turn has started meanwhile", async () => {
  const write = Promise.withResolvers<void>();
  const writing = Promise.withResolvers<void>();
  const { reminder, timers } = rig({
    sendReminder: () => {
      writing.resolve();
      return write.promise;
    },
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  const delivered = fireLast(timers);
  await settled("the reminder's delivery to reach sendReminder", writing.promise);
  reminder.turnStarted();
  write.reject(new Error("the bridge closed the socket"));
  await delivered;

  expect(timers).toHaveLength(1);
});

// If this test fails because it is brittle, delete it.
test("a refused turn reminds once, after the delay and not before", async () => {
  const { reminder, timers, sent, entries } = rig({});
  const recorded = entries.length;

  expect(
    await reminder.settle({ kind: "refused", message: "Overloaded: the model is busy" })
  ).toBeUndefined();

  expect(sent).toEqual([]);
  expect(entries).toHaveLength(recorded);
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);

  await fireLast(timers);

  expect(sent).toEqual([reminderText("", WORK)]);
  expect(timers).toHaveLength(1);

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(timers).toHaveLength(2);
});

test("a run of refused turns that can clear keeps arming its reminder", async () => {
  const { reminder, timers, sent } = rig({});

  for (let turn = 1; turn <= 6; turn += 1) {
    reminder.turnStarted();
    expect(
      await reminder.settle({ kind: "refused", message: "529 overloaded_error: Overloaded" })
    ).toBeUndefined();
    expect(timers).toHaveLength(turn);
    expect(timers.at(-1)?.delayMs).toBe(DEFAULT_STALL_LIMITS.reminderMs);
    await fireLast(timers);
    expect(sent).toHaveLength(turn);
  }
});

test("a refused turn whose claim the daemon failed reminds nothing", async () => {
  const { reminder, timers, sent, asked } = rig({ owed: async () => OWES_NOTHING });

  expect(
    await reminder.settle({ kind: "refused", message: "Refusal (reasoning_extraction)" })
  ).toBeUndefined();
  expect(asked()).toBe(0);

  expect(timers).toHaveLength(1);
  await fireLast(timers);

  expect(asked()).toBe(1);
  expect(sent).toEqual([]);
});

test("the wait an update answer creates arms no reminder, where background work still arms one", async () => {
  const { reminder, timers, sent, entries, asked } = rig({});

  reminder.apply({ kind: "update-answered" });
  expect(await reminder.settle(said("Pushed and answered."))).toBeUndefined();

  expect(timers).toEqual([]);
  expect(sent).toEqual([]);
  expect(asked()).toBe(0);
  expect(entries.at(-1)).toMatchObject({ state: "waiting", count: 0 });

  expect(await reminder.settle(said("Still waiting for the pod."))).toBeUndefined();
  expect(timers).toEqual([]);

  reminder.apply({ kind: "inbound" });
  expect(await reminder.settle(inBackground("Started the reviewer's checks."))).toBeUndefined();

  expect(timers).toHaveLength(1);
  expect(timers[0]?.delayMs).toBe(DEFAULT_STALL_LIMITS.reminderMs);
});

test("a broker-backed architect notice recovers from an inactive token while fixed credentials stay final", async () => {
  const broker = brokerFixtures.stubBroker(600);
  const trades = broker.trades;
  try {
    const credential = brokerCredential(
      brokerFixtures.podEnvironment(broker.url, "http://listener.test"),
      "ses_implementer"
    );
    const seenAuth: string[] = [];
    const seenKeys: string[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener.test",
      credential,
      fetch: async (_input, init) => {
        const req = JSON.parse(String(init?.body)) as { topic: string; idempotency_key: string };
        seenAuth.push(new Headers(init?.headers).get("Authorization") ?? "");
        seenKeys.push(req.idempotency_key);
        if (seenAuth.length === 1) {
          return Response.json(
            { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
            { status: 401 }
          );
        }
        return Response.json({
          event_id: "event-stored",
          source: "agent",
          source_event_id: "agent.ses_implementer.event-stored",
          source_session: "ses_implementer",
          topic: req.topic,
          dedupe_key: "agent.architect.event-stored",
          issued_at: 1,
          payload_summary: "stalled",
          trace_id: "trace-stored",
          holder: "ses_architect",
        });
      },
    });
    const brokerRig = rig({ publish: client.publish });
    expect(await brokerRig.reminder.settle(said("Pushed."))).toBeString();
    expect(await brokerRig.reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(brokerRig.timers);
    expect(seenAuth).toHaveLength(1);
    expect(brokerRig.errors).toEqual([]);
    expect(brokerRig.entries.at(-1)).toMatchObject({ reported: false });

    expect(await brokerRig.reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(brokerRig.timers);
    expect(seenAuth).toHaveLength(2);
    expect(trades).toHaveLength(2);
    expect(seenAuth[0] === `DPoP ${trades[0]?.token}`).toBe(true);
    expect(seenAuth[1] === `DPoP ${trades[1]?.token}`).toBe(true);
    expect(seenKeys[1]).toBe(seenKeys[0]);
    expect(brokerRig.entries.at(-1)).toMatchObject({ reported: true });

    for (const row of [
      {
        name: "fixed bearer coded 401",
        cred: bearerCredential(fixtureSecret("fixed")),
        status: 401,
        body: { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
      },
      {
        name: "absent credential coded 401",
        cred: undefined,
        status: 401,
        body: { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
      },
      {
        name: "broker generic 401",
        cred: credential,
        status: 401,
        body: { error: "unauthorized" },
      },
      {
        name: "broker 403",
        cred: credential,
        status: 403,
        body: { error: "forbidden" },
      },
    ]) {
      let attempts = 0;
      const fixedClient = createEnvoyClient({
        baseUrl: "http://listener.test",
        credential: row.cred,
        fetch: async () => {
          attempts += 1;
          return Response.json(row.body, { status: row.status });
        },
      });
      const fixedRig = rig({ publish: fixedClient.publish });
      expect(await fixedRig.reminder.settle(said("Pushed."))).toBeString();
      expect(await fixedRig.reminder.settle(said("Still here."))).toBeUndefined();
      await fireLast(fixedRig.timers);
      expect(attempts, row.name).toBe(1);
      expect(fixedRig.errors, row.name).toHaveLength(1);
      expect(fixedRig.entries.at(-1), row.name).toMatchObject({ reported: true });
      expect(await fixedRig.reminder.settle(said("Still here."))).toBeUndefined();
      await fireLast(fixedRig.timers);
      expect(attempts, row.name).toBe(1);
    }
  } finally {
    forgetBrokerClients();
  }
});

const DECLARED_AT = "2026-12-08T12:00:00Z";
const WAKE_AT = "2026-12-08T13:00:00Z";

const DECLARED_WAIT: NonNullable<LegionOwed["wait"]> = {
  id: "wait-a",
  issue: "LEGION-208",
  generation: 1,
  task: "a",
  kind: "step",
  position: 1,
  attempt: 1,
  claim: implementer.claimToken,
  waitingOn: "the check result",
  declaredAt: DECLARED_AT,
  wakeAt: WAKE_AT,
  takenEntry: 1,
};

const ARCHITECT_WAIT: NonNullable<LegionOwed["wait"]> = {
  ...DECLARED_WAIT,
  id: "wait-architect",
  claim: architect.claimToken,
};

const DECLARED_NOW = Date.parse(DECLARED_AT);
const WAKE_DELAY_MS = Date.parse(WAKE_AT) - DECLARED_NOW;
const WAKE_REPORT = new Date(Date.parse(WAKE_AT)).toISOString();

test("an authoritative declared wait has no ordinary reminder or architect notice, and its timer is at the wait's wake", async () => {
  const { reminder, timers, sent, published } = rig({
    owed: async () => ({ ...OWES, wait: DECLARED_WAIT }),
    now: () => DECLARED_NOW,
  });
  reminder.waitDeclared(DECLARED_WAIT.id);
  await reminder.armResumeReminder();
  for (const text of ["The check is still running.", "The check is still pending.", "Noted."]) {
    reminder.turnStarted();
    expect(await reminder.settle(said(text))).toBeUndefined();
  }
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: WAKE_REPORT });
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    WAKE_DELAY_MS,
    WAKE_DELAY_MS,
    WAKE_DELAY_MS,
    WAKE_DELAY_MS,
  ]);
  expect(sent).toEqual([]);
  expect(published).toEqual([]);
});

test("text-shaped calls during a declared wait receive only the correction and its architect cause", async () => {
  const { reminder, timers, sent, published } = rig({
    owed: async () => ({ ...OWES, wait: DECLARED_WAIT }),
    architectAfter: 3,
  });
  const text = '<invoke name="bash"><parameter name="command">true</parameter></invoke>';
  const correction =
    "Your last message holds a tool call written as text, so it did not run: make it a real tool call.";
  reminder.waitDeclared(DECLARED_WAIT.id);
  expect(await reminder.settle(said(text))).toBe(correction);
  for (let count = 2; count <= 3; count += 1) {
    reminder.turnStarted();
    expect(await reminder.settle(said(text))).toBeUndefined();
    await fireLast(timers);
    expect(sent.at(-1)).toBe(correction);
    expect(published).toHaveLength(count === 3 ? 1 : 0);
  }
  expect(published[0]?.message).toContain("tool calls written as text did not run");
  expect(published[0]?.message).not.toContain("turns keep ending with");
  reminder.apply({ kind: "tool-call" });
  expect(await reminder.settle(said(text))).toBe(correction);
  expect(published).toHaveLength(1);
});

test("a failed wait news report activates reminders and survives a plugin relaunch", async () => {
  let owed: LegionOwed = { ...OWES, wait: DECLARED_WAIT };
  const first = rig({
    owed: async () => owed,
    reportNews: async () => {
      throw new Error("the daemon is unavailable");
    },
  });
  first.reminder.waitDeclared(DECLARED_WAIT.id);
  await first.reminder.news("delivery-a");
  expect(await first.reminder.settle(said("The news arrived."))).toBe(
    reminderText("The news arrived.", WORK)
  );
  const saved = first.entries.at(-1);
  expect(saved?.unsentNews).toEqual([{ waitId: DECLARED_WAIT.id, deliveryKey: "delivery-a" }]);
  const reports: WaitNewsInput[] = [];
  const resumed = rig({
    restore: saved,
    owed: async () => owed,
    reportNews: async (input) => {
      reports.push(input);
      owed = OWES;
      return { ended: true };
    },
  });
  await resumed.reminder.armResumeReminder();
  expect(reports).toEqual([
    {
      claimToken: implementer.claimToken,
      sessionId: implementer.sessionID,
      secret: implementer.secret,
      waitId: DECLARED_WAIT.id,
      deliveryKey: "delivery-a",
    },
  ]);
  expect(resumed.entries.at(-1)?.unsentNews).toBeUndefined();
  expect(resumed.reminder.phaseWake().nextReminderAt).not.toBeNull();
});

test("an old news response cannot cancel a replacement declaration", async () => {
  const response = Promise.withResolvers<LegionWaitNews>();
  const replacement = { ...DECLARED_WAIT, id: "wait-b" };
  const { reminder, timers, entries } = rig({
    owed: async () => ({ ...OWES, wait: replacement }),
    reportNews: () => response.promise,
    now: () => DECLARED_NOW,
  });
  reminder.waitDeclared(DECLARED_WAIT.id);
  const reporting = reminder.news("old-delivery");
  reminder.waitDeclared(replacement.id);
  response.resolve({ ended: true });
  await reporting;
  expect(await reminder.settle(said("The replacement still waits."))).toBeUndefined();
  expect(entries.at(-1)?.waitId).toBe(replacement.id);
  expect(timers.map((timer) => timer.delayMs)).toEqual([WAKE_DELAY_MS]);
});

test("only the adopted owed reply records wait authority", async () => {
  const reading = Promise.withResolvers<void>();
  const delayed = Promise.withResolvers<LegionOwed>();
  const observations: Array<string | undefined> = [];
  const replacement = { ...DECLARED_WAIT, id: "wait-b" };
  let owedReply = delayed.promise;
  const { reminder } = rig({
    owed: () => {
      reading.resolve();
      return owedReply;
    },
    observeOwedWait: (waitId) => {
      observations.push(waitId);
    },
    now: () => DECLARED_NOW,
  });
  const settling = reminder.settle(said("Waiting for CI."));
  await reading.promise;
  reminder.waitDeclared(replacement.id);
  delayed.resolve({ ...OWES, wait: DECLARED_WAIT });
  await settling;
  expect(observations).toEqual([]);
  owedReply = Promise.resolve({ ...OWES, wait: replacement });
  await reminder.armResumeReminder();
  owedReply = Promise.resolve(OWES);
  await reminder.armResumeReminder();
  expect(observations).toEqual([replacement.id, undefined]);
});

// If this test fails because it is brittle, delete it.
test("a restored wait the daemon has ended arms the resume reminder, and one it still holds arms only its wake", async () => {
  const restore: PhaseStallEntry = {
    state: "active",
    count: 0,
    reported: false,
    waitId: DECLARED_WAIT.id,
  };
  const ended = rig({ restore });
  await ended.reminder.armResumeReminder();
  expect(ended.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
  await fireLast(ended.timers);
  expect(ended.sent).toEqual([reminderText("", WORK)]);

  const standing = rig({
    restore,
    owed: async () => ({ ...OWES, wait: DECLARED_WAIT }),
    now: () => DECLARED_NOW,
  });
  await standing.reminder.armResumeReminder();
  expect(standing.timers.map((timer) => timer.delayMs)).toEqual([WAKE_DELAY_MS]);
  expect(standing.reminder.phaseWake()).toEqual({ nextReminderAt: WAKE_REPORT });
});

// If this test fails because it is brittle, delete it.
test("a reply with a WAITING line is reminded as any reply is, and arms no quiet wait", async () => {
  const { reminder, timers } = rig({});
  expect(await reminder.settle(said("Pushed.\nWAITING on CI."))).toBe(
    reminderText("Pushed.\nWAITING on CI.", WORK)
  );
  expect(timers).toEqual([]);
});

test("a turn that ends with background work running waits the reminder's own interval", async () => {
  const now = Date.UTC(2026, 11, 14, 4);
  const { reminder, timers, sent } = rig({ now: () => now });
  expect(await reminder.settle(inBackground("Started the suite."))).toBeUndefined();
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  expect(reminder.phaseWake()).toEqual({
    nextReminderAt: new Date(now + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
  });
  await fireLast(timers);
  expect(sent).toEqual([reminderText("Started the suite.", WORK)]);
});

test("a resumed worker whose standing wait only the daemon names gets nothing from its resume timer, and one with none is reminded", async () => {
  const waiting = rig({ owed: async () => ({ ...OWES, wait: DECLARED_WAIT }) });
  await waiting.reminder.armResumeReminder();
  expect(waiting.asked()).toBe(0);
  expect(waiting.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
  await fireLast(waiting.timers);
  expect(waiting.asked()).toBe(1);
  expect(waiting.sent).toEqual([]);
  expect(waiting.reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(waiting.wakesChanged()).toBe(1);

  const none = rig({});
  await none.reminder.armResumeReminder();
  expect(none.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
  await fireLast(none.timers);
  expect(none.sent).toEqual([reminderText("", WORK)]);
  expect(none.wakesChanged()).toBe(0);
});

test("a refused turn arms its timer once the daemon has ended the wait the process knows, and only the wake's while it stands", async () => {
  for (const [claim, answer, wait] of [
    [implementer, OWES, DECLARED_WAIT],
    [architect, OWES_NOTHING, ARCHITECT_WAIT],
  ] as const) {
    let owed: LegionOwed = { ...answer, wait };
    const { reminder, timers } = rig({
      claim: () => claim,
      owed: async () => owed,
      now: () => DECLARED_NOW,
    });
    const atWake = claim.role === "architect" ? [] : [WAKE_DELAY_MS];
    const refused = { kind: "refused", message: "Overloaded: the model is busy" } as const;
    reminder.waitDeclared(wait.id);

    reminder.turnStarted();
    expect(await reminder.settle(refused), claim.role).toBeUndefined();
    expect(
      timers.map((timer) => timer.delayMs),
      claim.role
    ).toEqual(atWake);

    owed = answer;
    reminder.turnStarted();
    expect(await reminder.settle(refused), claim.role).toBeUndefined();
    expect(
      timers.map((timer) => timer.delayMs),
      claim.role
    ).toEqual([...atWake, DEFAULT_STALL_LIMITS.reminderMs]);
  }
});

test("a due timer of a worker that owes its phase sends the task Legion records for its step, after one lead line, counted as a reminder", async () => {
  const { reminder, timers, sent, entries, published, taskReads } = rig({
    task: async () => ({ task: TASK }),
    restore: { state: "active", count: 1, reported: false },
  });

  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(sent).toEqual([recordedTask(TASK)]);
  expect(taskReads).toEqual([
    {
      claimToken: implementer.claimToken,
      sessionId: implementer.sessionID,
      secret: implementer.secret,
    },
  ]);
  expect(entries.at(-1)).toMatchObject({ count: 2 });
  expect(published).toHaveLength(1);
  expect(published[0]?.message).toContain(`its turns keep ending with ${WORK} still owed`);
});

test("an empty task answer sends today's reminder text", async () => {
  const { reminder, timers, sent, taskReads } = rig({ task: async () => NO_TASK });

  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(taskReads).toHaveLength(1);
  expect(sent).toEqual([reminderText("", WORK)]);
});

test("a task read that fails or passes its bound sends today's reminder text, and logs its cause", async () => {
  const handed: AbortSignal[] = [];
  const failures: Record<
    string,
    {
      readonly task: (input: TaskInput, signal: AbortSignal) => Promise<LegionClaimTask>;
      readonly cause: string;
    }
  > = {
    "a failed read": {
      task: async () => {
        throw new Error("connect ECONNREFUSED");
      },
      cause: "connect ECONNREFUSED",
    },
    "a hang past the bound": {
      task: (_input, signal) => {
        handed.push(signal);
        return new Promise<LegionClaimTask>(() => {});
      },
      cause: "no answer within 20ms",
    },
  };
  for (const [failure, { task, cause }] of Object.entries(failures)) {
    const { reminder, timers, sent, warnings } = rig({ task, taskBoundMs: 20 });

    await reminder.armResumeReminder();
    await fireLast(timers);

    expect(sent, failure).toEqual([reminderText("", WORK)]);
    expect(warnings, failure).toEqual([
      {
        message: TASK_UNREAD_LINE,
        context: { claimToken: implementer.claimToken, issue: implementer.issue, cause },
      },
    ]);
  }
  expect(handed.map((signal) => signal.aborted)).toEqual([true]);
});

test("a reply a turn overtook is sent nowhere, and a pending delivery's is named back to forget", async () => {
  for (const [label, read, ends, restarts, forgets] of [
    ["an answer that names no delivery", { task: TASK }, false, false, []],
    [
      "a pending delivery, a turn that runs",
      { task: TASK, deliveryId: "outbox:42" },
      false,
      false,
      ["outbox:42"],
    ],
    [
      "a pending delivery, a turn that already ended",
      { task: TASK, deliveryId: "outbox:42" },
      true,
      false,
      ["outbox:42"],
    ],
    [
      "a pending delivery, a turn that ended and another that started after it",
      { task: TASK, deliveryId: "outbox:42" },
      true,
      true,
      ["outbox:42"],
    ],
  ] as const) {
    const answer = Promise.withResolvers<LegionClaimTask>();
    const reading = Promise.withResolvers<void>();
    const { reminder, timers, sent, taskReads } = rig({
      task: (input) => {
        if (forgetOf(input) !== undefined) return Promise.resolve({ task: "" });
        reading.resolve();
        return answer.promise;
      },
      owed: async () => OWES,
    });
    await reminder.armResumeReminder();
    const firing = fireLast(timers);

    await Promise.race([reading.promise, firing]);
    reminder.turnStarted();
    if (ends) await reminder.settle(said("Done with that."));
    if (restarts) reminder.turnStarted();
    answer.resolve(read);
    await firing;

    expect(
      sent.filter((text) => text === recordedTask(TASK)),
      label
    ).toEqual([]);
    expect(listed(taskReads.map(forgetOf)), label).toEqual([...forgets]);
  }
});

test("a failed send of a pending delivery's task names it back to the daemon to forget", async () => {
  for (const [label, read, forgets] of [
    ["a task that names its delivery", { task: TASK, deliveryId: "outbox:42" }, ["outbox:42"]],
    ["a task that names none", { task: TASK }, []],
  ] as const) {
    const { reminder, timers, taskReads } = rig({
      task: async () => read,
      sendReminder: () => {
        throw new Error("the bridge did not queue the line");
      },
    });
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(listed(taskReads.map(forgetOf)), label).toEqual([...forgets]);
    expect(
      timers.map((timer) => timer.delayMs),
      label
    ).toEqual([DEFAULT_STALL_LIMITS.resumeMs, DEFAULT_STALL_LIMITS.reminderMs]);
  }
});

test("a due timer whose owed read fails arms the next timer at the reminder's interval, reports that wake, and the next answer reminds", async () => {
  const now = Date.UTC(2026, 11, 22, 1);
  let owed: () => Promise<LegionOwed> = unreachable;
  const { reminder, timers, sent, wakesChanged } = rig({ owed: () => owed(), now: () => now });

  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(reminder.phaseWake()).toEqual({
    nextReminderAt: new Date(now + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
  });
  expect(wakesChanged()).toBe(1);

  owed = async () => OWES;
  await fireLast(timers);
  expect(sent).toEqual([reminderText("", WORK)]);
});

test("a due timer that finds no claim yet arms the next timer and reports that wake", async () => {
  let claim: ClaimCapability | undefined;
  const { reminder, timers, sent, wakesChanged } = rig({ claim: () => claim });

  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(reminder.phaseWake().nextReminderAt).not.toBeNull();
  expect(wakesChanged()).toBe(1);

  claim = implementer;
  await fireLast(timers);
  expect(sent).toEqual([reminderText("", WORK)]);
});

test("a settle whose owed read fails gives no continuation and arms a timer at the reminder's interval", async () => {
  const { reminder, timers, sent } = rig({ owed: unreachable });

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();

  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  expect(reminder.phaseWake().nextReminderAt).not.toBeNull();
  expect(sent).toEqual([]);
});

test("a turn closed with no session_stop pass whose first reminder was due arms a timer at the reminder's interval, uncounted", async () => {
  const closed = rig({});
  expect(await closed.reminder.settleClosed(said("Pushed."))).toBe(true);
  expect(closed.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  expect(closed.reminder.phaseWake().nextReminderAt).not.toBeNull();
  expect(closed.entries.at(-1)).toMatchObject({ count: 0 });
  await fireLast(closed.timers);
  expect(closed.sent).toEqual([reminderText("Pushed.", WORK)]);
  expect(closed.entries.at(-1)).toMatchObject({ count: 1 });

  const next = rig({});
  expect(await next.reminder.settleClosed(said("Pushed."))).toBe(true);
  next.reminder.turnStarted();
  expect(await next.reminder.settle(said("Picked it up again."))).toBe(
    reminderText("Picked it up again.", WORK)
  );
});

const OWNER_TASK = "Accept LEGION-208: read its record and sign off or send it back.";

test("an architect's boot timer sends the task Legion records for it, uncounted, with no notice, and never asks what it owes", async () => {
  const { reminder, timers, sent, entries, published, asked, taskReads } = rig({
    claim: () => architect,
    task: async () => ({ task: OWNER_TASK }),
    architectAfter: 1,
  });

  await reminder.armResumeReminder();
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
  await fireLast(timers);

  expect(sent).toEqual([recordedTask(OWNER_TASK)]);
  expect(taskReads).toEqual([
    { claimToken: architect.claimToken, sessionId: architect.sessionID, secret: architect.secret },
  ]);
  expect(asked()).toBe(0);
  expect(entries).toEqual([]);
  expect(published).toEqual([]);
});

test("an architect's settle arms its timer at the reminder's interval, but not in the wait an update answer creates", async () => {
  const { reminder, timers, sent } = rig({ claim: () => architect });

  expect(await reminder.settle(said("Released the wave."))).toBeUndefined();
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  expect(await reminder.settle(inBackground("Waiting on the children."))).toBeUndefined();
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);

  reminder.apply({ kind: "update-answered" });
  expect(await reminder.settle(said("Pushed and answered."))).toBeUndefined();
  expect(timers).toHaveLength(2);
  expect(sent).toEqual([]);
});

test("an architect whose task answer is empty asks again with no wake reported, and one whose task read fails retries", async () => {
  const empty = rig({ claim: () => architect });
  await empty.reminder.armResumeReminder();
  await fireLast(empty.timers);
  expect(empty.sent).toEqual([]);
  expect(empty.timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(empty.reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(empty.wakesChanged()).toBe(1);

  const failed = rig({
    claim: () => architect,
    task: async () => {
      throw new Error("connect ECONNREFUSED");
    },
  });
  await failed.reminder.armResumeReminder();
  await fireLast(failed.timers);
  expect(failed.sent).toEqual([]);
  expect(failed.timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(failed.reminder.phaseWake().nextReminderAt).not.toBeNull();
  expect(failed.wakesChanged()).toBe(1);
});

test("an architect whose task answer is empty asks again at the reminder's interval, and is sent its step once the record owes it", async () => {
  let task: LegionClaimTask = NO_TASK;
  const { reminder, timers, sent, wakesChanged } = rig({
    claim: () => architect,
    task: async () => task,
  });
  expect(await reminder.settle(said("Released the wave."))).toBeUndefined();
  await fireLast(timers);
  expect(sent).toEqual([]);
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(wakesChanged()).toBe(1);

  task = { task: OWNER_TASK };
  await fireLast(timers);
  expect(sent).toEqual([recordedTask(OWNER_TASK)]);
});

test("a worker the daemon answers owes nothing asks again at the reminder's interval, and is sent its task once the record owes its phase", async () => {
  let owed: LegionOwed = OWES_NOTHING;
  const { reminder, timers, sent, taskReads, wakesChanged } = rig({
    owed: async () => owed,
    task: async () => ({ task: TASK }),
  });
  await reminder.armResumeReminder();
  await fireLast(timers);
  expect(sent).toEqual([]);
  expect(taskReads).toHaveLength(1);
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(wakesChanged()).toBe(1);

  owed = OWES;
  await fireLast(timers);
  expect(sent).toEqual([recordedTask(TASK)]);
});

test("a declared wait that stands reads no task, for a worker and for an architect", async () => {
  const worker = rig({
    owed: async () => ({ ...OWES, wait: DECLARED_WAIT }),
    task: async () => ({ task: TASK }),
  });
  await worker.reminder.armResumeReminder();
  await fireLast(worker.timers);
  expect(worker.taskReads).toEqual([]);
  expect(worker.sent).toEqual([]);

  const waiting = rig({
    claim: () => architect,
    owed: async () => ({ ...OWES_NOTHING, wait: ARCHITECT_WAIT }),
    task: async () => ({ task: OWNER_TASK }),
  });
  waiting.reminder.waitDeclared(ARCHITECT_WAIT.id);
  await waiting.reminder.armResumeReminder();
  expect(waiting.timers).toEqual([]);
  expect(waiting.asked()).toBe(1);
  expect(waiting.taskReads).toEqual([]);
  expect(waiting.sent).toEqual([]);

  const control = rig({ claim: () => architect, task: async () => ({ task: OWNER_TASK }) });
  await control.reminder.armResumeReminder();
  await fireLast(control.timers);
  expect(control.sent).toEqual([recordedTask(OWNER_TASK)]);
});

test("an architect whose declared wait the daemon ended reads its task at the next due, and one whose wait stands reads none", async () => {
  const ended = rig({
    claim: () => architect,
    owed: async () => OWES_NOTHING,
    task: async () => ({ task: OWNER_TASK }),
  });
  ended.reminder.waitDeclared(ARCHITECT_WAIT.id);
  ended.reminder.apply({ kind: "inbound" });
  ended.reminder.turnStarted();
  expect(
    await ended.reminder.settle(said("The wait is over; the acceptance is next."))
  ).toBeUndefined();
  await fireLast(ended.timers);
  expect(ended.asked()).toBe(1);
  expect(ended.taskReads).toHaveLength(1);
  expect(ended.sent).toEqual([recordedTask(OWNER_TASK)]);
  expect(ended.entries.at(-1)?.waitId).toBeUndefined();

  const standing = rig({
    claim: () => architect,
    owed: async () => ({ ...OWES_NOTHING, wait: ARCHITECT_WAIT }),
    task: async () => ({ task: OWNER_TASK }),
  });
  standing.reminder.waitDeclared(ARCHITECT_WAIT.id);
  standing.reminder.apply({ kind: "inbound" });
  standing.reminder.turnStarted();
  expect(await standing.reminder.settle(said("Waiting on the check result."))).toBeUndefined();
  await fireLast(standing.timers);
  expect(standing.asked()).toBe(1);
  expect(standing.taskReads).toEqual([]);
  expect(standing.sent).toEqual([]);
  expect(standing.reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(standing.entries.at(-1)?.waitId).toBe(ARCHITECT_WAIT.id);
});

test("an architect whose owed read fails while its wait is known reads no task and asks again", async () => {
  const { reminder, timers, sent, taskReads, warnings, wakesChanged } = rig({
    claim: () => architect,
    owed: unreachable,
    task: async () => ({ task: OWNER_TASK }),
  });
  reminder.waitDeclared(ARCHITECT_WAIT.id);
  expect(await reminder.settle(said("Waiting on the check result."))).toBeUndefined();
  await fireLast(timers);
  expect(taskReads).toEqual([]);
  expect(sent).toEqual([]);
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(reminder.phaseWake().nextReminderAt).not.toBeNull();
  expect(wakesChanged()).toBe(1);
  expect(warnings.map((line) => line.message)).toEqual([UNREAD_LINE]);
});

type DueOutcome = "clear" | "retry" | "ask" | { readonly text: string; readonly counted: boolean };

test("a due timer chooses by one path for a phase worker and for an architect", async () => {
  const lastText = "Still on it.";
  const textCall = '<invoke name="bash"><parameter name="command">true</parameter></invoke>';
  const cases: readonly {
    readonly label: string;
    readonly owed: "unread" | "wait" | "nothing" | "owes";
    readonly task: "recorded" | "none" | "failed";
    readonly lastText?: string;
    readonly worker: DueOutcome;
    readonly architect: DueOutcome;
  }[] = [
    {
      label: "the owed read fails",
      owed: "unread",
      task: "recorded",
      worker: "retry",
      architect: "retry",
    },
    {
      label: "the daemon names a standing wait whose wake has passed",
      owed: "wait",
      task: "recorded",
      worker: "ask",
      architect: "clear",
    },
    {
      label: "a standing wait after a tool call written as text",
      owed: "wait",
      task: "recorded",
      lastText: textCall,
      worker: { text: quietReminderText(textCall) ?? "", counted: true },
      architect: "clear",
    },
    {
      label: "the daemon says the claim owes nothing",
      owed: "nothing",
      task: "recorded",
      worker: "ask",
      architect: { text: recordedTask(OWNER_TASK), counted: false },
    },
    {
      label: "a task is recorded",
      owed: "owes",
      task: "recorded",
      worker: { text: recordedTask(TASK), counted: true },
      architect: { text: recordedTask(OWNER_TASK), counted: false },
    },
    {
      label: "no task is recorded",
      owed: "owes",
      task: "none",
      worker: { text: reminderText(lastText, WORK), counted: true },
      architect: "ask",
    },
    {
      label: "the task read fails",
      owed: "owes",
      task: "failed",
      worker: { text: reminderText(lastText, WORK), counted: true },
      architect: "retry",
    },
  ];
  for (const c of cases) {
    for (const role of ["worker", "architect"] as const) {
      const label = `${c.label}: the ${role}`;
      const ofArchitect = role === "architect";
      const wait = ofArchitect ? ARCHITECT_WAIT : DECLARED_WAIT;
      const run = rig({
        claim: () => (ofArchitect ? architect : implementer),
        owed: async () => {
          if (c.owed === "unread") throw new Error("connect ECONNREFUSED");
          const answer = ofArchitect || c.owed === "nothing" ? OWES_NOTHING : OWES;
          return c.owed === "wait" ? { ...answer, wait } : answer;
        },
        task: async () => {
          if (c.task === "failed") throw new Error("connect ECONNREFUSED");
          return { task: c.task === "none" ? "" : ofArchitect ? OWNER_TASK : TASK };
        },
        restore: { state: "active", count: 1, reported: false },
      });
      if (ofArchitect) run.reminder.waitDeclared(wait.id);
      expect(await run.reminder.settle(said(c.lastText ?? lastText)), label).toBeUndefined();
      expect(
        run.timers.map((timer) => timer.delayMs),
        label
      ).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
      await fireLast(run.timers);

      const want = c[role];
      if (typeof want === "string") {
        expect(run.sent, label).toEqual([]);
        expect(run.wakesChanged(), label).toBe(1);
        expect(run.timers.length, label).toBe(want === "clear" ? 1 : 2);
        expect(run.reminder.phaseWake().nextReminderAt === null, label).toBe(want !== "retry");
        continue;
      }
      expect(run.sent, label).toEqual([want.text]);
      expect(run.entries.at(-1)?.count, label).toBe(want.counted ? 2 : 1);
      expect(run.published, label).toHaveLength(want.counted ? 1 : 0);
    }
  }
});

test("a worker the daemon says owes nothing is sent the pending delivery the task route answers, uncounted", async () => {
  for (const [label, read, want] of [
    ["a pending delivery", { task: TASK, deliveryId: "outbox:9" }, [recordedTask(TASK)]],
    ["no task", NO_TASK, []],
  ] as const) {
    const { reminder, timers, sent, entries, taskReads } = rig({
      owed: async () => OWES_NOTHING,
      task: async () => read,
    });
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(taskReads, label).toHaveLength(1);
    expect(sent, label).toEqual([...want]);
    expect(entries, label).toEqual([]);
    if (want.length === 0) {
      expect(
        timers.map((timer) => timer.delayMs),
        label
      ).toEqual([DEFAULT_STALL_LIMITS.resumeMs, DEFAULT_STALL_LIMITS.reminderMs]);
    }
  }
});

test("a worker the daemon says owes nothing reads no task while its declared wait stands, and reads the task route with none", async () => {
  for (const [label, owed, reads] of [
    ["a standing wait", { ...OWES_NOTHING, wait: DECLARED_WAIT }, 0],
    ["no wait", OWES_NOTHING, 1],
  ] as const) {
    const { reminder, timers, taskReads } = rig({
      owed: async () => owed,
      task: async () => ({ task: TASK, deliveryId: "outbox:9" }),
    });
    reminder.waitDeclared(DECLARED_WAIT.id);
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(taskReads, label).toHaveLength(reads);
  }
});

const drained = async (): Promise<void> => {
  for (let turn = 0; turn < 20; turn += 1) await Promise.resolve();
};

test("the turn that carries a sent task's text names its delivery to the daemon, and no other input does", async () => {
  const { reminder, timers, sent, taskReads } = rig({
    task: async () => ({ task: TASK, deliveryId: "outbox:42" }),
  });
  await reminder.armResumeReminder();
  await fireLast(timers);
  expect(sent).toEqual([recordedTask(TASK)]);
  reminder.turnStarted();
  await reminder.inputStarted("Continue with the review.");
  expect(taskReads.map(carriedOf)).toEqual([undefined]);
  await reminder.inputStarted(recordedTask(TASK));
  expect(taskReads.map(carriedOf)).toEqual([undefined, "outbox:42"]);
  await reminder.inputStarted(recordedTask(TASK));
  expect(taskReads).toHaveLength(2);

  const unnamed = rig({ task: async () => ({ task: TASK }) });
  await unnamed.reminder.armResumeReminder();
  await fireLast(unnamed.timers);
  await unnamed.reminder.inputStarted(recordedTask(TASK));
  expect(unnamed.taskReads).toHaveLength(1);
});

test("a card Oh My Pi reports failed late keeps the hold, arms a timer that reads the task again, and is named as carried by the turn that takes it", async () => {
  for (const [label, fails] of [
    ["a send the host reports failed", true],
    ["a send the host took", false],
  ] as const) {
    const answer = Promise.withResolvers<void>();
    const omp = ompReminderSender({ sendMessage: () => answer.promise });
    const { reminder, timers, taskReads, sent } = rig({
      task: async () => ({ task: TASK, deliveryId: "outbox:42" }),
      sendReminder: (text, failed) => omp(text, failed),
    });
    const named = (word: "carried" | "forget") =>
      listed(taskReads.map((input) => (word === "forget" ? forgetOf(input) : carriedOf(input))));
    const asks = () =>
      taskReads.filter((input) => forgetOf(input) === undefined && carriedOf(input) === undefined);
    await reminder.armResumeReminder();
    await fireLast(timers);
    if (fails) answer.reject(new Error("the session began to dispose"));
    else answer.resolve();
    await drained();
    expect(named("forget"), label).toEqual([]);
    expect(
      timers.map((timer) => timer.delayMs),
      label
    ).toEqual([
      DEFAULT_STALL_LIMITS.resumeMs,
      DEFAULT_STALL_LIMITS.reminderMs,
      ...(fails ? [DEFAULT_STALL_LIMITS.reminderMs] : []),
    ]);
    if (fails) {
      await timers[2]?.callback();
      await drained();
      expect(asks(), label).toHaveLength(2);
      expect(named("forget"), label).toEqual([]);
    }
    await reminder.inputStarted(recordedTask(TASK));
    expect(named("carried"), label).toEqual([]);
    reminder.turnStarted();
    await drained();
    expect(named("carried"), label).toEqual(["outbox:42"]);
    expect(sent[0], label).toBe(recordedTask(TASK));
  }
});

test("a pending delivery's card no turn started with asks again at the interval and names no forget, and one whose turn started does not", async () => {
  for (const [label, turnStarts, seen] of [
    ["a card the host dropped", false, false],
    ["a card the host stored", false, true],
    ["a turn starts", true, false],
  ] as const) {
    const { reminder, timers, taskReads, sent } = rig({
      task: async () => ({ task: TASK, deliveryId: "outbox:42" }),
    });
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(
      timers.map((timer) => timer.delayMs),
      label
    ).toEqual([DEFAULT_STALL_LIMITS.resumeMs, DEFAULT_STALL_LIMITS.reminderMs]);
    if (seen) await reminder.inputStarted(recordedTask(TASK));
    if (turnStarts) reminder.turnStarted();
    await fireLast(timers);
    expect(listed(taskReads.map(forgetOf)), label).toEqual([]);
    expect(
      timers.map((timer) => timer.delayMs),
      label
    ).toEqual([
      DEFAULT_STALL_LIMITS.resumeMs,
      DEFAULT_STALL_LIMITS.reminderMs,
      ...(turnStarts ? [] : [DEFAULT_STALL_LIMITS.reminderMs]),
    ]);
    expect(reminder.phaseWake(), label).toEqual({ nextReminderAt: null });
    expect(sent, label).toEqual([recordedTask(TASK)]);
    if (!turnStarts) {
      reminder.turnStarted();
      await drained();
      expect(listed(taskReads.map(carriedOf)), label).toEqual(seen ? ["outbox:42"] : []);
    }
  }
});

test("a send's late rejection and its post-send timer share one retry, in either order", async () => {
  for (const [label, timerFirst] of [
    ["the post-send timer fires, then the host rejects the send", true],
    ["the host rejects the send, then the post-send timer fires", false],
  ] as const) {
    const answer = Promise.withResolvers<void>();
    const omp = ompReminderSender({ sendMessage: () => answer.promise });
    const { reminder, timers, taskReads } = rig({
      task: async () => ({ task: TASK, deliveryId: "outbox:42" }),
      sendReminder: (text, failed) => omp(text, failed),
    });
    const forgets = () => taskReads.filter((input) => forgetOf(input) !== undefined);
    const asks = () =>
      taskReads.filter((input) => forgetOf(input) === undefined && carriedOf(input) === undefined);
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(
      timers.map((timer) => timer.delayMs),
      label
    ).toEqual([DEFAULT_STALL_LIMITS.resumeMs, DEFAULT_STALL_LIMITS.reminderMs]);
    const postSend = timers[1];
    if (timerFirst) {
      await postSend?.callback();
      answer.reject(new Error("the session began to dispose"));
      await drained();
    } else {
      answer.reject(new Error("the session began to dispose"));
      await drained();
      await postSend?.callback();
    }
    expect(
      timers.map((timer) => timer.delayMs),
      label
    ).toEqual([
      DEFAULT_STALL_LIMITS.resumeMs,
      DEFAULT_STALL_LIMITS.reminderMs,
      DEFAULT_STALL_LIMITS.reminderMs,
    ]);
    expect(forgets(), label).toEqual([]);
    await timers[2]?.callback();
    await drained();
    expect(asks(), label).toHaveLength(2);
    expect(forgets(), label).toEqual([]);
  }
});

test("a card with no delivery id a host may keep with no turn is asked about again, and only there", async () => {
  for (const [label, retainsCards, turnStarts, added] of [
    ["a host that keeps cards, no turn started", true, false, 1],
    ["a host that keeps cards, a turn started", true, true, 0],
    ["a host that starts a turn on every line", false, false, 0],
  ] as const) {
    const { reminder, timers, sent } = rig({ retainsCards });
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(sent, label).toEqual([reminderText("", WORK)]);
    const armed = timers.length;
    expect(armed, label).toBe(retainsCards ? 2 : 1);
    if (turnStarts) reminder.turnStarted();
    if (retainsCards) await timers[1]?.callback();
    expect(timers.length - armed, label).toBe(added);
    if (added > 0) {
      expect(timers.at(-1)?.delayMs, label).toBe(DEFAULT_STALL_LIMITS.reminderMs);
      expect(reminder.phaseWake(), label).toEqual({ nextReminderAt: null });
    }
  }
});

test("a worker that owes its phase and stands in a declared wait arms its timer for the wait's wake", async () => {
  const wakeAt = Date.parse("2026-12-22T17:00:00Z");
  const now = wakeAt - 600_000;
  const wait = { ...DECLARED_WAIT, wakeAt: new Date(wakeAt).toISOString().replace(".000", "") };
  const due = rig({ owed: async () => ({ ...OWES, wait }), now: () => now });
  await due.reminder.armResumeReminder();
  await fireLast(due.timers);
  expect(due.sent).toEqual([]);
  expect(due.taskReads).toEqual([]);
  expect(due.timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.resumeMs,
    600_000,
  ]);
  expect(due.reminder.phaseWake().nextReminderAt).not.toBeNull();

  const settled = rig({ owed: async () => ({ ...OWES, wait }), now: () => now });
  settled.reminder.waitDeclared(wait.id);
  expect(await settled.reminder.settle(said("Waiting on the CI run."))).toBeUndefined();
  expect(settled.timers.map((timer) => timer.delayMs)).toEqual([600_000]);
});

test("a due timer reads no task while the host prepares a turn, and asks again", async () => {
  for (const [label, pending] of [
    ["a turn being prepared", true],
    ["no turn pending", false],
  ] as const) {
    const { reminder, timers, taskReads, sent } = rig({
      task: async () => ({ task: TASK, deliveryId: "outbox:42" }),
      turnPending: () => pending,
    });
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(taskReads, label).toHaveLength(pending ? 0 : 1);
    expect(sent, label).toEqual(pending ? [] : [recordedTask(TASK)]);
    if (pending) {
      expect(
        timers.map((timer) => timer.delayMs),
        label
      ).toEqual([DEFAULT_STALL_LIMITS.resumeMs, DEFAULT_STALL_LIMITS.reminderMs]);
    }
  }
});

test("the carried delivery is kept through a retried run's start, taken once, and cleared by a session change", async () => {
  const handed: (string | undefined)[] = [];
  const { reminder, timers } = rig({
    task: async () => ({ task: TASK, deliveryId: "outbox:42" }),
    sendReminder: (_text, _failed, deliveryId) => {
      handed.push(deliveryId);
    },
  });
  await reminder.armResumeReminder();
  await fireLast(timers);
  expect(handed).toEqual(["outbox:42"]);

  reminder.turnStarted();
  await reminder.inputStarted(recordedTask(TASK));
  reminder.turnStarted();
  expect(reminder.turnCarried()).toBe("outbox:42");
  expect(reminder.turnCarried()).toBeUndefined();

  const seen = rig({ task: async () => ({ task: TASK, deliveryId: "outbox:43" }) });
  await seen.reminder.armResumeReminder();
  await fireLast(seen.timers);
  await seen.reminder.inputStarted(recordedTask(TASK));
  expect(seen.reminder.turnCarried()).toBeUndefined();
  seen.reminder.turnStarted();
  seen.reminder.sessionChanged();
  expect(seen.reminder.turnCarried()).toBeUndefined();

  const kept = rig({ task: async () => ({ task: TASK, deliveryId: "outbox:44" }) });
  await kept.reminder.armResumeReminder();
  await fireLast(kept.timers);
  await kept.reminder.inputStarted(recordedTask(TASK));
  kept.reminder.turnStarted();
  expect(kept.reminder.turnCarried()).toBe("outbox:44");
});
