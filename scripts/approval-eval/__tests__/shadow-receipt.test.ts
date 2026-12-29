import { expect, test } from "bun:test";
import { makeShadowReportReceipt, makeShadowRoundReceipt } from "../shadow-receipt";
import {
  fixSample,
  openSample,
  recordSampleWake,
  type SampleAnswer,
  type SamplingItem,
  type SamplingRecord,
  SHADOW_KINDS,
  type ShadowKind,
} from "../shadow-sample";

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

async function population(kind: ShadowKind, directCount: number) {
  const dispatch = kind === "approvals" || kind === "questions";
  const items: SamplingItem[] = Array.from({ length: directCount + 3 }, (_, index) => ({
    key: dispatch
      ? `dispatch://EXAMPLE-${index + 30}/artifact/plan`
      : `https://github.com/example/repo/pull/${index + 1}`,
    kind,
    revision: `revision-${index}`,
    project: index === directCount + 1 ? "ELSEWHERE" : "EXAMPLE",
    source: dispatch ? "dispatch" : "github",
    mode: "shadow",
    arrivedAt: "2026-01-01T00:00:00Z",
    question: "Release the change?",
    options: ["Release", "Wait"],
    verdict: { choice: "Release", text: "The build has passed.", category: "act" },
  }));
  const wakeId = "receipt-fixture-wake";
  const wokeAt = "2026-01-02T00:00:00Z";
  const records: SamplingRecord[] = [];
  const selected = await recordSampleWake({ wakeId, wokeAt, share: 1, items }, async (record) => {
    records.push(record);
  });
  const samples = await Promise.all(
    selected.slice(0, -1).map((item, index) =>
      openSample(
        fixSample(item, wokeAt),
        async (entry) => entry,
        async () => ({
          ask: `dispatch://EXAMPLE-24/ask/abdac070-7713-11ee-b962-${String(index).padStart(12, "0")}`,
          openedAt: "2026-01-02T00:01:00Z",
        })
      )
    )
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
  const opened = samples.map((sample) => ({ wakeId, sample }));
  return { kind, project: "EXAMPLE", report, measuredAt, owner, records, opened, answers };
}

for (const kind of SHADOW_KINDS) {
  test(`${kind} round counts in-scope direct answers and joins the report acknowledgement`, async () => {
    const evidence = await population(kind, 45);
    const minimum = kind === "approvals" || kind === "questions" ? 20 : 10;
    const round = await makeShadowRoundReceipt(evidence, writer, minimum);
    expect(round).toMatchObject({
      measurement: "shadow",
      state: "met",
      owner_answers: 45,
      total: 47,
      disagreements: 0,
    });
    expect(round.upper_disagreement).toBeCloseTo(1 - 0.1 ** (1 / 45), 12);
    const reportEvidence = {
      kind,
      project: evidence.project,
      report,
      sampled: 47,
      answered: 45,
      matched: 45,
      interval: { lower: 0.92, upper: 1, confidence: 0.9 },
    };
    const ack = makeShadowReportReceipt(
      reportEvidence,
      round,
      acknowledgement,
      writer,
      owner,
      minimum
    );
    expect(ack).toMatchObject({
      round_id: round.id,
      answered_at: acknowledgement.answer.at,
      unanswered: 2,
    });
    expect(() =>
      makeShadowReportReceipt(
        reportEvidence,
        { ...round, measurement: "historical" },
        acknowledgement,
        writer,
        owner,
        minimum
      )
    ).toThrow(/kind and scope/);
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
  const [original] = evidence.opened;
  if (!original) throw new Error("The fixture needs an in-scope sample");
  const wakeId = "second-wake";
  const records = [
    ...evidence.records,
    ...evidence.records.map((record) => ({ ...record, wakeId })),
  ];
  const sample = {
    ...original.sample,
    ...fixSample({ ...original.sample.item, samplingWakeId: wakeId }, original.sample.fixedAt),
    ask: "dispatch://EXAMPLE-24/ask/abdac070-7713-11ee-b962-ffffffffffff",
  };
  await expect(
    makeShadowRoundReceipt(
      { ...evidence, records, opened: [...evidence.opened, { wakeId, sample }] },
      writer,
      10
    )
  ).rejects.toThrow(/each sampled item and revision at most once/);
});
