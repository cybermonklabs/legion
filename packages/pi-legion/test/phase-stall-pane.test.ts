import { expect, test } from "bun:test";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import { ACTIVITY_ROUTE, wakeReportsAfter } from "./activity-wakes";
import {
  ASKS_ROUTE,
  askReadKinds,
  daemonRoutes,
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

const MODEL_ROUTE = "/anthropic/v1/messages";

function sentInOrder(paths: readonly string[], launch = 0): Request[] {
  const process = `00000000-0000-4000-8000-${String(launch).padStart(12, "0")}`;
  return paths.map((path, index) => ({
    path,
    body: {},
    sendOrder: { launch, process, call: index + 1 },
  }));
}

function paneOf(requests: readonly Request[]) {
  return {
    requests: [...requests],
    turns: () => requests.filter((request) => request.path === MODEL_ROUTE),
  };
}

function report(request: Request, nextReminderAt: string | null): Request {
  return {
    ...request,
    body: {
      claimToken: "claim",
      sessionId: "session",
      secret: "secret",
      activity: {
        at: "2026-12-25T00:00:00.000Z",
        backgroundWork: { running: false, kinds: [] },
        phase: { nextReminderAt },
      },
    },
  };
}

function continuationScene(planted?: "continuation-read" | "gap-1-timer-read") {
  const requests = sentInOrder([
    MODEL_ROUTE,
    OWED_ROUTE,
    ACTIVITY_ROUTE,
    TURN_OUTCOME_ROUTE,
    ...(planted === "gap-1-timer-read" ? [OWED_ROUTE, TASK_ROUTE] : []),
    MODEL_ROUTE,
    ...(planted === "continuation-read" ? [OWED_ROUTE] : []),
    ACTIVITY_ROUTE,
    TURN_OUTCOME_ROUTE,
    OWED_ROUTE,
    TASK_ROUTE,
    ACTIVITY_ROUTE,
  ]);
  return {
    pane: paneOf(requests),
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
  const pane = paneOf(
    sentInOrder([
      MODEL_ROUTE,
      ACTIVITY_ROUTE,
      OWED_ROUTE,
      ACTIVITY_ROUTE,
      TURN_OUTCOME_ROUTE,
      OWED_ROUTE,
      TASK_ROUTE,
      ACTIVITY_ROUTE,
    ])
  );
  expect(() =>
    expectOwedAnswers(pane, [OWES_NOTHING, OWES_NOTHING], { 1: { turnEnd: [OWES_NOTHING] } })
  ).not.toThrow();
});

test("a turn end that reads the owed route twice fails the check, though its second read owes nothing", () => {
  const pane = paneOf(
    sentInOrder([MODEL_ROUTE, OWED_ROUTE, OWED_ROUTE, ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE])
  );
  expect(() =>
    expectOwedAnswers(pane, [OWES_NOTHING, OWES_NOTHING], { 1: { turnEnd: [OWES_NOTHING] } })
  ).toThrow(
    `after 1 model requests, before its turn-end report: ${JSON.stringify([OWES_NOTHING, OWES_NOTHING])}`
  );
});

function freshSessionScene(firstTimerReadGap: 1 | 2) {
  const timerRead = (gap: number) => (gap === firstTimerReadGap ? [OWED_ROUTE, TASK_ROUTE] : []);
  const requests = sentInOrder([
    OWED_ROUTE,
    TASK_ROUTE,
    MODEL_ROUTE,
    ACTIVITY_ROUTE,
    TURN_OUTCOME_ROUTE,
    ...timerRead(1),
    MODEL_ROUTE,
    ...timerRead(2),
    MODEL_ROUTE,
    OWED_ROUTE,
    ACTIVITY_ROUTE,
    TURN_OUTCOME_ROUTE,
  ]);
  return {
    pane: paneOf(requests),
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
  const requests = [
    ...sentInOrder([
      MODEL_ROUTE,
      MODEL_ROUTE,
      OWED_ROUTE,
      ACTIVITY_ROUTE,
      TURN_OUTCOME_ROUTE,
      MODEL_ROUTE,
      MODEL_ROUTE,
      ACTIVITY_ROUTE,
      TURN_OUTCOME_ROUTE,
      ...(timerRead === "before-registration" ? [OWED_ROUTE, TASK_ROUTE] : []),
    ]),
    ...sentInOrder(
      [
        REGISTER_ROUTE,
        ...(timerRead === "after-registration" ? [OWED_ROUTE, TASK_ROUTE] : []),
        MODEL_ROUTE,
        OWED_ROUTE,
        ACTIVITY_ROUTE,
        TURN_OUTCOME_ROUTE,
      ],
      1
    ),
  ];
  return {
    pane: paneOf(requests),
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
  const reads = afterReport.filter((path) => path === OWED_ROUTE).length;
  return {
    pane: paneOf(
      sentInOrder([
        ...Array.from({ length: 5 }, () => MODEL_ROUTE),
        OWED_ROUTE,
        ACTIVITY_ROUTE,
        TURN_OUTCOME_ROUTE,
        ...afterReport,
      ])
    ),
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

test("a timer's owed read sent before the next model request stays in its gap, with its own answer, when the stand-in records it after that request and the next turn end's read", () => {
  const [first, turnEnd, reported, outcome, timer, second, nextTurnEnd, nextReport, nextOutcome] =
    sentInOrder([
      MODEL_ROUTE,
      OWED_ROUTE,
      ACTIVITY_ROUTE,
      TURN_OUTCOME_ROUTE,
      OWED_ROUTE,
      MODEL_ROUTE,
      OWED_ROUTE,
      ACTIVITY_ROUTE,
      TURN_OUTCOME_ROUTE,
    ]);
  const pane = paneOf([
    first,
    turnEnd,
    reported,
    outcome,
    second,
    nextTurnEnd,
    timer,
    nextReport,
    nextOutcome,
  ]);
  const answersInRecordOrder = [OWED, OWES_NOTHING, OWED];
  expect(() =>
    expectOwedAnswers(pane, answersInRecordOrder, {
      1: { turnEnd: [OWED], firstTimerRead: OWED },
      2: { turnEnd: [OWES_NOTHING] },
    })
  ).not.toThrow();
});

test("a relaunched Oh My Pi's requests come after the first launch's, whatever their call numbers", () => {
  const [first, turnEnd, reported, outcome, lateRead] = sentInOrder([
    MODEL_ROUTE,
    OWED_ROUTE,
    ACTIVITY_ROUTE,
    TURN_OUTCOME_ROUTE,
    OWED_ROUTE,
  ]);
  const [second, nextTurnEnd, nextReport, nextOutcome] = sentInOrder(
    [MODEL_ROUTE, OWED_ROUTE, ACTIVITY_ROUTE, TURN_OUTCOME_ROUTE],
    1
  );
  const pane = paneOf([
    first,
    turnEnd,
    reported,
    outcome,
    second,
    lateRead,
    nextTurnEnd,
    nextReport,
    nextOutcome,
  ]);
  expect(() =>
    expectOwedAnswers(pane, [OWES_NOTHING, OWES_NOTHING, OWES_NOTHING], {
      1: { turnEnd: [OWES_NOTHING] },
      2: { turnEnd: [OWES_NOTHING] },
    })
  ).not.toThrow();
});

test("an owed read that came with no send order is refused by its route, not placed by guess", () => {
  const [turn, turnEnd, reported] = sentInOrder([MODEL_ROUTE, OWED_ROUTE, ACTIVITY_ROUTE]);
  const pane = paneOf([turn, turnEnd, reported, { path: OWED_ROUTE, body: {} }]);
  expect(() =>
    expectOwedAnswers(pane, [OWES_NOTHING, OWES_NOTHING], { 1: { turnEnd: [OWES_NOTHING] } })
  ).toThrow(
    "the stand-in recorded /legion/v1/claims/owed with no x-standin-send-order header, so the order in which Oh My Pi sent it is not known"
  );
});

test("a model request that came with no send order is refused, as it bounds the gaps", () => {
  const [turnEnd, reported] = sentInOrder([OWED_ROUTE, ACTIVITY_ROUTE]);
  const turn: Request = { path: MODEL_ROUTE, body: {} };
  const pane = paneOf([turn, turnEnd, reported]);
  expect(() => expectOwedAnswers(pane, [OWES_NOTHING], { 1: { turnEnd: [OWES_NOTHING] } })).toThrow(
    `the stand-in recorded ${MODEL_ROUTE} with no x-standin-send-order header`
  );
});

test("two processes that sent requests under one launch are refused, as their calls do not order them", () => {
  const [turn, turnEnd] = sentInOrder([MODEL_ROUTE, OWED_ROUTE]);
  const [reported] = sentInOrder([ACTIVITY_ROUTE]).map((request) => ({
    ...request,
    sendOrder: {
      launch: 0,
      process: "00000000-0000-4000-8000-0000000000ff",
      call: 3,
    },
  }));
  expect(() =>
    expectOwedAnswers(paneOf([turn, turnEnd, reported]), [OWES_NOTHING], {
      1: { turnEnd: [OWES_NOTHING] },
    })
  ).toThrow("two Oh My Pi processes sent requests in launch 0 of the pane");
});

test("an activity report sent before a model request does not count as one after it, wherever the stand-in recorded it", () => {
  const [first, stale, second, turnEnd] = sentInOrder([
    MODEL_ROUTE,
    ACTIVITY_ROUTE,
    MODEL_ROUTE,
    ACTIVITY_ROUTE,
  ]);
  const pane = paneOf([
    first,
    second,
    report(stale, "2026-12-25T00:05:00.000Z"),
    report(turnEnd, null),
  ]);
  expect(wakeReportsAfter(pane, 2)).toEqual([null]);
  expect(wakeReportsAfter(pane, 1, 2)).toEqual([300_000]);
});

test("the daemon routes come in the order Oh My Pi sent them", () => {
  const [outcome, owed] = sentInOrder([TURN_OUTCOME_ROUTE, OWED_ROUTE]);
  expect(daemonRoutes(paneOf([owed, outcome]))).toEqual([TURN_OUTCOME_ROUTE, OWED_ROUTE]);
});

test("each open-ask read keeps its own query when the stand-in recorded the reads out of send order", () => {
  const [arming, turn, selfCheck] = sentInOrder([ASKS_ROUTE, MODEL_ROUTE, ASKS_ROUTE]);
  const pane = paneOf([turn, selfCheck, arming]);
  const queriesInRecordOrder = [
    new URLSearchParams({ author_session: "s", since: "2026-12-25T00:00:00Z" }),
    new URLSearchParams({ author_session: "s" }),
  ];
  expect(askReadKinds(pane.requests, pane.turns(), queriesInRecordOrder)).toEqual([
    "arming",
    "self-check",
  ]);
});
