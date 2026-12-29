import { expect, test } from "bun:test";
import { makeRoundReceipt, pairRoundReports, readRoundMetrics, type MeasuredRound } from "../round-report";
import { scorePolicyRound } from "../policy-round";

function report(revision: string, cohort: string, choices = [true, false]): MeasuredRound {
  return {
    revision,
    cohort,
    source: `dispatch://EXAMPLE-1/artifact/round-${revision}`,
    platformRun: `https://evals.example.test/eval/example#${revision}`,
    measuredAt: "2026-01-02T00:01:00.000Z",
    round: scorePolicyRound(choices.map((agreed, index) => ({
      caseId: `case-${index}`,
      kind: "approvals",
      baselineAgreed: true,
      attempts: [1, 2, 3].map((repetition) => ({
        sessionId: `${revision}-${index}-${repetition}`,
        verdict: "act",
        decision: agreed ? "approve" : "request changes",
        agreed,
      })),
    })), "approvals", 2),
  };
}

test("paired report gate requires the same frozen input and per-case population", () => {
  const previous = report("previous", "manifest-1");
  const current = report("current", "manifest-1", [true, true]);
  expect(pairRoundReports(previous, current)).toEqual({
    kind: "approvals",
    cases: 2,
    previous: { revision: "previous", report: previous.source, platformRun: previous.platformRun, agreement: 0.5, state: "unmet" },
    current: { revision: "current", report: current.source, platformRun: current.platformRun, agreement: 1, state: "unmet" },
  });
  expect(() => pairRoundReports(previous, { ...current, cohort: "manifest-2" })).toThrow();
  expect(() => pairRoundReports(previous, report("current", "manifest-1", [true]))).toThrow();
  expect(() => pairRoundReports(previous, { ...current, platformRun: "" })).toThrow();
});

test("published rows carry observed agreement, trial count and the one-sided bound", () => {
  const rounds = readRoundMetrics(report("current", "manifest-1"));
  expect(rounds).toContainEqual(expect.objectContaining({ series: "owner_proxy_approvals_agreement", value: 0.5, n: 2 }));
  expect(rounds).toContainEqual(expect.objectContaining({ series: "owner_proxy_approvals_upper_disagreement", bound: "<=", ci_level: 0.9, n: 2 }));
  const empty = readRoundMetrics(report("empty", "manifest-1", []));
  expect(empty).toContainEqual(expect.objectContaining({ series: "owner_proxy_approvals_agreement", n: 0, no_value_reason: expect.any(String) }));
  expect(empty.find((row) => row.series.endsWith("_agreement"))).not.toHaveProperty("value");
});

test("the ledger receipt binds the scope and tracks eligible owner answers", () => {
  const measured = report("current", "manifest-1");
  const writer = { id: "01JQ0000000000000000000000", session: "record-session", actor: "record-actor", at: "2026-01-02T00:02:00.000Z" };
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
