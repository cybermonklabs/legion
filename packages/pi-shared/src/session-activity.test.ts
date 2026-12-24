import { afterEach, expect, setSystemTime, test } from "bun:test";
import { createPhaseReminder } from "./phase-reminder";
import {
  ASYNC_JOB_KIND,
  asyncJobKinds,
  type RunningAsyncJobs,
  type SessionActivityPhase,
  SUBAGENT_KIND,
  sameSessionActivity,
  sessionActivity,
  sessionActivityRequest,
} from "./session-activity";
import { DEFAULT_STALL_LIMITS } from "./stall-limits";

afterEach(() => {
  setSystemTime();
}, 210_000);

const implementer = {
  sessionID: "ses_implementer",
  claimToken: "legion-legion-legion-208-implementer",
  generation: 5,
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  secret: "secret",
} as const;

const AT = new Date("2026-11-01T12:00:00.000Z");

function snapshot(...types: readonly string[]): RunningAsyncJobs {
  return { running: types.map((type) => ({ type })) };
}

test("the report names the background work running, and none once it has ended", () => {
  const noWake = { nextReminderAt: null };

  const running = sessionActivity(asyncJobKinds(snapshot("bash", "task", "bash")), noWake, AT);
  const ended = sessionActivity(asyncJobKinds(snapshot()), noWake, AT);

  expect(running).toEqual({
    at: "2026-11-01T12:00:00.000Z",
    backgroundWork: { running: true, kinds: [ASYNC_JOB_KIND, SUBAGENT_KIND] },
    phase: noWake,
  });
  expect(ended).toEqual({
    at: "2026-11-01T12:00:00.000Z",
    backgroundWork: { running: false, kinds: [] },
    phase: noWake,
  });
  expect(sameSessionActivity(running, ended)).toBeFalse();
  expect(asyncJobKinds(undefined)).toEqual([]);
  expect(asyncJobKinds(null)).toEqual([]);
});

test("a job that has ended reports its kind until its result has reached the conversation", () => {
  const owed: RunningAsyncJobs = {
    running: [],
    recent: [
      { id: "bg_1", type: "bash" },
      { id: "DeepWorker-2", type: "task" },
    ],
    delivery: { pendingJobIds: ["DeepWorker-2", "bg_1", "evicted_3"] },
  };
  expect(asyncJobKinds(owed)).toEqual([SUBAGENT_KIND, ASYNC_JOB_KIND, ASYNC_JOB_KIND]);
  expect(
    asyncJobKinds({
      running: [{ id: "bg_1", type: "bash" }],
      delivery: { pendingJobIds: ["bg_1"] },
    })
  ).toEqual([ASYNC_JOB_KIND]);
  expect(
    asyncJobKinds({ running: [], recent: owed.recent, delivery: { pendingJobIds: [] } })
  ).toEqual([]);
});

test("two readings of the same work are the same report, whenever they were read", () => {
  const phase = { nextReminderAt: "2026-11-01T12:05:00.000Z" };
  const one = sessionActivity([ASYNC_JOB_KIND], phase, AT);
  const later = sessionActivity([ASYNC_JOB_KIND], phase, new Date(AT.getTime() + 60_000));

  expect(one.at).not.toBe(later.at);
  expect(sameSessionActivity(one, later)).toBeTrue();
  expect(
    sameSessionActivity(one, sessionActivity([SUBAGENT_KIND], phase, AT)),
    "another kind of work is another report"
  ).toBeFalse();
  expect(
    sameSessionActivity(one, sessionActivity([ASYNC_JOB_KIND], { nextReminderAt: null }, AT)),
    "a phase with no armed reminder is another report"
  ).toBeFalse();
});

function reminderRig() {
  const timers: { readonly delayMs: number }[] = [];
  const reminder = createPhaseReminder({
    sendReminder: () => {},
    armTimer: (_callback, delayMs) => {
      timers.push({ delayMs });
    },
    saveEntry: () => {},
    claim: () => implementer,
    readOwed: async () => ({ owes: true, work: "the implementing phase of LEGION-208" }),
    readTask: async () => ({ task: "" }),
    reportNews: async () => {
      throw new Error("this case declares no wait");
    },
    publisher: async () => undefined,
    project: "legion",
    limits: DEFAULT_STALL_LIMITS,
    log: { debug: () => {}, warn: () => {}, error: () => {} },
    wakeChanged: () => {},
  });
  return { reminder, timers };
}

test("the reported wake is the armed reminder's", async () => {
  const { reminder, timers } = reminderRig();
  expect(reminder.phaseWake(), "no timer is armed before the first settle").toEqual({
    nextReminderAt: null,
  });

  await reminder.settle({ kind: "settle", lastAssistantText: "Pushed the branch." });
  expect(reminder.phaseWake().nextReminderAt).toBeNull();

  const settledAt = Date.now();
  setSystemTime(new Date(settledAt));
  let armed: SessionActivityPhase;
  try {
    await reminder.settle({ kind: "settle", lastAssistantText: "Still pushing." });
    armed = reminder.phaseWake();
  } finally {
    setSystemTime();
  }

  expect(timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.reminderMs]);
  expect(armed).toEqual({
    nextReminderAt: new Date(settledAt + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
  });

  reminder.turnStarted();
  expect(reminder.phaseWake()).toEqual({ nextReminderAt: null });
});

test("the request carries the registered claim's identity and activity", () => {
  const report = sessionActivity([], { nextReminderAt: null }, AT);

  expect(sessionActivityRequest({ claim: implementer, report })).toEqual({
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: "ses_implementer",
    secret: "secret",
    activity: report,
  });
});

test("an agent-named worker's activity request uses its registered claim token", () => {
  const report = sessionActivity([], { nextReminderAt: null }, AT);
  const claim = { ...implementer, claimToken: "legion-legion-legion-208-implementer-2" };

  expect(sessionActivityRequest({ claim, report })).toEqual({
    claimToken: "legion-legion-legion-208-implementer-2",
    sessionId: "ses_implementer",
    secret: "secret",
    activity: report,
  });
});
