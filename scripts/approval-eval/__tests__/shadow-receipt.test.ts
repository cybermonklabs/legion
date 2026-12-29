import { expect, test } from "bun:test";
import { makeShadowReportReceipt, makeShadowRoundReceipt } from "../shadow-receipt";

const owner = "owner@example.test";
const writer = { session: "report-session", actor: "owner-proxy" };
const measuredAt = "2026-01-02T00:00:00Z";
const report = "dispatch://EXAMPLE-24/artifact/shadow-report";
const interval = { lower: 0.92, upper: 1, confidence: 0.9 };
const answers = {
  ref: "dispatch://EXAMPLE-24/ask/01c1ea3c-dba3-48c7-b8ce-863662a880c9",
  question: `Did you read ${report}?`,
  openedAt: "2026-01-02T00:02:00Z",
  answer: { user: owner, actor: { kind: "user", id: owner }, at: "2026-01-02T00:03:00Z" },
};
const measurement = {
  kind: "code_owner_reviews" as const,
  project: "EXAMPLE",
  report,
  measuredAt,
  sampled: 46,
  answered: 45,
  matched: 45,
  interval,
};

for (const kind of ["code_owner_reviews", "deployments"] as const) {
  test(`${kind} uses its shadow measurement and directly answered report at the same scope`, () => {
    const shadow = { ...measurement, kind };
    const round = makeShadowRoundReceipt(shadow, { ...writer, at: "2026-01-02T00:01:00Z" }, 10);
    expect(round).toMatchObject({
      type: "round",
      measurement: "shadow",
      project: "EXAMPLE",
      kind,
      state: "met",
      owner_answers: 45,
      total: 46,
      disagreements: 0,
      confidence: 0.9,
      disagreement_limit: 0.05,
      measured_at: measuredAt,
      report,
    });
    expect(round.upper_disagreement).toBeCloseTo(0.049881492681856265, 12);
    expect(makeShadowReportReceipt(shadow, round, answers, writer, owner, 10)).toMatchObject({
      type: "shadow_report",
      project: "EXAMPLE",
      kind,
      round_id: round.id,
      ask: answers.ref,
      answered_at: "2026-01-02T00:03:00Z",
      owner_answers: 45,
      unanswered: 1,
    });
    expect(() =>
      makeShadowReportReceipt(shadow, { ...round, project: undefined }, answers, writer, owner, 10)
    ).toThrow(/kind and scope/);
    expect(() =>
      makeShadowReportReceipt(
        shadow,
        round,
        {
          ...answers,
          answer: {
            ...answers.answer,
            actor: { ...answers.answer.actor, act: { token_name: "cover" } },
          },
        },
        writer,
        owner,
        10
      )
    ).toThrow(/owner's direct Dispatch answer/);
  });
}

test("GitHub measures below its configured floor and above its disagreement limit separately", () => {
  const at = { ...writer, at: "2026-01-02T00:01:00Z" };
  const fewer = makeShadowRoundReceipt({ ...measurement, answered: 9, matched: 9 }, at, 10);
  const atFloor = makeShadowRoundReceipt({ ...measurement, answered: 10, matched: 10 }, at, 10);
  expect(fewer).toMatchObject({ state: "unmeasured", owner_answers: 9 });
  expect(atFloor).toMatchObject({ state: "unmet", owner_answers: 10 });
});
