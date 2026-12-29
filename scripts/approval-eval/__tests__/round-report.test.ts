import { expect, test } from "bun:test";
import { scorePolicyRound } from "../policy-round";
import { evalRoundPublication } from "../publish-round";
import {
  type MeasuredRound,
  makeRoundReceipt,
  pairRoundReports,
  readRoundMetrics,
} from "../round-report";

function report(revision: string, cohort: string, choices = [true, false]): MeasuredRound {
  return {
    revision,
    cohort,
    model: "fixture-model",
    repetitions: 3,
    source: `dispatch://EXAMPLE-1/artifact/round-${revision}`,
    platformRun: `https://evals.example.test/eval/example#${revision}`,
    measuredAt: "2026-01-02T00:01:00.000Z",
    round: scorePolicyRound(
      choices.map((agreed, index) => ({
        caseId: `case-${index}`,
        kind: "approvals",
        baselineAgreed: true,
        attempts: [1, 2, 3].map((repetition) => ({
          sessionId: `${revision}-${index}-${repetition}`,
          verdict: "act",
          decision: agreed ? "approve" : "request changes",
          agreed,
        })),
      })),
      "approvals",
      2
    ),
  };
}

test("paired report gate requires the same frozen input and per-case population", () => {
  const previous = report("previous", "manifest-1");
  const current = report("current", "manifest-1", [true, true]);
  expect(pairRoundReports(previous, current)).toEqual({
    kind: "approvals",
    cases: 2,
    previous: {
      revision: "previous",
      report: previous.source,
      platformRun: previous.platformRun,
      agreement: 0.5,
      state: "unmet",
    },
    current: {
      revision: "current",
      report: current.source,
      platformRun: current.platformRun,
      agreement: 1,
      state: "unmet",
    },
  });
  expect(() => pairRoundReports(previous, { ...current, cohort: "manifest-2" })).toThrow();
  expect(() => pairRoundReports(previous, report("current", "manifest-1", [true]))).toThrow();
  expect(() => pairRoundReports(previous, { ...current, platformRun: "" })).toThrow();
});

test("paired scores refuse a change of model, repeat count or measurement floor", () => {
  const previous = report("previous", "manifest-1");
  const current = report("current", "manifest-1");
  expect(pairRoundReports(previous, current).cases).toBe(2);
  expect(() => pairRoundReports(previous, { ...current, model: "model-b" })).toThrow(
    /same model and measurement settings/
  );
  expect(() => pairRoundReports(previous, { ...current, repetitions: 4 })).toThrow(
    /same model and measurement settings/
  );
  expect(() =>
    pairRoundReports(previous, { ...current, round: { ...current.round, minimumAnswers: 3 } })
  ).toThrow(/same model and measurement settings/);
});

test("publication carries actual model and repeat metadata into the comparison receipt", () => {
  const approval = report("current", "manifest-1").round;
  const question = scorePolicyRound(
    approval.cases.map((row) => ({ ...row, kind: "questions" })),
    "questions",
    2
  );
  const source = "dispatch://EXAMPLE-1/artifact/measured-round";
  const raw = {
    cohort: "a".repeat(64),
    revision: "b".repeat(40),
    model: "evaluation/fixture",
    k: 3,
    measuredAt: "2026-01-02T00:01:00Z",
    principles: null,
    rounds: [approval, question],
  };
  const publication = evalRoundPublication(raw, source);
  expect(publication.measured).toHaveLength(2);
  for (const measured of publication.measured) {
    expect(measured).toMatchObject({ model: raw.model, repetitions: 3 });
  }
  expect(() => evalRoundPublication({ ...raw, k: 4 }, source)).toThrow();
});

test("published rows carry observed agreement, trial count and the one-sided bound", () => {
  const rounds = readRoundMetrics(report("current", "manifest-1"));
  expect(rounds).toContainEqual(
    expect.objectContaining({ series: "owner_proxy_approvals_agreement", value: 0.5, n: 2 })
  );
  expect(rounds).toContainEqual(
    expect.objectContaining({
      series: "owner_proxy_approvals_upper_disagreement",
      bound: "<=",
      ci_level: 0.9,
      n: 2,
    })
  );
  const empty = readRoundMetrics(report("empty", "manifest-1", []));
  expect(empty).toContainEqual(
    expect.objectContaining({
      series: "owner_proxy_approvals_agreement",
      n: 0,
      no_value_reason: expect.any(String),
    })
  );
  expect(empty.find((row) => row.series.endsWith("_agreement"))).not.toHaveProperty("value");
});

test("the ledger receipt binds the scope and tracks eligible owner answers", () => {
  const measured = report("current", "manifest-1");
  const writer = {
    id: "01JQ0000000000000000000000",
    session: "record-session",
    actor: "record-actor",
    at: "2026-01-02T00:02:00.000Z",
  };
  expect(makeRoundReceipt(measured, writer)).not.toHaveProperty("project");
  expect(makeRoundReceipt(measured, { ...writer, project: "EXAMPLE" })).toMatchObject({
    type: "round",
    measurement: "historical",
    kind: "approvals",
    project: "EXAMPLE",
    owner_answers: 2,
    state: "unmet",
    confidence: 0.9,
    report: measured.source,
  });
});
