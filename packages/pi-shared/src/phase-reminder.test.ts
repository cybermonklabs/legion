import { expect, test } from "bun:test";
import { EnvelopeSchema } from "@legion/contracts";
import type { LegionClaimTask, LegionOwed, LegionWaitNews } from "@legion/contracts/legion-api";
import {
  createEnvoyClient,
  EnvoyApiError,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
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

/** A contract the test's client states on every request. */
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

/** The architect of LEGION-208: it works no phase of its own. */
const architect: ClaimCapability = {
  ...implementer,
  role: "architect",
  claimToken: "legion-legion-legion-208-architect",
};

/** What the daemon calls the work it answers is owed (`LegionOwed.work`). */
const WORK = "the implementing phase of LEGION-208";
const OWES: LegionOwed = { owes: true, work: WORK };
const OWES_NOTHING: LegionOwed = { owes: false, work: "" };

/** A turn the worker ended by saying `text`, as `turnEndOf` classifies it on Oh My Pi. */
const said = (text: string) => ({ kind: "settle", lastAssistantText: text }) as const;

/** A turn that ended with the session's own background work still running, as Claude Code's
 * `Stop` reports it: the one settle that buys a quiet wait. */
const inBackground = (text: string) =>
  ({ kind: "settle", lastAssistantText: text, backgroundWork: true }) as const;

/** The line a failed read writes at warn level, once per claim per hour. */
const UNREAD_LINE = "legion: the daemon did not say what this claim owes; no reminder is sent";

/** A daemon nothing reaches: every read of what the claim owes fails. */
const unreachable = async (): Promise<LegionOwed> => {
  throw new Error("connect ECONNREFUSED");
};

/** The task the daemon records for the claim's step, as `POST /legion/v1/claims/task` answers it
 * (`LegionClaimTask.task`). */
const TASK =
  "Working copy: /workspace/LEGION-208\n\nImplement task a of the plan. Resume the existing phase work.";
/** The task route's answer when the daemon records nothing for the claim to start. */
const NO_TASK: LegionClaimTask = { task: "" };
/** What a timer sends with a task the daemon records: one lead line that says why it comes, then
 * the task as the daemon wrote it. */
const recordedTask = (task: string) =>
  `You are between turns. This is the task Legion holds for your current step. Do it now:\n\n${task}`;
/** The line a failed task read writes at warn level, once per claim per hour. */
const TASK_UNREAD_LINE = "legion: the daemon did not say what task it records for this claim";

// A daemon that never answers the owed check: the check gives up once its bound passes, and the
// request it started is aborted then rather than left open, one request per reminder. A read that
// fails reminds no one, and the log says why.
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
    log: { debug: () => {}, warn: (message) => warned.push(message) },
    wakeChanged: () => {},
    owedBoundMs: 20,
  });

  const continuation = await reminder.settle(said("Pushed."));

  expect(continuation).toBeUndefined();
  // The claim asks about itself, authenticated as its other claim routes are.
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

/** A reminder over a real daemon client whose fetch is `answer`, recording every route the
 * check asks for and every line it logs at warn. */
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
    log: { debug: () => {}, warn: (message) => warned.push(message) },
    wakeChanged: () => {},
  });
  return { reminder, routes, warned };
}

// The check keeps its two branches apart: the daemon's answer names the work the reminder gives,
// and everything else is a read that failed, which reminds no one and writes its warn line
// (dispatch://INFRA-2746 R7). It asks the owed route alone and never reads the whole project.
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

/** One line the runner wrote at warn level, with the context it was written with. */
interface WarnLine {
  readonly message: string;
  readonly context: Record<string, unknown> | undefined;
}

interface Rig {
  readonly reminder: PhaseReminder;
  /** Every timer the runner armed, in order; a case fires one by calling its callback. */
  readonly timers: ArmedTimer[];
  /** Every reminder handed to `sendReminder`, delivered or not. */
  readonly sent: string[];
  readonly entries: PhaseStallEntry[];
  readonly published: PublishInput[];
  /** Every warn line the runner wrote, with its context, in order. */
  readonly warnings: WarnLine[];
  /** How many times the daemon was asked what the claim owes. */
  readonly asked: () => number;
  /** How many times the runner asked the host to send the session's activity report now
   * (`wakeChanged`). */
  readonly wakesChanged: () => number;
  /** Every question the runner asked the daemon about the task it records for the claim
   * (`readTask`), in order. */
  readonly taskReads: TaskInput[];
}

/** The runner made afresh, as a process the daemon has just started makes it, with the architect
 * told at the second delivered reminder. The daemon answers `owed` — by default, that the claim
 * owes `WORK`, naming no architect as its owner, so a notice goes to the tree's architect. */
function rig(options: {
  readonly sendReminder?: (
    reminder: string,
    failed: (error: unknown) => void,
    deliveryId: string | undefined
  ) => void | Promise<void>;
  /** Whether the host prepares a turn now (`PhaseReminderDeps.turnPending`); never, unless given. */
  readonly turnPending?: () => boolean;
  /** Whether the host can keep a card with no turn (`PhaseReminderDeps.retainsCards`); no, unless
   * given. */
  readonly retainsCards?: boolean;
  readonly publish?: EnvoyPublish;
  readonly owed?: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly restore?: PhaseStallEntry;
  readonly reportNews?: (input: WaitNewsInput, signal: AbortSignal) => Promise<LegionWaitNews>;
  /** What the daemon answers `POST /legion/v1/claims/task`: that it records no task for the
   *  claim (`NO_TASK`), unless given. */
  readonly task?: (input: TaskInput, signal: AbortSignal) => Promise<LegionClaimTask>;
  /** The bound on the task read, when a case's daemon hangs past it. */
  readonly taskBoundMs?: number;
  /** The bound on the owed check, when a case's daemon hangs past it. */
  readonly architectAfter?: number;
  readonly owedBoundMs?: number;
  /** The publisher's build, which settles before the publisher is handed over, as a first build
   *  that runs Envoy's token command does; the publisher is at hand at once otherwise. */
  readonly buildPublisher?: () => Promise<void>;
  /** The session's claim: the implementer of LEGION-208, a tree root, throughout unless a case
   *  names one. */
  readonly claim?: () => ClaimCapability | undefined;
  /** The runner's clock; the real one when it is left out. */
  readonly now?: () => number;
}): Rig {
  const timers: ArmedTimer[] = [];
  const sent: string[] = [];
  const entries: PhaseStallEntry[] = [];
  const published: PublishInput[] = [];
  const warnings: WarnLine[] = [];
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
    asked: () => asked,
    wakesChanged: () => wakesChanged,
    taskReads,
  };
}

/** Fires the last timer the runner armed. */
function fireLast(timers: readonly ArmedTimer[]): void | Promise<void> {
  const timer = timers.at(-1);
  if (timer === undefined) throw new Error("no timer is armed");
  return timer.callback();
}

// The daemon's answer decides, each way, at the continuation and at every timer after it.
test("a claim the daemon says owes work is reminded of the work the daemon named", async () => {
  const { reminder, timers, sent } = rig({});

  const continuation = await reminder.settle(said("Pushed."));
  expect(continuation).toBe(reminderText("Pushed.", WORK));
  expect(continuation).toContain(`Your turn ended with ${WORK} still owed`);

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(sent).toEqual([reminderText("Still here.", WORK)]);
});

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

  // Each settle the daemon answers owes nothing arms a timer that asks again (R42), with no wake
  // reported.
  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  // A quiet wait is still armed — the rhythm is the reminder's own — and the daemon is asked
  // again when it is due, and answers the same.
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

// An architect works no phase of its own, so its claim owes no phase's work, and the check gives
// that answer itself, at the continuation and at a timer, and asks the daemon nothing while no wait
// is known: here a daemon that would answer that the claim owes work is never asked. Each settle
// arms a timer, whose read of the task the daemon records finds none here, so it sends nothing.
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

// Where the daemon's answer does not arrive, the worker is reminded of nothing at its settle or
// at a timer, the next timer is armed at the reminder's interval, and the log says why: one warn
// line per claim per hour, which names the claim, its issue and the cause. Each failure is the
// real client's, over a daemon that fails that way.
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
    // The bound is the reminder's own, cut short so the hang is over in 20ms.
    const { reminder, timers, sent, warnings } = rig({
      owed: (input, signal) => client.owed(input, { signal }),
      owedBoundMs: 20,
    });

    expect(await reminder.settle(said("Pushed.")), failure).toBeUndefined();
    // The resume timer asks again when it is due: it sends nothing, and arms the next timer at
    // the reminder's interval, as the settle whose read failed did.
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

    // Two failed reads of one claim inside the hour, and one line.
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

// The other side of the rows above, over the same real client: the daemon's success that the
// claim owes nothing reminds of nothing too, and its timer asks the daemon again.
test("a daemon that answers 200 that the claim owes nothing is reminded of nothing", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: (async () => Response.json(OWES_NOTHING)) as unknown as typeof fetch,
  });
  const { reminder, timers, sent, asked } = rig({
    owed: (input, signal) => client.owed(input, { signal }),
  });

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  // A quiet wait is armed, and its timer asks the daemon again.
  expect(await reminder.settle(inBackground("Started the build."))).toBeUndefined();
  await fireLast(timers);
  expect(sent).toEqual([]);
  expect(asked()).toBe(2);
});

/** The tester of LEGION-208, and the work the daemon answers is its own when its phase is open. */
const tester: ClaimCapability = {
  ...implementer,
  role: "tester",
  claimToken: "legion-legion-legion-208-tester",
};
const TESTING = "the testing phase of LEGION-208";

interface StandInDaemon {
  /** What the claim owes, read through the real client. */
  readonly owed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  /** The daemon moves the issue out of the claim's phase. From then on the owed route answers
   * that the claim owes nothing, as `owedBy` (`packages/daemon/internal/api/owed.go`) answers once
   * the issue's phase is another role's. */
  readonly move: () => void;
  /** How many times anything asked the stand-in for the daemon's whole state. */
  readonly stateReads: () => number;
}

/** The real daemon client (`createLegionDaemonClient`) over a stand-in daemon whose owed route
 * answers `owed` until `move` is called, and whose `GET /legion/v1/state` never answers, as
 * INFRA's whole-state read ran past every bound. */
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

// R1: the daemon answers that a claim owes nothing when the issue's phase is another role's, as
// for a tester whose issue the daemon moved back to implementing. Neither its settle nor a timer
// reminds it.
test("a record of another role phase sends no reminder", async () => {
  const daemon = standInDaemon(OWES_NOTHING);
  const { reminder, timers, sent, asked } = rig({ claim: () => tester, owed: daemon.owed });

  expect(await reminder.settle(said("Tested the change."))).toBeUndefined();
  // A turn that ends with its background work running buys a quiet wait, whose timer asks again
  // and sends nothing; so does the resume timer.
  expect(await reminder.settle(inBackground("Started the suite."))).toBeUndefined();
  await fireLast(timers);
  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(asked()).toBe(3);
  expect(daemon.stateReads()).toBe(0);
});

// The control: the daemon answers that the tester owes its own open phase, and the reminder goes,
// at the settle and at the timer after it, naming that work.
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

// R7: a read that runs past its bound reminds no one, at the settle or at a timer. The request it
// started is aborted at the bound, and the next timer is armed at the reminder's interval in the
// reminder's place, so the claim is asked again.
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
  // The resume timer's check armed the next one at the reminder's interval, whose wake is live.
  expect(timers.map((timer) => timer.delayMs)).toEqual([
    DEFAULT_STALL_LIMITS.reminderMs,
    DEFAULT_STALL_LIMITS.resumeMs,
    DEFAULT_STALL_LIMITS.reminderMs,
  ]);
  expect(reminder.phaseWake().nextReminderAt).not.toBeNull();
});

// R7: a failed read writes one warn line per claim per hour, which names the cause, and the hour
// counts from the line written. The runner's clock is stubbed here.
test("a failed read logs its cause once per claim per hour", async () => {
  const start = Date.parse("2026-11-19T12:00:00Z");
  let clock = start;
  let claim: ClaimCapability | undefined;
  const { reminder, sent, warnings } = rig({
    claim: () => claim,
    owed: unreachable,
    now: () => clock,
  });

  // Before the session holds a claim, the check has nothing to ask about, and says so once.
  expect(await reminder.settle(said("Booting."))).toBeUndefined();
  expect(await reminder.settle(said("Still booting."))).toBeUndefined();
  expect(warnings).toEqual([{ message: UNREAD_LINE, context: { cause: "no claim yet" } }]);

  // The claim registers, and three of its reads fail inside one hour: one line, for that claim.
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

  // An hour after that line, the next failed read writes a second.
  clock = start + 60 * 60_000;
  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(warnings.slice(1)).toEqual([line, line]);
  expect(sent).toEqual([]);
});

// R1's last sentence, and R42: a timer whose check decides that the claim owes nothing sends
// nothing, arms the next timer at the reminder's interval so the claim is asked again, and
// reports no wake, asking the host to report that, since no turn starts whose settle would. A
// wake reported past its due time holds the issue's pod from its idle release, and a future one
// explains the claim's quiet to the daemon's silence rule. A timer whose read fails is not that
// answer: it arms the next timer at the reminder's interval and asks the host to report that
// wake.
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

  // The control: a timer whose check reminds starts a turn, and that turn's own settle reports.
  const owing = rig({});
  await owing.reminder.armResumeReminder();
  await fireLast(owing.timers);
  expect(owing.sent).toEqual([reminderText("", WORK)]);
  expect(owing.wakesChanged()).toBe(0);
});

// The check awaits the daemon. A turn that started and settled meanwhile armed a wake of its own,
// and the late answer leaves that wake live: it is the newer turn's, not the stale timer's.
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

// One of the largest groups of reminded roles: a message on the role's topic wakes a role whose
// completion the daemon accepted. The message is an inbound turn, which moves the rhythm's count
// and nothing else, and the turn settles while the daemon answers that the claim owes nothing.
test("a role woken by a role-topic message after its accepted completion is reminded of nothing", async () => {
  let owed: LegionOwed = OWES;
  const { reminder, timers, sent, published } = rig({ owed: async () => owed });

  // The role completes its phase: its last tool call is the completion, which the daemon takes.
  reminder.apply({ kind: "tool-call" });
  owed = OWES_NOTHING;
  expect(await reminder.settle(said("Handed off."))).toBeUndefined();

  // The role-topic message starts a turn, which the role answers and ends.
  reminder.turnStarted();
  reminder.apply({ kind: "inbound" });
  expect(await reminder.settle(said("Answered the architect's question."))).toBeUndefined();
  expect(await reminder.settle(inBackground("Waiting on the architect's reply."))).toBeUndefined();
  await fireLast(timers);

  expect(sent).toEqual([]);
  expect(published).toEqual([]);
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
});

// A daemon that answers the owed read later than the bound has the worker reminded of nothing and
// its architect told nothing: the answer that comes after the bound, naming the work, is never
// read.
test("a read that times out sends no reminder and no notice", async () => {
  // A real daemon over HTTP that answers, saying the claim owes WORK, but only once the test
  // releases it, which it does after both checks were decided: every answer arrives later than
  // the bound.
  const release = Promise.withResolvers<void>();
  // Each request the server took, answered once the test releases it.
  const taken: Promise<void>[] = [];
  let answered = 0;
  const daemon = Bun.serve({
    port: 0,
    fetch: (request) => {
      expect(new URL(request.url).pathname).toBe("/legion/v1/claims/owed");
      const answer = release.promise.then(() => {
        answered += 1;
        return Response.json(OWES);
      });
      taken.push(answer.then(() => undefined));
      return answer;
    },
  });
  try {
    const client = createLegionDaemonClient(daemon.url.href, { pluginContract: CONTRACT });
    const { reminder, timers, sent, published } = rig({
      owed: (input, signal) => client.owed(input, { signal }),
      owedBoundMs: 30,
    });

    // The settle's read times out, and no continuation goes.
    expect(await reminder.settle(said("Pushed."))).toBeUndefined();
    // The resume timer's read times out too: nothing is sent, and the architect is told nothing.
    await reminder.armResumeReminder();
    await fireLast(timers);
    expect(sent).toEqual([]);
    expect(published).toEqual([]);
    expect(answered).toBe(0);

    // The daemon answers now, past the bound: an answer naming the work changes nothing. A read
    // the bound aborted before its request reached the server is never answered, so this waits
    // for the requests the server took. The timer the failed read armed is the one wake left.
    release.resolve();
    await Promise.all(taken);
    expect(sent).toEqual([]);
    expect(published).toEqual([]);
    expect(timers.map((timer) => timer.delayMs)).toEqual([
      DEFAULT_STALL_LIMITS.reminderMs,
      DEFAULT_STALL_LIMITS.resumeMs,
      DEFAULT_STALL_LIMITS.reminderMs,
    ]);
    expect(reminder.phaseWake().nextReminderAt).not.toBeNull();
  } finally {
    await daemon.stop(true);
  }
});

/** The implementer of LEGION-209, a child of the tree LEGION-208. */
const child = {
  ...implementer,
  claimToken: "legion-legion-legion-209-implementer",
  issue: "LEGION-209",
};

/** The child's own architect claim, and the tree's, as the daemon names them. */
const CHILD_ARCHITECT = "legion-legion-legion-209-architect";
const TREE_ARCHITECT = "legion-legion-legion-208-architect";

/** What the daemon answers the child's implementer owes, naming its owner when one is given. */
const childOwes = (architect?: string): LegionOwed => ({
  owes: true,
  work: "the implementing phase of LEGION-209",
  ...(architect === undefined ? {} : { architect }),
});

// The notice goes to the architect the daemon names as the claim's owner in its owed answer: a
// child whose own architect claim is live owns its workers, so the daemon names that architect,
// and the worker tells it. Nothing else of the daemon is read for it.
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
  // One owed read per reminder, and no other daemon read.
  expect(asked()).toBe(2);
});

// A child whose own architect is retired or failed is owned by the architect above it, which the
// daemon names in its stead: the notice goes to the architect named. An answer that names no
// architect names nobody, and the notice goes to the tree's architect, named from the claim's tree
// and LEGION_PROJECT. An answer that named the owner is kept, so a notice whose own answer names
// none still reaches it. A read that fails at every reminder sends no reminder, so it earns no
// notice to anyone.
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

// The architect notice renders the daemon's answer: the work the daemon named, in its text and in
// its facts.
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

// Oh My Pi's `pi.sendMessage` resolves only once the turn the reminder starts ends, and the runner
// awaits what the sender returns before it tells the architect (GPT-6.1 Sol's finding 1 on
// cybermonklabs/legion#6963 at c77f4e04,
// dispatch://LINUX-2309/comment/97c3cb77-6db0-4866-b5dc-25b0d189c80c). Oh My Pi's sender sends and
// returns nothing, so the notice at the threshold goes out while that turn still runs.
test("Oh My Pi's sender returns nothing, so the notice at the threshold does not wait for the turn its reminder starts", async () => {
  const sends: unknown[] = [];
  const sendReminder = ompReminderSender({
    sendMessage: (message, options) => {
      sends.push({ message, options });
      // The reminder's whole turn, which does not end within this row.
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

/** The settles of a run that, were every one of them reminded, reaches `architectAfter` (2 in the
 * rig) and passes it: the continuation, a timer, a quiet wait's timer and one more timer. Each
 * timer a settle arms is fired as it comes due. */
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

// R5: the notice follows the daemon's answer. A role whose claim does not work the issue's current
// phase is answered that it owes nothing, so it is reminded of nothing, and no run of reminders
// reaches its architect. The reminder reads that one answer and never the whole state, which the
// stand-in never answers.
test("tells the architect nothing for a role whose claim does not work the current phase", async () => {
  const daemon = standInDaemon(OWES_NOTHING);
  const run = rig({ claim: () => tester, owed: daemon.owed });

  await settlePastTheThreshold(run);

  expect(run.sent).toEqual([]);
  expect(run.published).toEqual([]);
  // Asked at the two settles that read and at each of the four timers fired, each of which asks
  // again (R42).
  expect(run.asked()).toBe(6);
  expect(daemon.stateReads()).toBe(0);
});

// The control: a role that owes its phase is reminded past `architectAfter`, and its architect is
// told once, by a notice whose source is the worker's own session.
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

// R8: the daemon moves an issue out of a role's phase while the role's turn runs. On 2026-11-17 a
// conflict moved INFRA-1117 and INFRA-3080 out of testing, and their testers were reminded at
// every turn end after it. From the move on the daemon answers that the tester owes nothing, so
// the turn ends with no continuation, no timer after it reminds, and no run of settles past
// `architectAfter` tells the architect. The tester made no completion call: the daemon's answer
// alone ends the reminding.
test("a tester the daemon moved out of its phase while in a turn ends that turn with no reminder, having made no handoff_complete call", async () => {
  const daemon = standInDaemon({ owes: true, work: TESTING });
  const run = rig({ claim: () => tester, owed: daemon.owed });

  // The daemon's task starts the turn while the testing phase is open, and the tester runs the
  // suite: tool calls, none of them handoff_complete.
  run.reminder.turnStarted();
  run.reminder.apply({ kind: "inbound" });
  run.reminder.apply({ kind: "tool-call" });
  // The daemon moves the issue back to implementing while the turn runs.
  daemon.move();

  expect(await run.reminder.settle(said("Ran the suite; two tests fail."))).toBeUndefined();
  await settlePastTheThreshold(run);

  expect(run.sent).toEqual([]);
  expect(run.published).toEqual([]);
  // The daemon was asked at each decision: at three settles, and at the four timers fired, each
  // of which sent nothing and asked again with no wake reported (R42).
  expect(run.asked()).toBe(7);
  expect(new Set(run.timers.map((timer) => timer.delayMs))).toEqual(
    new Set([DEFAULT_STALL_LIMITS.reminderMs])
  );
  expect(run.reminder.phaseWake()).toEqual({ nextReminderAt: null });
  expect(daemon.stateReads()).toBe(0);
});

/** The reviewer of LEGION-208, and the work the daemon answers is its own while the issue is in
 * review. */
const reviewer: ClaimCapability = {
  ...implementer,
  role: "reviewer",
  claimToken: "legion-legion-legion-208-reviewer",
};
const REVIEWING = "the reviewing phase of LEGION-208";

// R8: a role's own backward move is a move out of its phase too. The reviewer finds the change
// wrong and calls request_backward_move, which the daemon takes: the issue is back in
// implementing, and from then on the daemon answers that the reviewer owes nothing. The reviewer
// made no completion call, and nothing reminds it: not the turn's end, not a timer, not a run of
// settles past `architectAfter`.
test("a reviewer moved out of its phase by its own request_backward_move is reminded of nothing", async () => {
  const daemon = standInDaemon({ owes: true, work: REVIEWING });
  const run = rig({ claim: () => reviewer, owed: daemon.owed });

  // The daemon's task starts the turn while the issue is in review. The reviewer reads the change
  // and calls request_backward_move, and the daemon moves the issue as the call runs.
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

// The control: the same turn of the tester, and no move. The daemon still answers that the
// tester owes its open phase, so the turn that ended with no completion is continued, each timer
// after it reminds, and the run tells the architect once it reaches `architectAfter`.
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

// R8, R1's last sentence and R42: a timer armed while the daemon answers that the tester owes its
// phase fires after the daemon moved the issue out of that phase. Its check reads the answer of
// the moment it fires, which is that the tester owes nothing: it sends nothing, arms the next
// timer so the tester is asked again, and reports no wake, asking the host to report that. A wake
// reported past its due time holds the issue's pod from its idle release.
test("a reminder timer armed before the daemon moved the issue out of its phase fires after the move, sends no reminder and reports no wake", async () => {
  const daemon = standInDaemon({ owes: true, work: TESTING });
  const run = rig({ claim: () => tester, owed: daemon.owed });

  // The tester's turn ends while its phase is open, and the continuation goes. The turn the
  // continuation starts ends with no completion too, and its settle arms the timer of the next
  // reminder.
  expect(await run.reminder.settle(said("Ran the suite; two tests fail."))).toBe(
    reminderText("Ran the suite; two tests fail.", TESTING)
  );
  run.reminder.turnStarted();
  expect(await run.reminder.settle(said("Still running the suite."))).toBeUndefined();
  expect(run.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  expect(run.reminder.phaseWake().nextReminderAt).not.toBeNull();

  // The daemon moves the issue back to implementing, and then the timer fires.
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

// A turn whose read failed counts no reminder toward the notice: a worker one reminder short of it
// whose next three reads fail tells its architect nothing, and its count stands.
test("three failed reads send no report to the architect", async () => {
  const { reminder, timers, sent, published, entries, asked } = rig({
    owed: unreachable,
    restore: { state: "active", count: 1, reported: false },
  });

  // The restored count makes each settle's reminder a timer's, and each timer's read fails.
  for (const text of ["Still here.", "Still here.", "Still here."]) {
    expect(await reminder.settle(said(text))).toBeUndefined();
    await fireLast(timers);
  }

  expect(asked()).toBe(3);
  expect(sent).toEqual([]);
  expect(published).toEqual([]);
  expect(entries.at(-1)).toMatchObject({ count: 1, reported: false });
});

// A restarted plugin reminds no role the daemon says owes nothing (dispatch://INFRA-2746). A
// machine made afresh — with no record, or with a record an earlier release wrote, closed or
// open — holds nothing a restart could reset: while the daemon answers that the claim owes
// nothing, it reports nothing, from its resume timer or from any settle.
test("a reminder machine made afresh reports nothing while the daemon answers that the claim owes nothing", async () => {
  // Each record as a host hands it over: through `phaseStallEntryFrom`, which every host's
  // restore reads its record with.
  const records = [
    undefined,
    { state: "active", count: 0, reported: false },
    // The states an earlier release wrote are read as the rhythm's `active`.
    { state: "closed", count: 0, reported: false },
    { state: "open", count: 3, reported: true },
  ].map((data) => ({
    label: JSON.stringify(data ?? "no record"),
    entry: phaseStallEntryFrom(data),
  }));
  // Every record but the absent one reads, so no row silently tests "no record" twice.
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

    // And the same fresh machine, on the same record, is reminded the moment the daemon answers
    // that work is owed: a restart changes nothing about whether a role is reminded, in either
    // direction, and what decides is the answer.
    const owing = rig(entry === undefined ? {} : { restore: entry });
    await owing.reminder.armResumeReminder();
    await fireLast(owing.timers);
    expect(owing.sent, label).toEqual([reminderText("", WORK)]);
  }
});

// The daemon's own update message arrives over Envoy, which the reminder reads as an inbound
// message. It moves the rhythm's count and nothing else, so a role whose phase has closed is
// reminded of nothing after it. There is no guard for this: with no model of the phase, nothing
// an inbound message moves can decide that a reminder goes out.
test("an update message sent to a role whose phase is closed produces no reminder", async () => {
  const { reminder, timers, sent } = rig({ owed: async () => OWES_NOTHING });

  // The role finished its phase: its last tool call was the completion, and its turn settled.
  reminder.apply({ kind: "tool-call" });
  expect(await reminder.settle(said("Handed off."))).toBeUndefined();

  // The daemon's update message, and the turn it starts.
  reminder.turnStarted();
  reminder.apply({ kind: "inbound" });
  expect(await reminder.settle(said("Nothing of mine to push."))).toBeUndefined();
  expect(await reminder.settle(said("Still nothing."))).toBeUndefined();
  // Each timer those settles armed, once: a timer the daemon answers owes nothing arms the next,
  // which asks again later (R42).
  for (const timer of [...timers]) await timer.callback();

  expect(sent).toEqual([]);
});

// The acceptance of one run's notice, landing after the worker's own turn reset the count and a
// new run began, must not mark the new run as told: that would silence its notice at every
// threshold until the count reset again.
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

  // The run's continuation, then the timer reminder that brings the count to the threshold, whose
  // publish the listener has not answered yet.
  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  const delivered = fireLast(timers);
  await reached.promise;
  const firstKey = published[0]?.idempotencyKey;
  expect(firstKey).toMatch(/^[0-9a-f-]{36}$/);

  // The worker answers in the reminder's own turn, and its next settle opens a new run.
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

  // The new run reaches the threshold and tells the architect under a key of its own.
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(2);
  expect(published[1]?.idempotencyKey).toMatch(/^[0-9a-f-]{36}$/);
  expect(published[1]?.idempotencyKey).not.toBe(firstKey);
  expect(entries.at(-1)).toMatchObject({ count: 2, reported: true });
});

// The publisher's first build can run Envoy's token command, and the event loop goes on serving
// the worker meanwhile: a turn that resets the count lands inside that wait. The notice must then
// tell nothing, since its run has ended: read after the wait, it would tell the architect of a
// worker that "has let 0 reminders go unanswered". The next run is told as any run is.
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

  // The run reaches the threshold; its notice waits for the publisher.
  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  const delivered = fireLast(timers);
  await building.promise;

  // The worker acts meanwhile, which ends the run, and the publisher is built after.
  reminder.apply({ kind: "tool-call" });
  built.resolve();
  await delivered;
  expect(published).toEqual([]);
  expect(entries.at(-1)).toMatchObject({ count: 0, reported: false });

  // The next run reaches the threshold and tells the architect of its two reminders.
  expect(await reminder.settle(said("Working on it."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(1);
  expect(published[0]?.message).toContain("has let 2 reminders go unanswered");
  expect(entries.at(-1)).toMatchObject({ count: 2, reported: true });
});

// A run whose claim has ended sends no notice, so it builds no publisher for one either: the
// first build can run Envoy's token command, and a broker trade would buy a token for nothing.
test("a run whose claim has ended builds no publisher for its notice", async () => {
  let claimed = true;
  let builds = 0;
  const { reminder, timers, published } = rig({
    claim: () => (claimed ? implementer : undefined),
    buildPublisher: async () => {
      builds += 1;
    },
  });

  // The run reaches the threshold, and its claim ends before the reminder that would tell.
  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  claimed = false;
  await fireLast(timers);
  expect(builds).toBe(0);
  expect(published).toEqual([]);
});

// A failure other than "no live session holds the role" is not dropped: the next delivered
// reminder of the run publishes the same notice again, under the same key, until one is accepted.
test("a notice the listener failed is published again by the run's next reminder, under the same key", async () => {
  let attempt = 0;
  const { reminder, timers, entries, published, warnings } = rig({
    publish: async () => {
      attempt += 1;
      if (attempt > 1) return {};
      throw new EnvoyApiError({
        method: "POST",
        url: "http://listener.test/v1/messages/publish",
        status: 503,
        responseBody: JSON.stringify({ error: "the listener is restarting" }),
      });
    },
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(1);
  expect(warnings).toMatchObject([
    { message: "legion: the architect was not told its worker is stalled" },
  ]);
  const failed = entries.at(-1);
  expect(failed).toMatchObject({ count: 2, reported: false });
  expect(failed?.reportKey).toBe(published[0]?.idempotencyKey);

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(2);
  expect(published[1]?.idempotencyKey).toBe(failed?.reportKey);
  expect(entries.at(-1)).toMatchObject({ count: 3, reported: true, reportKey: failed?.reportKey });

  // Accepted once is told once.
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(2);
});

// The notice sends no `keep` field, so a listener keeps it for an architect role that no live
// session holds, and answers 202 kept. That is not the architect being told: the copy waits for
// the next session that holds the role, and is dropped if none takes it in its hour. So the run's
// next delivered reminder publishes the notice again. A listener that names `kept_until` answers
// a repeat of the key with the copy it still holds, so the key stays. A listener of an earlier
// release names no time and answers a repeat as the first copy for 72 hours, even after it
// dropped that copy, so the next attempt mints a new key (dispatch://INFRA-2846, R6).
test("the owner notice is kept", async () => {
  const requests: Record<string, unknown>[] = [];
  // The listener's answers in turn: kept with its time, kept with no time (an earlier release),
  // and kept with its time again.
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
  // The notice asks for no `keep`, and none reaches the listener.
  expect(published[0]).not.toHaveProperty("keep");
  expect(requests[0]).not.toHaveProperty("keep");
  // Nobody was told, and that is not this worker's doing: no warning, and the notice stands.
  expect(warnings).toEqual([]);
  const kept = entries.at(-1);
  expect(kept).toMatchObject({ count: 2, reported: false });
  expect(kept?.reportKey).toBe(published[0]?.idempotencyKey);

  // The next reminder publishes again, under the same key. This answer names no time.
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(2);
  expect(published[1]?.idempotencyKey).toBe(kept?.reportKey);
  expect(requests[1]).not.toHaveProperty("keep");
  const timeless = entries.at(-1);
  expect(timeless).toMatchObject({ count: 3, reported: false });
  expect(timeless).not.toHaveProperty("reportKey");

  // So the reminder after it publishes under a new key.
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

// A listener answers a notice whose key another sender's message already holds with that
// message's ids and times alone (`requestSender.answer` in the listener). Nothing reached the
// architect, so the notice is not reported, its key is cleared, and the next reminder publishes it
// under a new key. The control is the envelope schema every answer was read by before, which
// throws on that answer.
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

// A listener answers 404 with nothing kept when its keep failed, and a listener of an earlier
// release answers it for an architect role whose holder is not live. That is the answer this
// sender's retry exists for. Nobody was told, so the next delivered reminder publishes again
// under the same key, and the worker's transcript gets no warning for something that is not its
// doing.
test("a notice no session held the architect role for is published again by the run's next reminder, under the same key", async () => {
  let attempt = 0;
  const { reminder, timers, entries, published, warnings } = rig({
    publish: async () => {
      attempt += 1;
      if (attempt > 1) return {};
      throw new EnvoyApiError({
        method: "POST",
        url: "http://listener.test/v1/messages/publish",
        status: 404,
        responseBody: JSON.stringify({
          error: "no holder for role architect",
          reason: "unclaimed",
        }),
      });
    },
  });

  expect(await reminder.settle(said("Pushed."))).toBeString();
  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(1);
  expect(warnings).toEqual([]);
  const refused = entries.at(-1);
  expect(refused).toMatchObject({ count: 2, reported: false });

  expect(await reminder.settle(said("Still here."))).toBeUndefined();
  await fireLast(timers);
  expect(published).toHaveLength(2);
  expect(published[1]?.idempotencyKey).toBe(refused?.reportKey);
  expect(entries.at(-1)).toMatchObject({ count: 3, reported: true });
});

// No turn starts on a reminder that never reached the worker, so no settle would arm the next
// one: the runner uncounts it and arms the next itself, and the reminding goes on.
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
  // Still at the continuation's count: the failed one counted for nothing, so it told no one.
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

// A turn that started while the failed write was in flight is a turn whose settle arms the next
// reminder, so the runner arms none of its own on top of it.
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

// The whole of dispatch://INFRA-264: every turn of that implementer was refused by the provider,
// and every reminder it was given at once bought another refused turn. So a refused turn earns no
// continuation; but the daemon's task for the phase ended with that turn, and a refusal that can
// clear fails no claim (dispatch://INFRA-4508), so one delayed reminder follows it rather than
// silence (the architect's decision, review round 2).
test("a refused turn reminds once, after the delay and not before", async () => {
  const { reminder, timers, sent, entries } = rig({});
  const recorded = entries.length;

  expect(
    await reminder.settle({ kind: "refused", message: "Overloaded: the model is busy" })
  ).toBeUndefined();

  expect(sent).toEqual([]);
  // Nothing of the state moved, the words the worker last said included: the provider's are not
  // the worker's, and the architect's notice quotes the worker.
  expect(entries).toHaveLength(recorded);
  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);

  await fireLast(timers);

  // Once: the delivered reminder arms no second timer, and the next turn settles its own.
  expect(sent).toEqual([reminderText("", WORK)]);
  expect(timers).toHaveLength(1);

  // The next turn the worker does answer is reminded as any later settle of a run is: the first
  // reminder of this run has gone out, so this one comes from a timer too.
  expect(await reminder.settle(said("Pushed."))).toBeUndefined();
  expect(timers).toHaveLength(2);
});

// A run of refusals that can clear — a provider overloaded, a team limit — fails no claim, a
// reminder's own turn included: the daemon judges that turn from its turn-outcome report, counts
// it in the claim's run of provider-error turns, and at six in a row sends the `provider-errors`
// notice once (dispatch://INFRA-4508; `providerErrorRunReached` in the daemon's
// `workflow_supervision.go` says to whom). So each refused turn arms the next reminder at the same
// pace, for as long as the run lasts, and the worker is reminded again the moment its provider
// takes a turn. Only the daemon failing the claim stops them (the case below).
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

// A refusal that cannot clear fails the claim, which is the daemon's own word that this session's
// work is the architect's to decide: the daemon fails it at once, whether the refused turn ran its
// prompt or was a reminder's own, which it judges from the turn-outcome report
// (dispatch://INFRA-4508). The timer the refused turn armed still fires, and the daemon answers
// its owed check that the failed claim owes nothing, so nothing is written into a session nobody
// can act on, and the reminding ends. The reminder holds no model of the claim's failure: the
// daemon's answer is the whole of it.
test("a refused turn whose claim the daemon failed reminds nothing", async () => {
  const { reminder, timers, sent, asked } = rig({ owed: async () => OWES_NOTHING });

  expect(
    await reminder.settle({ kind: "refused", message: "Refusal (reasoning_extraction)" })
  ).toBeUndefined();
  // The refused settle asks nothing: it earns no reminder of its own, only the timer.
  expect(asked()).toBe(0);

  expect(timers).toHaveLength(1);
  await fireLast(timers);

  expect(asked()).toBe(1);
  expect(sent).toEqual([]);
});

// The wait a `ready_for_update` answer creates is `awaiting-update`, and nothing is armed in it:
// the daemon is what wakes the worker, with the task it held behind the round, once the round
// has replaced the pod. A timer fired in that wait would steer a real turn into the worker
// instead: its work would go with the pod, and before the round's bound a running turn holds the
// replacement back, so a reminder every `reminderMs` would keep the round from ending early. The
// wait of a turn that ended with its background work running is untouched: it is the reminder's
// to time out.
test("the wait an update answer creates arms no reminder, where background work still arms one", async () => {
  const { reminder, timers, sent, entries, asked } = rig({});

  reminder.apply({ kind: "update-answered" });
  expect(await reminder.settle(said("Pushed and answered."))).toBeUndefined();

  expect(timers).toEqual([]);
  expect(sent).toEqual([]);
  // Nothing is asked of the daemon in this wait either: no reminder is due.
  expect(asked()).toBe(0);
  // The record holds the wait as the plain `waiting` it is a kind of: nothing restores a record
  // without a relaunch, and that relaunch is this round over (`recordedPhaseStall`).
  expect(entries.at(-1)).toMatchObject({ state: "waiting", count: 0 });

  // A second turn in the same wait — a question answered while the pod waits to be replaced —
  // arms none either.
  expect(await reminder.settle(said("Still waiting for the pod."))).toBeUndefined();
  expect(timers).toEqual([]);

  // The daemon wakes the worker with the task it held behind the round: the rhythm is active
  // again, and a turn that ends with background work buys the quiet wait the reminder ends.
  reminder.apply({ kind: "inbound" });
  expect(await reminder.settle(inBackground("Started the reviewer's checks."))).toBeUndefined();

  expect(timers).toHaveLength(1);
  expect(timers[0]?.delayMs).toBe(DEFAULT_STALL_LIMITS.reminderMs);
});

/** When `DECLARED_WAIT` was declared, and its wake an hour later. */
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

/** The wait the architect of LEGION-208 declared on the run of its acceptance, as the daemon's
 * owed answer names it while it stands. */
const ARCHITECT_WAIT: NonNullable<LegionOwed["wait"]> = {
  ...DECLARED_WAIT,
  id: "wait-architect",
  claim: architect.claimToken,
};

/** The clock of a test whose declared wait still stands: the time `DECLARED_WAIT` was declared,
 * an hour before its wake. A phase worker in a standing wait arms its timer at the wait's wake,
 * and asks again at the reminder's interval once that wake has passed, so such a test reads this
 * clock rather than the real one, which is past the fixture's wake. */
const DECLARED_NOW = Date.parse(DECLARED_AT);
/** The delay from `DECLARED_NOW` to `DECLARED_WAIT`'s wake, and that wake as a wake report reads. */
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

// The wait a record names is the process's copy of the daemon's, and it may have ended while the
// process was away: its time came, and the start that says so never reached a turn. Only the
// daemon's answer that the wait still stands keeps the resume timer off; the one timer armed then
// is at the wait's wake.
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

// No host reads a WAITING line any more: the reply's words buy no quiet wait, so a worker that
// owes its phase is reminded at the turn's end as for any other reply, and told there to declare
// its wait with `declare_wait`.
test("a reply with a WAITING line is reminded as any reply is, and arms no quiet wait", async () => {
  const { reminder, timers } = rig({});
  expect(await reminder.settle(said("Pushed.\nWAITING on CI."))).toBe(
    reminderText("Pushed.\nWAITING on CI.", WORK)
  );
  expect(timers).toEqual([]);
});

// A turn that ends with the session's own background job running is not stalled, and its quiet
// wait has no setting of its own: the next reminder comes at the reminder's own interval, unless
// the job's result starts a turn first.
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

// A resumed worker whose run holds a standing declared wait gets its next check from the daemon
// at the wait's time. Where its process holds no copy of that wait (a declaration whose answer was
// lost, or whose record the process did not keep), the boot asks the daemon nothing and arms the
// resume timer, and that timer's own read names the wait: it sends nothing into it, since a quiet
// check of no reply has no text (`quietReminderText`), and it clears the wake it armed. The control
// is the same timer with no standing wait, which reminds.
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

// The prompt that tells the agent its wait's time came ends that wait, so a refusal of that
// prompt's turn must arm the next timer on the daemon's answer rather than on the copy, for a
// phase worker and for an architect alike. While the wait stands, a phase worker's timer is at the
// wait's wake, and an architect's wait arms none.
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

// p-plugin-resend P1 (dispatch://INFRA-3570): a worker that owes its phase and sits between turns
// is sent, by its due timer, the task the daemon records for its step (`POST
// /legion/v1/claims/task`), after one line that says why it comes. That recovers a task delivery
// the worker never received. The reminder is counted as any reminder is, so the architect notice
// comes at the threshold as it did, naming the work the owed answer named.
test("a due timer of a worker that owes its phase sends the task Legion records for its step, after one lead line, counted as a reminder", async () => {
  const { reminder, timers, sent, entries, published, taskReads } = rig({
    task: async () => ({ task: TASK }),
    restore: { state: "active", count: 1, reported: false },
  });

  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(sent).toEqual([recordedTask(TASK)]);
  // The claim asks about itself, authenticated as its other claim routes are.
  expect(taskReads).toEqual([
    {
      claimToken: implementer.claimToken,
      sessionId: implementer.sessionID,
      secret: implementer.secret,
    },
  ]);
  expect(entries.at(-1)).toMatchObject({ count: 2 });
  // The rig tells the architect at the second reminder, so this one reached the threshold.
  expect(published).toHaveLength(1);
  expect(published[0]?.message).toContain(`its turns keep ending with ${WORK} still owed`);
});

// The control of the row above: a daemon that records no task for the claim answers an empty one,
// and the timer sends today's reminder, which names the work the owed answer named.
test("an empty task answer sends today's reminder text", async () => {
  const { reminder, timers, sent, taskReads } = rig({ task: async () => NO_TASK });

  await reminder.armResumeReminder();
  await fireLast(timers);

  expect(taskReads).toHaveLength(1);
  expect(sent).toEqual([reminderText("", WORK)]);
});

// A task read that fails, or that the daemon does not answer inside its own bound, sends today's
// reminder too: the owed answer already said the claim owes its phase. The hung request is aborted
// at the bound, and the cause goes to the log once per claim per hour.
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

// The task read awaits the daemon, so the timer reads the generation again after it: a turn that
// started meanwhile owns the worker now, and the timer sends nothing and counts nothing. An answer
// that names the claim's pending delivery is named back to the daemon to forget, on either host:
// the daemon's mark holds only until the next turn that names nothing ends, and the host may start
// the text's turn after that, whether a turn is running, has ended, or ended with another started
// after it. The control: an answer that names no delivery is named back to no one.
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
        if (input.forget !== undefined) return Promise.resolve({ task: "" });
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
    expect(
      taskReads.flatMap((input) => (input.forget === undefined ? [] : [input.forget])),
      label
    ).toEqual([...forgets]);
  }
});

// A send of a pending delivery's task that fails tells the daemon so (`forget`), so no turn of
// another origin is taken for that delivery's, and the task stays pending for the next ask; the
// next timer is armed as after any failed send. A failed send of a task that names no delivery
// tells the daemon nothing.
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
    expect(
      taskReads.flatMap((input) => (input.forget === undefined ? [] : [input.forget])),
      label
    ).toEqual([...forgets]);
    expect(
      timers.map((timer) => timer.delayMs),
      label
    ).toEqual([DEFAULT_STALL_LIMITS.resumeMs, DEFAULT_STALL_LIMITS.reminderMs]);
  }
});

// p-plugin-resend P2: a timer whose owed read fails does not give up. It arms the next timer at
// the reminder's interval and asks the host to report that wake, so the claim is asked again; the
// read that answers sends the reminder.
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

// P2 counts a check that found no claim yet as a read that failed: the timer asks again later.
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

// P2 at a settle: the run's first reminder was due, and the read that would decide it failed. No
// continuation goes, and a timer is armed at the reminder's interval, so the settle's report
// carries a wake and the claim is asked again.
test("a settle whose owed read fails gives no continuation and arms a timer at the reminder's interval", async () => {
  const { reminder, timers, sent } = rig({ owed: unreachable });

  expect(await reminder.settle(said("Pushed."))).toBeUndefined();

  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  expect(reminder.phaseWake().nextReminderAt).not.toBeNull();
  expect(sent).toEqual([]);
});

// p-plugin-resend P3: a turn that no `session_stop` pass reported cannot hand the run's first
// reminder to the host, so a timer at the reminder's interval carries it instead. The reminder is
// still not counted until it goes, and the run is not marked as continued, so the next run's first
// settle continues that run.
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

/** What the daemon records for the architect that owes the owner step of an open acceptance. */
const OWNER_TASK = "Accept LEGION-208: read its record and sign off or send it back.";

// p-plugin-resend P4: an architect's boot arms its timer, and at due, with no turn since, the
// timer asks the daemon for the task it records for the architect. A task is sent, after the lead
// line, uncounted and with no architect notice; what the claim owes is never asked.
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

// P4: each settle of an architect that is not refused arms the timer at the reminder's interval,
// a turn ending with background work included, and none in the wait an update answer creates.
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

// P4 and R42: an empty task answer sends nothing and asks again at the reminder's interval with no
// wake reported, as a check that decides not to remind does; a read that fails arms the next timer
// at the reminder's interval and reports its wake.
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

// R42: the plugin asks for its agent's task whenever the agent is between turns with none, so an
// empty answer does not end the asking. An architect's timer that finds no task recorded, as one
// whose acceptance has not opened yet, arms the next at the reminder's interval; once the
// acceptance opens, with no turn between, that next timer sends the owner step. The re-armed timer
// reports no wake: it is an ask, not a reminder due, so the daemon's silence rule reads the
// architect's quiet as it reads one whose timer cleared.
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

// The same for a phase worker the daemon answers owes nothing for now, as one a merge forward
// holds (`record.MergeForwardHolds`): its timer asks the task route, which answers no pending
// delivery (a resume task is the answer only to a worker that owes its phase), sends nothing, and
// arms the next at the reminder's interval, reporting no wake; once the record owes its phase
// again with no turn between, that next timer sends the task the daemon records for its step.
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

// p-plugin-resend P5: while a declared wait stands unanswered no task is read, for any role. The
// worker's owed answer names the wait; the architect knows the wait it declared, and the daemon's
// owed answer names it while it stands, so the architect's resume timer, like a worker's whose
// wait the process knows, is not armed into it. The last case is the control: the same architect
// with no wait is sent its task.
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

// The daemon ends an architect's declared wait with a prompt of its own when the wait's time comes,
// which the host reads as an inbound message and not as news of the wait, so nothing in the process
// ends its copy of the wait. Its due timer reads the wait from the daemon's owed answer: an answer
// that names no wait is the wait ended, and the timer reads and sends the task the daemon records
// for the architect. The control: an answer that still names the wait reads no task and clears the
// wake.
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

// An architect whose owed read fails while its declared wait is known reads no task: the read
// decided nothing about the wait, so the timer arms the next one at the reminder's interval,
// reports that wake and logs why, and the next read decides.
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

/** What a due timer did: cleared its wake, armed the next at the reminder's interval after a read
 * that failed (`retry`, its wake reported) or after an empty answer (`ask`, no wake reported), or
 * sent `text`, counted toward the architect notice or not. */
type DueOutcome = "clear" | "retry" | "ask" | { readonly text: string; readonly counted: boolean };

// One due path for both roles (`dueChoice`): a phase worker's timer and an architect's read the
// owed check, the wait the daemon names and the task the daemon records the same way, and differ
// only where the role decides. An architect owes no phase's work, so the daemon's word that it
// owes nothing does not stop it, and it is never sent the correction of a tool call written as
// text into its wait; where no task is recorded a worker is sent its owed reminder and an
// architect nothing, asking again (R42), or a read again after a failed read; and only a
// worker's send is counted, with the architect notice at the threshold. Each architect declared a
// wait first, so its check reads the daemon's answer as a worker's does.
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
      // The wait's wake has passed (DECLARED_WAIT's `wakeAt`) while the daemon still names it: a
      // worker asks again, as its prompt of the wait's end may have been lost; an architect's
      // wait is the daemon's to end.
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
          // An architect owes no phase's work, whatever the case: the daemon answers it nothing.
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
      // The rig tells the architect at the second reminder: a counted send from a count of one
      // reaches it, and an uncounted one leaves the count and tells no one.
      expect(run.entries.at(-1)?.count, label).toBe(want.counted ? 2 : 1);
      expect(run.published, label).toHaveLength(want.counted ? 1 : 0);
    }
  }
});

// R42: the ask recovers a missed delivery. A later delivery dropped to a long-lived session leaves
// its claim behind the entry the delivery raised, so the daemon answers that the claim owes
// nothing (the owed route's behind rule) while the claim still holds that delivery, unconfirmed.
// The due timer of a worker the daemon says owes nothing still asks the task route, which answers
// a pending delivery no turn took with its id (D3), and sends it, uncounted: the owed answer named
// no work. The control: an empty task answer sends nothing and asks again.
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

// P5 and R42: no task is read while a declared wait stands, whatever the owed answer. A worker the
// daemon says owes nothing whose owed answer still names its standing wait (a merge forward that
// holds it while its CI wait stands) asks the task route nothing at its timer, and asks again
// later; the control, the same worker whose answer names no wait, reads the task route once and
// is sent the pending delivery it answers.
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

/** Lets the promise callbacks a host's late answer queued run: a bounded run of microtask turns,
 * no wall-clock wait. */
const drained = async (): Promise<void> => {
  for (let turn = 0; turn < 20; turn += 1) await Promise.resolve();
};

// The daemon confirms an answered delivery only on the plugin's word that a turn carries its text
// (`carried`, `POST /legion/v1/claims/task`). The host tells the runner each input of its own it
// sees start or join a turn (`inputStarted`): the text of a task sent with its delivery id names
// that delivery to the daemon, once; a turn of another input names nothing, and neither does a
// task the daemon answered without an id, which no prompt of the daemon's delivered.
test("the turn that carries a sent task's text names its delivery to the daemon, and no other input does", async () => {
  const { reminder, timers, sent, taskReads } = rig({
    task: async () => ({ task: TASK, deliveryId: "outbox:42" }),
  });
  await reminder.armResumeReminder();
  await fireLast(timers);
  expect(sent).toEqual([recordedTask(TASK)]);
  reminder.turnStarted();
  await reminder.inputStarted("Continue with the review.");
  expect(taskReads.map((input) => input.carried)).toEqual([undefined]);
  await reminder.inputStarted(recordedTask(TASK));
  expect(taskReads.map((input) => input.carried)).toEqual([undefined, "outbox:42"]);
  await reminder.inputStarted(recordedTask(TASK));
  expect(taskReads).toHaveLength(2);

  const unnamed = rig({ task: async () => ({ task: TASK }) });
  await unnamed.reminder.armResumeReminder();
  await fireLast(unnamed.timers);
  await unnamed.reminder.inputStarted(recordedTask(TASK));
  expect(unnamed.taskReads).toHaveLength(1);
});

// Oh My Pi's `pi.sendMessage` settles only once the turn it starts ends, and where it rejects, the
// pinned host may have recorded the card with no turn of its own, and no later turn may come: a
// late failure (`failed`) names nothing back to the daemon, uncounts the send, and arms a timer at
// the reminder's interval that reads the task again (the agent is told twice at worst). A card the
// host took arms the post-send timer instead: one timer of each outcome. The card's text seen
// while no turn runs is named as carried at the next turn's start, and not before.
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
      taskReads.flatMap((input) => (input[word] === undefined ? [] : [input[word]]));
    const asks = () =>
      taskReads.filter((input) => input.forget === undefined && input.carried === undefined);
    await reminder.armResumeReminder();
    await fireLast(timers);
    if (fails) answer.reject(new Error("the session began to dispose"));
    else answer.resolve();
    await drained();
    expect(named("forget"), label).toEqual([]);
    // One timer at the reminder's interval of each outcome: the late failure's, or the post-send
    // timer's for a card that started no turn.
    expect(
      timers.map((timer) => timer.delayMs),
      label
    ).toEqual([
      DEFAULT_STALL_LIMITS.resumeMs,
      DEFAULT_STALL_LIMITS.reminderMs,
      ...(fails ? [DEFAULT_STALL_LIMITS.reminderMs] : []),
    ]);
    if (fails) {
      // The rejected card has no turn and none comes: the failure's timer reads the task again.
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

// A pending delivery's card the host took but no turn started with, whether the host stored it or
// dropped it, keeps the daemon's hold: the timer the send armed names nothing back, and asks again
// at the reminder's interval while idle, keeping the card, so a turn that takes it later still
// names it as carried. The control: where a turn started, that timer is stale and asks nothing.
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
    expect(
      taskReads.flatMap((input) => (input.forget === undefined ? [] : [input.forget])),
      label
    ).toEqual([]);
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
      expect(
        taskReads.flatMap((input) => (input.carried === undefined ? [] : [input.carried])),
        label
      ).toEqual(seen ? ["outbox:42"] : []);
    }
  }
});

// One send has one retry decision, which Oh My Pi's late rejection and the post-send timer share:
// whichever comes first asks again, and the other does nothing, so one send never starts two retry
// chains. In both orders exactly one timer at the reminder's interval is added after the send's
// own post-send timer, nothing is named back to the daemon, and that one live retry reads the task
// again.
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
    const forgets = () => taskReads.filter((input) => input.forget !== undefined);
    const asks = () =>
      taskReads.filter((input) => input.forget === undefined && input.carried === undefined);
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

// A card with no delivery id — the owed reminder, a resume or owner-step task the daemon answered
// with no id — that a host able to keep a card with no turn (`retainsCards`, Oh My Pi) took arms
// the post-send timer too: where no turn started with it by the reminder's interval, the plugin
// asks again, with no wake reported. The controls: a turn that started makes the timer stale, and
// a host that starts a turn on every line it takes arms no post-send timer for such a card.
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

// A worker that owes its phase and stands in a declared wait is reminded of nothing, and its
// timer is armed for the wait's wake (`wakeAt` of the daemon's owed answer): the daemon ends the
// wait then with a prompt of its own, and where that prompt is lost the timer asks again. Both its
// due timer and its settle arm it, and report the wake.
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

// Oh My Pi can be preparing a turn (`ctx.isIdle()` false, or a queued message) while a due timer
// fires: a task read then would send the task a second time into the turn the host is starting.
// The timer reads nothing and asks again later. The control: with no turn pending it reads and
// sends the task.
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

// The delivery a turn carried is the runner's to hand the host's turn-outcome reporter, taken
// once (`turnCarried`): set by the card's text starting in a running turn, and by the next turn's
// start for a card seen while no turn ran; kept through a later turn start with no settle between,
// as Oh My Pi's retry or fallback run starts again within the turn; cleared once taken, and by a
// session change. The sender is handed the delivery id the text is, which the Claude Code host
// names on its inbox line.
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
