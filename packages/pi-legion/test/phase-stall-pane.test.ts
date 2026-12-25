import { expect, test } from "bun:test";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import { ACTIVITY_ROUTE } from "./activity-wakes";
import {
  expectOwedAnswers,
  OWED_ROUTE,
  OWES_NOTHING,
  STALL_WORK,
  TASK_ROUTE,
  TURN_OUTCOME_ROUTE,
} from "./phase-stall-pane";

const OWED = { owes: true, work: STALL_WORK };

function modelRequest(): Request {
  return { path: "/anthropic/v1/messages", body: {} };
}

function daemonRequest(path: string): Request {
  return { path, body: {} };
}

function continuationScene(continuationReads: boolean) {
  const first = modelRequest();
  const continuation = modelRequest();
  const requests = [
    first,
    daemonRequest(OWED_ROUTE),
    daemonRequest(ACTIVITY_ROUTE),
    daemonRequest(TURN_OUTCOME_ROUTE),
    continuation,
    ...(continuationReads ? [daemonRequest(OWED_ROUTE)] : []),
    daemonRequest(ACTIVITY_ROUTE),
    daemonRequest(TURN_OUTCOME_ROUTE),
    daemonRequest(OWED_ROUTE),
    daemonRequest(TASK_ROUTE),
    daemonRequest(ACTIVITY_ROUTE),
  ];
  return {
    pane: { requests, turns: () => [first, continuation] },
    answers: continuationReads ? [OWED, OWES_NOTHING, OWES_NOTHING] : [OWED, OWES_NOTHING],
    expected: { 1: { turnEnd: [OWED] }, 2: { turnEnd: [], timer: OWES_NOTHING } },
  };
}

test("a continuation's turn end that reads the owed route fails the check, though its timer's read owes nothing", () => {
  const { pane, answers, expected } = continuationScene(true);
  expect(() => expectOwedAnswers(pane, answers, expected)).toThrow(
    `after 2 model requests, before its turn-end report: ${JSON.stringify([OWES_NOTHING])}`
  );
});

test("a continuation's turn end that reads nothing, and its timer's read that owes nothing, pass the check", () => {
  const { pane, answers, expected } = continuationScene(false);
  expect(() => expectOwedAnswers(pane, answers, expected)).not.toThrow();
});

test("an activity report that comes before a turn end's owed read leaves that read the turn end's", () => {
  const turn = modelRequest();
  const pane = {
    requests: [
      turn,
      daemonRequest(ACTIVITY_ROUTE),
      daemonRequest(OWED_ROUTE),
      daemonRequest(ACTIVITY_ROUTE),
      daemonRequest(TURN_OUTCOME_ROUTE),
      daemonRequest(OWED_ROUTE),
      daemonRequest(TASK_ROUTE),
      daemonRequest(ACTIVITY_ROUTE),
    ],
    turns: () => [turn],
  };
  expect(() =>
    expectOwedAnswers(pane, [OWES_NOTHING, OWES_NOTHING], { 1: { turnEnd: [OWES_NOTHING] } })
  ).not.toThrow();
});
