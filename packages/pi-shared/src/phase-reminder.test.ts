import { afterEach, expect, jest, test } from "bun:test";
import { EnvelopeSchema } from "@legion/contracts";
import type { LegionOwed, LegionWaitNews } from "@legion/contracts/legion-api";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { brokerCredential, forgetBrokerClients } from "@legion/envoy-client/broker-credential";
import {
  createEnvoyClient,
  EnvoyApiError,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { brokerStandIns } from "../../envoy-client/src/__tests__/broker-stand-ins";
import {
  rateLimitedReminderEntry,
  reminderRateLimit,
  reminderReplies,
} from "../test/phase-reminder-replies";
import { createLegionDaemonClient, type OwedInput, type WaitNewsInput } from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import {
  createPhaseReminder,
  type EnvoyPublish,
  OWED_READ_BOUND_MS,
  ompReminderSender,
  type PhaseReminder,
} from "./phase-reminder";
import { type PhaseStallEntry, phaseStallEntryFrom, reminderText } from "./phase-stall";
import { DEFAULT_STALL_LIMITS } from "./stall-limits";

const brokerFixtures = brokerStandIns("phase-reminder-r7-");
afterEach(() => {
  jest.useRealTimers();
});

const CONTRACT = 60;

const implementer = {
  sessionID: "ses_implementer",
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  secret: "secret",
  claimToken: "legion-legion-legion-208-implementer",
  generation: 1,
} as const;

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
}

function rig(options: {
  readonly sendReminder?: (reminder: string) => void | Promise<void>;
  readonly publish?: EnvoyPublish;
  readonly owed?: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly restore?: PhaseStallEntry;
  readonly reportNews?: (input: WaitNewsInput, signal: AbortSignal) => Promise<LegionWaitNews>;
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
  let asked = 0;
  let wakesChanged = 0;
  const reminder = createPhaseReminder({
    sendReminder: (text) => {
      sent.push(text);
      return options.sendReminder?.(text);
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
    ...(options.now === undefined ? {} : { now: options.now }),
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
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(asked()).toBe(3);
});

test("an architect's claim is reminded of nothing, and the daemon is never asked what it owes", async () => {
  const architect: ClaimCapability = {
    ...implementer,
    role: "architect",
    claimToken: "legion-legion-legion-208-architect",
  };
  const { reminder, timers, sent, asked, warnings } = rig({ claim: () => architect });

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  expect(await reminder.settle(inBackground("Waiting on the children."))).toBeUndefined();
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(asked()).toBe(0);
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
    expect(timers, failure).toHaveLength(1);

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

// If this test fails because it is brittle, delete it.
test("a read past its bound sends no reminder", async () => {
  const handed: AbortSignal[] = [];
  const { reminder, timers, sent } = rig({
    owed: (_input, signal) => {
      handed.push(signal);
      return new Promise<LegionOwed>(() => {});
    },
    owedBoundMs: 20,
  });

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(timers).toEqual([]);
  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(handed.map((signal) => signal.aborted)).toEqual([true, true]);
  expect(timers).toHaveLength(1);
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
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

test("a check that decides not to remind clears the wake and asks for a report", async () => {
  const decisions: readonly (readonly [string, () => Promise<LegionOwed>])[] = [
    ["an answer that the claim owes nothing", async () => OWES_NOTHING],
    ["a failed read", unreachable],
  ];
  for (const [label, owed] of decisions) {
    const { reminder, timers, sent, wakesChanged } = rig({ owed });
    await reminder.armResumeReminder();
    expect(reminder.phaseWake().nextReminderAt, label).not.toBeNull();

    await fireLast(timers);

    expect(reminder.phaseWake(), label).toEqual({ nextReminderAt: null });
    expect(wakesChanged(), label).toBe(1);
    expect(sent, label).toEqual([]);
    expect(timers, label).toHaveLength(1);
  }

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

test("an update message sent to a role whose phase is closed produces no reminder", async () => {
  const { reminder, timers, sent } = rig({ owed: async () => OWES_NOTHING });

  reminder.apply({ kind: "tool-call" });
  expect(await reminder.settle(said("Handed off."))).toBeUndefined();

  reminder.turnStarted();
  reminder.apply({ kind: "inbound" });
  expect(await reminder.settle(said("Nothing of mine to push."))).toBeUndefined();
  expect(await reminder.settle(said("Still nothing."))).toBeUndefined();
  for (const timer of timers) await timer.callback();

  expect(sent).toEqual([]);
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
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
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

test("tells the architect nothing for a role whose claim does not work the current phase", async () => {
  const daemon = standInDaemon(OWES_NOTHING);
  const run = rig({ claim: () => tester, owed: daemon.owed });

  await settlePastTheThreshold(run);

  expect(run.sent).toEqual([]);
  expect(run.published).toEqual([]);
  expect(run.asked()).toBe(4);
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
  expect(run.asked()).toBe(5);
  expect(run.timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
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
  expect(run.asked()).toBe(5);
  expect(run.timers).toHaveLength(2);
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

test("a reminder timer armed before the daemon moved the issue out of its phase fires after the move, sends no reminder and clears its wake", async () => {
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
  expect(run.timers).toHaveLength(1);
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
  await reached.promise;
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
  await building.promise;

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

  for (const row of [
    { name: "longer-then-shorter", firstWait: 60, secondWait: 5, reverse: false },
    { name: "shorter-then-longer", firstWait: 5, secondWait: 60, reverse: false },
    { name: "429-then-late-503", firstWait: 60, secondWait: undefined, reverse: true },
    { name: "429-then-transport-error", firstWait: 60, secondWait: undefined, reverse: false },
    { name: "429-then-kept", firstWait: 60, secondWait: "kept", reverse: true },
  ] as const) {
    const base = 1_793_000_000_000;
    const run = await reminderReplies(base);
    const older = run.fire();
    await run.entered(0);
    const newer = run.fire();
    await run.entered(1);
    const first = row.reverse ? 1 : 0;
    const second = 1 - first;
    run.reply(first).reject(reminderRateLimit(row.firstWait));
    await (first === 0 ? older : newer);
    if (row.secondWait === "kept") {
      run.reply(second).resolve({ kept: true, keptUntil: base + 3_600_000 });
    } else {
      run
        .reply(second)
        .reject(
          row.secondWait === undefined
            ? row.name === "429-then-late-503"
              ? listenerAnswered(503, { error: "the listener restarted" })
              : new TypeError("connection lost")
            : reminderRateLimit(row.secondWait)
        );
    }
    await (second === 0 ? older : newer);
    const key = run.published[0]?.idempotencyKey;
    expect(run.published[1]?.idempotencyKey, row.name).toBe(key);
    expect(run.entries.at(-1), row.name).toMatchObject({
      reported: false,
      reportKey: key,
      reportNotBefore: base + 60_000,
    });
    const reminded = run.sent.length;
    run.setTime(base + 59_999);
    await run.fire();
    expect(run.sent.length, row.name).toBe(reminded + 1);
    expect(run.published.length, row.name).toBe(2);
    run.setTime(base + 60_000);
    const eligible = run.fire();
    await run.entered(2);
    run.reply(2).resolve({});
    await eligible;
    expect(run.entries.at(-1), row.name).toMatchObject({ reported: true, reportKey: key });
    expect(run.entries.at(-1)?.reportNotBefore, row.name).toBeUndefined();
  }
  for (const reset of [false, true]) {
    for (const late of [
      reminderRateLimit(60),
      listenerAnswered(409, { error: "stream refused", code: "stream_refused" }),
      listenerAnswered(404, { reason: "unclaimed", error: "nobody holds the role" }),
      new TypeError("late transport error"),
    ]) {
      const run = await reminderReplies(1_793_000_000_000);
      const older = run.fire();
      await run.entered(0);
      if (reset) {
        run.reminder.apply({ kind: "tool-call" });
        await run.reminder.settle(said("New work."));
      }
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
  for (const body of [
    { error: "no holder for role architect", reason: "unclaimed" },
    {
      error: "role architect holder ses_former lapsed; claim retained",
      reason: "holder_lapsed",
      holder: "ses_former",
      holder_state: "gone",
    },
    {
      error: "role architect holder ses_former lapsed; claim retained",
      reason: "holder_lapsed",
      holder: "ses_former",
      holder_state: "unresponsive",
    },
  ]) {
    let attempt = 0;
    const { reminder, timers, entries, published, warnings, errors } = rig({
      publish: async () => {
        attempt += 1;
        if (attempt > 1) return {};
        throw listenerAnswered(404, body);
      },
    });

    expect(await reminder.settle(said("Pushed."))).toBeString();
    expect(await reminder.settle(said("Still here."))).toBeUndefined();
    await fireLast(timers);
    expect(published).toHaveLength(1);
    expect({ holder_state: body.holder_state, warnings, errors }).toEqual({
      holder_state: body.holder_state,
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
    {
      status: 403,
      body: {
        error: "the role's holder does not advertise the delivery mode",
        reason: "capability",
        holder: "ses_architect",
      },
    },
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
  await writing.promise;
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
  declaredAt: "2026-12-08T12:00:00Z",
  wakeAt: "2026-12-08T13:00:00Z",
  takenEntry: 1,
};

test("an authoritative declared wait has no ordinary reminder, timer, or architect notice", async () => {
  const { reminder, timers, sent, published } = rig({
    owed: async () => ({ ...OWES, wait: DECLARED_WAIT }),
  });
  reminder.waitDeclared(DECLARED_WAIT.id);
  await reminder.armResumeReminder();
  for (const text of ["The check is still running.", "The check is still pending.", "Noted."]) {
    reminder.turnStarted();
    expect(await reminder.settle(said(text))).toBeUndefined();
  }
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(timers).toEqual([]);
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
  });
  reminder.waitDeclared(DECLARED_WAIT.id);
  const reporting = reminder.news("old-delivery");
  reminder.waitDeclared(replacement.id);
  response.resolve({ ended: true });
  await reporting;
  expect(await reminder.settle(said("The replacement still waits."))).toBeUndefined();
  expect(entries.at(-1)?.waitId).toBe(replacement.id);
  expect(timers).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("a restored wait the daemon has ended arms the resume reminder, and one it still holds arms none", async () => {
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

  const standing = rig({ restore, owed: async () => ({ ...OWES, wait: DECLARED_WAIT }) });
  await standing.reminder.armResumeReminder();
  expect(standing.timers).toEqual([]);
  expect(standing.reminder.phaseWake()).toEqual({ nextReminderAt: null });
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

test("a refused turn arms its timer once the daemon has ended the wait the process knows, and none while it stands", async () => {
  let owed: LegionOwed = { ...OWES, wait: DECLARED_WAIT };
  const { reminder, timers } = rig({ owed: async () => owed });
  const refused = { kind: "refused", message: "Overloaded: the model is busy" } as const;
  reminder.waitDeclared(DECLARED_WAIT.id);

  reminder.turnStarted();
  expect(await reminder.settle(refused)).toBeUndefined();
  expect(timers).toEqual([]);

  owed = OWES;
  reminder.turnStarted();
  expect(await reminder.settle(refused)).toBeUndefined();
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
});
