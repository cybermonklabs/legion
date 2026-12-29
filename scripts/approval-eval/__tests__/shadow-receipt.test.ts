import { expect, test } from "bun:test";
import { makeShadowReportReceipt, makeShadowRoundReceipt } from "../shadow-receipt";
import { fixSample, openSample, type SampleAnswer } from "../shadow-sample";

const owner = "owner@example.test";
const writer = { session: "report-session", actor: "owner-proxy", at: "2026-01-04T00:00:00Z" };
const measuredAt = "2026-01-03T00:00:00Z";
const report = "dispatch://EXAMPLE-24/artifact/shadow-report@v1";
const acknowledgement = {
  ref: "dispatch://EXAMPLE-24/ask/01c1ea3c-dba3-48c7-b8ce-863662a880c9",
  question: `Did you read ${report}?`,
  openedAt: "2026-01-04T00:02:00Z",
  answer: { user: owner, actor: { kind: "user", id: owner }, at: "2026-01-04T00:03:00Z" },
};

async function population(kind: "code_owner_reviews" | "deployments", directCount: number) {
  const samples = await Promise.all(
    Array.from({ length: directCount + 2 }, (_, index) => {
      const suffix = String(index).padStart(12, "0");
      const sample = fixSample(
        {
          key: `https://github.com/example/repo/pull/${index + 1}`,
          kind,
          revision: `revision-${index}`,
          project: index === directCount + 1 ? "ELSEWHERE" : "EXAMPLE",
          source: "github",
          arrivedAt: "2026-01-01T00:00:00Z",
          question: "Release the change?",
          options: ["Release", "Wait"],
          verdict: { choice: "Release", text: "The build has passed." },
        },
        "2026-01-02T00:00:00Z"
      );
      return openSample(
        sample,
        async (entry) => entry,
        async () => ({
          ask: `dispatch://EXAMPLE-24/ask/abdac070-7713-11ee-b962-${suffix}`,
          openedAt: "2026-01-02T00:01:00Z",
        })
      );
    })
  );
  const answers: SampleAnswer[] = samples.map(({ ask }, index) => ({
    ask,
    actor: {
      kind: "user",
      id: owner,
      ...(index === directCount ? { act: { token_name: "cover" } } : {}),
    },
    user: owner,
    at: "2026-01-02T00:04:00Z",
    choice: "Release",
  }));
  return { kind, project: "EXAMPLE", report, measuredAt, owner, samples, answers };
}

for (const kind of ["code_owner_reviews", "deployments"] as const) {
  test(`${kind} round counts in-scope direct answers and joins the report acknowledgement`, async () => {
    const evidence = await population(kind, 45);
    const round = await makeShadowRoundReceipt(evidence, writer, 10);
    expect(round).toMatchObject({ state: "met", owner_answers: 45, total: 46, disagreements: 0 });
    expect(round.upper_disagreement).toBeCloseTo(1 - 0.1 ** (1 / 45), 12);
    const reportEvidence = {
      kind,
      project: evidence.project,
      report,
      sampled: 46,
      answered: 45,
      matched: 45,
      interval: { lower: 0.92, upper: 1, confidence: 0.9 },
    };
    const ack = makeShadowReportReceipt(reportEvidence, round, acknowledgement, writer, owner, 10);
    expect(ack).toMatchObject({
      round_id: round.id,
      answered_at: acknowledgement.answer.at,
      unanswered: 1,
    });
    expect(() =>
      makeShadowReportReceipt(
        reportEvidence,
        { ...round, project: undefined },
        acknowledgement,
        writer,
        owner,
        10
      )
    ).toThrow(/kind and scope/);
    expect(() =>
      makeShadowReportReceipt(
        reportEvidence,
        round,
        { ...acknowledgement, question: `Did you read ${report}2?` },
        writer,
        owner,
        10
      )
    ).toThrow(/must contain the shadow report/);
    expect(() =>
      makeShadowReportReceipt(
        reportEvidence,
        round,
        {
          ...acknowledgement,
          answer: {
            ...acknowledgement.answer,
            actor: { ...acknowledgement.answer.actor, act: { token_name: "cover" } },
          },
        },
        writer,
        owner,
        10
      )
    ).toThrow(/owner's direct Dispatch answer/);
  });
}

test("a caller's unanimous counts cannot qualify a GitHub round with no source answers", async () => {
  const evidence = await population("deployments", 0);
  const unsupported = {
    ...evidence,
    sampled: 45,
    answered: 45,
    matched: 45,
    interval: { lower: 0.92, upper: 1, confidence: 0.9 },
  };
  for (const minimum of [10, 0]) {
    const result = await makeShadowRoundReceipt(unsupported, writer, minimum);
    expect(result).toMatchObject({
      state: "unmeasured",
      owner_answers: 0,
      upper_disagreement: null,
    });
  }
});

test("a round at its configured floor can remain above the owner's disagreement limit", async () => {
  const belowFloor = await makeShadowRoundReceipt(await population("deployments", 9), writer, 10);
  const atFloor = await makeShadowRoundReceipt(await population("deployments", 10), writer, 10);
  expect(belowFloor).toMatchObject({ state: "unmeasured", owner_answers: 9 });
  expect(atFloor).toMatchObject({ state: "unmet", owner_answers: 10 });
});

test("a fresh ask cannot count the same GitHub item revision twice", async () => {
  const evidence = await population("code_owner_reviews", 1);
  const [original] = evidence.samples;
  if (!original) throw new Error("The fixture needs an in-scope sample");
  const duplicate = {
    ...original,
    ask: "dispatch://EXAMPLE-24/ask/abdac070-7713-11ee-b962-ffffffffffff",
  };
  await expect(
    makeShadowRoundReceipt({ ...evidence, samples: [...evidence.samples, duplicate] }, writer, 10)
  ).rejects.toThrow(/each sampled item and revision at most once/);
});
