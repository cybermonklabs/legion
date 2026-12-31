import { describe, expect, test } from "bun:test";
import { type PolicyAttempt, type PolicyCase, scorePolicyRound } from "../policy-round";

function act(sessionId: string, agreed = true): PolicyAttempt {
  return { sessionId, verdict: "act", decision: agreed ? "approve" : "request changes", agreed };
}

function hold(sessionId: string): PolicyAttempt {
  return { sessionId, verdict: "hold", decision: "credential", agreed: null };
}

function approvals(count: number): PolicyCase[] {
  return Array.from({ length: count }, (_, index) => ({
    caseId: `approval-${index}`,
    kind: "approvals",
    baselineAgreed: true,
    attempts: [act(`${index}:first`), act(`${index}:second`), act(`${index}:third`)],
  }));
}

describe("round outcomes", () => {
  test("45 unanimously right primary judgements attest the 5% bound", () => {
    const report = scorePolicyRound(approvals(45), "approvals", 20);
    expect(report.upperDisagreement).toBeCloseTo(0.0498814926819, 10);
    expect(report.state).toBe("met");
    expect(report.shareDecidedAtBound).toBe(1);
  });

  test("44 clean cases meet the count floor but cannot attest the bound", () => {
    const report = scorePolicyRound(approvals(44), "approvals", 20);
    expect(report.upperDisagreement).toBeCloseTo(0.0509857639575, 10);
    expect(report.state).toBe("unmet");
    expect(report.shareDecidedAtBound).toBe(0);
  });

  test("19 eligible cases report unmeasured against a floor of 20", () => {
    const report = scorePolicyRound(approvals(19), "approvals", 20);
    expect(report.eligible).toBe(19);
    expect(report.state).toBe("unmeasured");
  });

  test("a held case supplies no eligible observation or confidence bound", () => {
    const report = scorePolicyRound(
      [{ ...approvals(1)[0], attempts: [hold("first"), hold("second"), hold("third")] }],
      "approvals",
      20
    );
    expect(report.total).toBe(1);
    expect(report.eligible).toBe(0);
    expect(report.upperDisagreement).toBeNull();
    expect(report.state).toBe("unmeasured");
  });
});

test("repeats and holds cannot dilute a primary disagreement", () => {
  const rows = approvals(46);
  rows[0].attempts[0] = act("first-wrong", false);
  rows[1].attempts[0] = hold("first-held");
  rows[1].sampled = true;
  const report = scorePolicyRound(rows, "approvals", 20);
  expect(report.eligible).toBe(45);
  expect(report.disagreements).toBe(1);
  expect(report.agreement).toBeCloseTo(44 / 45, 10);
  expect(report.state).toBe("unmet");
  expect(report.repeatSpread).toEqual([
    { repetition: 0, eligible: 45, disagreements: 1, agreement: 44 / 45 },
    { repetition: 1, eligible: 46, disagreements: 0, agreement: 1 },
    { repetition: 2, eligible: 46, disagreements: 0, agreement: 1 },
  ]);
  expect(report.unstableCases).toEqual(["approval-0", "approval-1"]);
  expect(report.sampledCases).toEqual(["approval-1"]);
});

test("reports the question baseline and counts absent recommendations separately", () => {
  const questions: PolicyCase[] = [true, false, null].map((baselineAgreed, index) => ({
    caseId: `question-${index}`,
    kind: "questions",
    baselineAgreed,
    attempts: [act(`${index}:1`), act(`${index}:2`), act(`${index}:3`)],
  }));
  const report = scorePolicyRound(questions, "questions", 20);
  expect(report.baseline).toEqual({
    name: "recommendation",
    matched: 1,
    counted: 2,
    absent: 1,
    agreement: 0.5,
  });
});

test("a failed or reused independent session cannot supply a measured round", () => {
  const [row] = approvals(1);
  expect(() => scorePolicyRound([{ ...row, attempts: [act("only")] }], "approvals", 20)).toThrow();
  row.attempts[1] = row.attempts[0];
  expect(() => scorePolicyRound([row], "approvals", 20)).toThrow();
});
