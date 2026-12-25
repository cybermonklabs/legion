import { expect, test } from "bun:test";
import {
  asyncJobKinds,
  type RunningAsyncJobs,
  sameSessionActivity,
  sessionActivity,
  sessionActivityRequest,
} from "./session-activity";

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
  const phase = { nextReminderAt: null };

  const running = sessionActivity(["build", "peer-check", "build"], AT);
  const ended = sessionActivity(asyncJobKinds(snapshot()), AT);

  expect(running).toEqual({
    at: "2026-11-01T12:00:00.000Z",
    backgroundWork: { running: true, kinds: ["build", "peer-check"] },
    phase,
  });
  expect(ended).toEqual({
    at: "2026-11-01T12:00:00.000Z",
    backgroundWork: { running: false, kinds: [] },
    phase,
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
  const [command] = asyncJobKinds(snapshot("bash"));
  const [agent] = asyncJobKinds(snapshot("task"));
  expect(command).toEqual(expect.stringMatching(/\S/));
  expect(agent).toEqual(expect.stringMatching(/\S/));
  expect(agent).not.toBe(command);
  expect(asyncJobKinds(owed)).toEqual([agent, command, command]);
  expect(
    asyncJobKinds({
      running: [{ id: "bg_1", type: "bash" }],
      delivery: { pendingJobIds: ["bg_1"] },
    })
  ).toEqual([command]);
  expect(
    asyncJobKinds({ running: [], recent: owed.recent, delivery: { pendingJobIds: [] } })
  ).toEqual([]);
});

test("two readings of the same work are the same report, whenever they were read", () => {
  const one = sessionActivity(["build"], AT);
  const later = sessionActivity(["build"], new Date(AT.getTime() + 60_000));

  expect(one.at).not.toBe(later.at);
  expect(sameSessionActivity(one, later)).toBeTrue();
  expect(
    sameSessionActivity(one, sessionActivity(["peer-check"], AT)),
    "another kind of work is another report"
  ).toBeFalse();
});

const reportedWork = {
  at: "2026-11-01T12:00:00.000Z",
  backgroundWork: { running: true, kinds: ["build"] },
  phase: { nextReminderAt: null },
};

test("the request carries the registered claim's identity and activity", () => {
  expect(sessionActivityRequest({ claim: implementer, report: reportedWork })).toEqual({
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: "ses_implementer",
    secret: "secret",
    activity: reportedWork,
  });
});

test("an agent-named worker's activity request uses its registered claim token", () => {
  const claim = { ...implementer, claimToken: "legion-legion-legion-208-implementer-2" };

  expect(sessionActivityRequest({ claim, report: reportedWork })).toEqual({
    claimToken: "legion-legion-legion-208-implementer-2",
    sessionId: "ses_implementer",
    secret: "secret",
    activity: reportedWork,
  });
});
