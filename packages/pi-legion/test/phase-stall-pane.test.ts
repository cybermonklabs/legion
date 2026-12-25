import { expect, test } from "bun:test";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import { ACTIVITY_ROUTE } from "./activity-wakes";
import {
  expectOwedAnswers,
  expectOwedGap,
  OWED_ROUTE,
  OWES_NOTHING,
  REGISTER_ROUTE,
  STALL_WORK,
  TASK_ROUTE,
  TURN_OUTCOME_ROUTE,
} from "./phase-stall-pane";

const OWED = { owes: true, work: STALL_WORK };

function modelRequest(): Request {
  return { path: "/anthropic/v1/messages", body: {} };
}

function daemonRequests(...paths: string[]): Request[] {
  return paths.map((path) => ({ path, body: {} }));
}

function continuationScene(planted?: "continuation-read" | "gap-1-timer-read") {
  const first = modelRequest();
  const continuation = modelRequest();
  const requests = [
    first,
    ...daemonRequests(OWED_ROUTE, ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE),
    ...(planted === "gap-1-timer-read" ? daemonRequests(OWED_ROUTE, TASK_ROUTE) : []),
    continuation,
    ...(planted === "continuation-read" ? daemonRequests(OWED_ROUTE) : []),
    ...daemonRequests(ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE, OWED_ROUTE, TASK_ROUTE, ACTIVITY_ROUTE),
  ];
  return {
    pane: { requests, turns: () => [first, continuation] },
    answers: planted === undefined ? [OWED, OWES_NOTHING] : [OWED, OWES_NOTHING, OWES_NOTHING],
    expected: {
      1: { turnEnd: [OWED], timerReads: "none" },
      2: { turnEnd: [], firstTimerRead: OWES_NOTHING },
    } as const,
  };
}

test("a continuation's turn end that reads the owed route fails the check, though its timer's read owes nothing", () => {
  const { pane, answers, expected } = continuationScene("continuation-read");
  expect(() => expectOwedAnswers(pane, answers, expected)).toThrow(
    `after 2 model requests, before its turn-end report: ${JSON.stringify([OWES_NOTHING])}`
  );
});

test("a timer read in the gap of a turn end that arms no timer fails the check, though it owes nothing", () => {
  const { pane, answers, expected } = continuationScene("gap-1-timer-read");
  expect(() => expectOwedAnswers(pane, answers, expected)).toThrow(
    `after 1 model requests, before its turn-end report: ${JSON.stringify([OWED])}; after it: ${JSON.stringify([OWES_NOTHING])}`
  );
});

test("a continuation's turn end that reads nothing, and its timer's read that owes nothing, pass the check", () => {
  const { pane, answers, expected } = continuationScene();
  expect(() => expectOwedAnswers(pane, answers, expected)).not.toThrow();
});

test("an activity report that comes before a turn end's owed read leaves that read the turn end's", () => {
  const turn = modelRequest();
  const pane = {
    requests: [
      turn,
      ...daemonRequests(
        ACTIVITY_ROUTE,
        OWED_ROUTE,
        ACTIVITY_ROUTE,
        TURN_OUTCOME_ROUTE,
        OWED_ROUTE,
        TASK_ROUTE,
        ACTIVITY_ROUTE
      ),
    ],
    turns: () => [turn],
  };
  expect(() =>
    expectOwedAnswers(pane, [OWES_NOTHING, OWES_NOTHING], { 1: { turnEnd: [OWES_NOTHING] } })
  ).not.toThrow();
});

test("a turn end that reads the owed route twice fails the check, though its second read owes nothing", () => {
  const turn = modelRequest();
  const pane = {
    requests: [turn, ...daemonRequests(OWED_ROUTE, OWED_ROUTE, ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE)],
    turns: () => [turn],
  };
  expect(() =>
    expectOwedAnswers(pane, [OWES_NOTHING, OWES_NOTHING], { 1: { turnEnd: [OWES_NOTHING] } })
  ).toThrow(
    `after 1 model requests, before its turn-end report: ${JSON.stringify([OWES_NOTHING, OWES_NOTHING])}`
  );
});

function freshSessionScene(firstTimerReadGap: 1 | 2) {
  const turns = [modelRequest(), modelRequest(), modelRequest()];
  const timerRead = (gap: number) =>
    gap === firstTimerReadGap ? daemonRequests(OWED_ROUTE, TASK_ROUTE) : [];
  const requests = [
    ...daemonRequests(OWED_ROUTE, TASK_ROUTE),
    turns[0],
    ...daemonRequests(ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE),
    ...timerRead(1),
    turns[1],
    ...timerRead(2),
    turns[2],
    ...daemonRequests(OWED_ROUTE, ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE),
  ];
  return {
    pane: { requests, turns: () => turns },
    answers: [OWED, OWED, OWES_NOTHING],
    expected: {
      0: { firstTimerRead: OWED },
      1: { turnEnd: [], firstTimerRead: OWED },
      3: { turnEnd: [OWES_NOTHING] },
    },
  };
}

test("a timer's required first read that comes in another gap fails the check", () => {
  const { pane, answers, expected } = freshSessionScene(2);
  expect(() => expectOwedAnswers(pane, answers, expected)).toThrow(
    `after 2 model requests, with no turn end named: ${JSON.stringify([OWED])}`
  );
});

test("a timer's required first read in its own gap passes the check", () => {
  const { pane, answers, expected } = freshSessionScene(1);
  expect(() => expectOwedAnswers(pane, answers, expected)).not.toThrow();
});

function updateRoundScene(timerRead?: "before-registration" | "after-registration") {
  const turns = Array.from({ length: 5 }, modelRequest);
  const [first, second, third, fourth, fifth] = turns;
  const requests = [
    first,
    second,
    ...daemonRequests(OWED_ROUTE, ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE),
    third,
    fourth,
    ...daemonRequests(ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE),
    ...(timerRead === "before-registration" ? daemonRequests(OWED_ROUTE, TASK_ROUTE) : []),
    ...daemonRequests(REGISTER_ROUTE),
    ...(timerRead === "after-registration" ? daemonRequests(OWED_ROUTE, TASK_ROUTE) : []),
    fifth,
    ...daemonRequests(OWED_ROUTE, ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE),
  ];
  return {
    pane: { requests, turns: () => turns },
    answers: Array.from({ length: timerRead === undefined ? 2 : 3 }, () => OWES_NOTHING),
    expected: {
      2: { turnEnd: [OWES_NOTHING] },
      4: { turnEnd: [], timerReads: "after-registration" },
      5: { turnEnd: [OWES_NOTHING] },
    } as const,
  };
}

test("a read in the gap of a turn end awaiting its update, before the replacement process registers, fails the check", () => {
  const { pane, answers, expected } = updateRoundScene("before-registration");
  expect(() => expectOwedAnswers(pane, answers, expected)).toThrow(
    `after 4 model requests, before its turn-end report: []; after it: ${JSON.stringify([OWES_NOTHING])}, 1 of them before the gap's registration`
  );
});

test("a read that owes nothing after the replacement process registers passes the check", () => {
  const { pane, answers, expected } = updateRoundScene("after-registration");
  expect(() => expectOwedAnswers(pane, answers, expected)).not.toThrow();
});

function fifthTurnScene(afterReport: readonly string[]) {
  const turns = Array.from({ length: 5 }, modelRequest);
  const reads = afterReport.filter((path) => path === OWED_ROUTE).length;
  return {
    pane: {
      requests: [
        ...turns,
        ...daemonRequests(OWED_ROUTE, ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE, ...afterReport),
      ],
      turns: () => turns,
    },
    answers: Array.from({ length: 1 + reads }, () => OWES_NOTHING),
  };
}

test("timer reads after the fifth turn end's report, the last cut short by the exit, pass the gap check", () => {
  const { pane, answers } = fifthTurnScene([
    OWED_ROUTE,
    TASK_ROUTE,
    ACTIVITY_ROUTE,
    OWED_ROUTE,
    TASK_ROUTE,
    OWED_ROUTE,
  ]);
  expect(() => expectOwedGap(pane, answers, 5, { turnEnd: [OWES_NOTHING] })).not.toThrow();
});

test.each([
  ["a grant", [OWED_ROUTE, TASK_ROUTE, "/legion/v1/grants"]],
  ["a wait-news report", ["/legion/v1/claims/wait-news", OWED_ROUTE, TASK_ROUTE]],
  ["a task read with no owed read before it", [TASK_ROUTE]],
])("%s after the fifth turn end's report fails the gap check", (_, afterReport) => {
  const { pane, answers } = fifthTurnScene(afterReport);
  expect(() => expectOwedGap(pane, answers, 5, { turnEnd: [OWES_NOTHING] })).toThrow(
    `the daemon routes after its turn-end report, but activity and turn outcomes: ${JSON.stringify(afterReport)}`
  );
});
