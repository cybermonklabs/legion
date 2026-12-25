import { expect, test } from "bun:test";
import type { LegionOwed } from "@legion/contracts/legion-api";
import type { PublishInput } from "@legion/envoy-client/transport";
import type { ClaimCapability } from "./legion-phase-ops";
import { createWaitNews } from "./wait-news";
import { createWorkerTurnEnd, type EnvoyPublish } from "./worker-turn-end";

const claim: ClaimCapability = {
  claimToken: "legion-repo-repo-27-implementer",
  sessionID: "ses_implementer",
  secret: "secret",
  generation: 1,
  issue: "REPO-27",
  tree: "REPO-26",
  role: "implementer",
};
const waiting: NonNullable<LegionOwed["wait"]> = {
  id: "wait-27",
  issue: "REPO-27",
  generation: 1,
  task: "default",
  kind: "step",
  position: 1,
  attempt: 1,
  claim: "legion-repo-repo-27-implementer",
  waitingOn: "CI",
  declaredAt: "2026-11-01T12:00:00.000Z",
  wakeAt: "2026-11-01T13:00:00.000Z",
  takenEntry: 1,
};
const owed: LegionOwed = {
  owes: true,
  work: "the implementation of REPO-27",
  architect: "legion-repo-repo-27-architect",
};

function worker(publish: EnvoyPublish = async () => ({})) {
  let answer = owed;
  let response = 0;
  const notices: PublishInput[] = [];
  const log = { debug: () => {}, warn: () => {} };
  const turnEnd = createWorkerTurnEnd({
    readOwed: async () => answer,
    waitNews: createWaitNews({
      claim: () => claim,
      reportNews: async () => ({ ended: true }),
      save: () => {},
      log,
    }),
    publisher: async () => async (input) => {
      notices.push(input);
      return publish(input);
    },
    project: "repo",
    log,
  });
  return {
    notices,
    turnEnd,
    answer: (next: LegionOwed) => {
      answer = next;
    },
    ends: (text = "Still working.", responseId = `response-${++response}`) =>
      turnEnd.settle(claim, text, { current: () => true, responseId }),
  };
}

test("replaying a completed response neither prompts again nor notifies the architect early", async () => {
  const session = worker();
  expect(await session.ends("Still working.", "first")).toEqual(expect.stringMatching(/\S/));
  expect(await session.ends("Still working.", "first")).toBeUndefined();
  expect(session.notices).toEqual([]);
  expect(await session.ends("Still working.", "second")).toBeUndefined();
  expect(session.notices).toHaveLength(1);
});

test("a replacement task with the same description starts a fresh turn-end sequence", async () => {
  const session = worker();
  session.turnEnd.newWork(claim);
  expect(await session.ends()).toEqual(expect.stringMatching(/\S/));
  expect(await session.ends()).toBeUndefined();
  expect(session.notices).toEqual([
    expect.objectContaining({
      topic: "notifications.role.legion-repo-repo-27-architect",
      sourceSessionID: "ses_implementer",
      message: expect.stringMatching(/\S/),
    }),
  ]);
  expect(JSON.parse(session.notices[0]?.payload ?? "null")).toEqual({
    issue: "REPO-27",
    role: "implementer",
    work: "the implementation of REPO-27",
    lastMessage: "Still working.",
  });
  expect(await session.ends()).toBeUndefined();
  expect(session.notices).toHaveLength(1);
  session.turnEnd.newWork(claim);
  expect(await session.ends()).toEqual(expect.stringMatching(/\S/));
  expect(session.notices).toHaveLength(1);
});

test("a retrospective keeps its turn count across issue closure", async () => {
  const before = "retrospective beside the merge for REPO-27";
  const after = "retrospective after closure for REPO-27";
  const session = worker();
  session.turnEnd.newWork(claim);
  session.answer({ ...owed, work: before });
  expect(await session.ends()).toEqual(expect.stringMatching(/\S/));
  expect(session.notices).toEqual([]);

  session.answer({ ...owed, work: after });
  expect(await session.ends()).toBeUndefined();
  expect(session.notices).toHaveLength(1);
  expect(JSON.parse(session.notices[0]?.payload ?? "null")).toMatchObject({ work: after });

  expect(await session.ends()).toBeUndefined();
  expect(session.notices).toHaveLength(1);
});

for (const [label, observation] of [
  ["its report", { owes: false, work: "" }],
  ["its wait", { ...owed, wait: waiting }],
] as const) {
  test(`another completion may prompt after the daemon observed ${label}`, async () => {
    const session = worker();
    expect(await session.ends()).toEqual(expect.stringMatching(/\S/));
    session.answer(observation);
    expect(await session.ends()).toBeUndefined();
    session.answer(owed);
    expect(await session.ends()).toEqual(expect.stringMatching(/\S/));
    expect(session.notices).toEqual([]);
  });
}

test("a tool call written as text gets a different prompt from an ordinary reply", async () => {
  const ordinary = await worker().ends("I pushed the change.");
  const prompt = await worker().ends(
    '<invoke name="legion"><parameter name="op">handoff_complete</parameter></invoke>'
  );
  expect(ordinary).toEqual(expect.stringMatching(/\S/));
  expect(prompt).toEqual(expect.stringMatching(/\S/));
  expect(prompt).not.toBe(ordinary);
});

test("an unanswered architect notice keeps its identity until Envoy accepts it", async () => {
  const received = new Map<string, PublishInput>();
  let attempts = 0;
  const session = worker(async (input) => {
    attempts += 1;
    const key = input.idempotencyKey;
    if (key === undefined) throw new Error("the notice needs a delivery key");
    if (!received.has(key)) received.set(key, input);
    if (attempts === 1) throw new Error("the Envoy reply was lost after recording the notice");
    return {};
  });

  expect(await session.ends("First unreported reply.")).toEqual(expect.stringMatching(/\S/));
  expect(await session.ends("Second unreported reply.")).toBeUndefined();
  expect(attempts).toBe(1);
  expect(received.size).toBe(1);
  expect(await session.ends("Another observed end.")).toBeUndefined();
  expect(attempts).toBe(2);
  expect(received.size).toBe(1);
  expect(session.notices[1]).toEqual(session.notices[0]);
  expect(JSON.parse(session.notices[1]?.payload ?? "null")).toMatchObject({
    lastMessage: "Second unreported reply.",
  });
  expect(await session.ends("A still later observed end.")).toBeUndefined();
  expect(attempts).toBe(2);
});
