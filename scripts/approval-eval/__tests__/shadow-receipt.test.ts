import { expect, test } from "bun:test";
import {
  neutralSampleAsk,
  sampleRequestKey,
} from "../../../skills/owner-proxy/scripts/lib/sample-commitment.ts";
import { readSampleJournal } from "../../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import { identityOf } from "../../../skills/owner-proxy/scripts/lib/sample-population.ts";
import type {
  SampleCandidate,
  SampleJournalRecord,
} from "../../../skills/owner-proxy/scripts/lib/sample-types.ts";
import { scorePolicyRound } from "../policy-round";
import { makeRoundReceipt } from "../round-report";
import { makeShadowReportReceipt, makeShadowRoundReceipt } from "../shadow-receipt";
import { fixSample, recordSampleWake, SHADOW_KINDS, type ShadowKind } from "../shadow-sample";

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

async function population(
  kind: ShadowKind,
  directCount: number,
  {
    wakeId = "receipt-fixture-wake",
    share = 1,
    openedAt = "2026-01-02T00:01:00Z",
    answersAt = [] as readonly string[],
    eventOffset = 0,
  } = {}
) {
  const dispatch = kind === "approvals" || kind === "questions";
  const items: SampleCandidate[] = Array.from({ length: directCount + 3 }, (_, index) => ({
    key: dispatch
      ? `dispatch://EXAMPLE-${index + 30}/artifact/plan`
      : `https://github.com/example/repo/pull/${index + 1}`,
    kind,
    revision: `revision-${index}`,
    project: index === directCount + 1 ? "ELSEWHERE" : "EXAMPLE",
    source: dispatch ? "dispatch" : "github",
    mode: "shadow",
    arrivedAt: "2026-01-01T00:00:00Z",
    sourceObservedAt: "2026-01-02T00:00:00Z",
    question: "Release the change?",
    options: ["Release", "Wait"],
    verdict: { choice: "Release", text: "The build has passed.", category: "act" },
    verdictEntry: `verdict-${index}`,
  }));
  const session = "sample-session";
  const issue = "EXAMPLE-24";
  const wokeAt = "2026-01-02T00:00:00Z";
  const journal: SampleJournalRecord[] = [];
  const selected = await recordSampleWake(
    { wakeId, wokeAt, share, items },
    async (record) => {
      journal.push(record);
    },
    () => 0
  );
  for (const [index, item] of selected.slice(0, -1).entries()) {
    const identity = identityOf(item);
    const sample = fixSample(item, wokeAt);
    const openedEventId = index + 1 + eventOffset;
    const id = String(openedEventId).padStart(12, "0");
    const ask = `dispatch://${issue}/ask/abdac070-7713-11ee-b962-${id}`;
    journal.push(
      { type: "fixed", wakeId, sample },
      {
        type: "opening",
        wakeId,
        identity,
        attempt: 1,
        hash: sample.hash,
        key: sampleRequestKey(wakeId, identity),
        request: neutralSampleAsk(item, owner, issue),
        authScope: "fixture-proxy",
        session,
        at: wokeAt,
      },
      {
        type: "opened",
        wakeId,
        identity,
        hash: sample.hash,
        ask,
        session,
        openedAt,
        openedEventId,
      }
    );
    if (index === directCount) continue;
    journal.push({
      type: "answer",
      ask,
      answer: {
        ask,
        actor: { kind: "user", id: owner },
        user: owner,
        at: answersAt[index] ?? "2026-01-02T00:04:00Z",
        choice: "Release",
      },
    });
  }
  return {
    kind,
    project: "EXAMPLE",
    report,
    measuredAt,
    dispatchMeasuredAt: measuredAt,
    owner,
    journal,
  };
}

test("the historical and shadow receipts identify their evidence and config transition", async () => {
  const configAt = "2026-01-05T00:00:00Z";
  const ownerAnswer = { ref: acknowledgement.ref, at: "2026-01-02T00:01:00Z" };
  const historical = makeRoundReceipt(
    {
      revision: "rev",
      cohort: "frozen",
      model: "fixture/model",
      repetitions: 3,
      measuredAt,
      source: report,
      platformRun: "registered-history",
      round: scorePolicyRound(
        [
          {
            caseId: "eligible",
            kind: "questions",
            baselineAgreed: true,
            ownerAnswer,
            attempts: [1, 2, 3].map((index) => ({
              sessionId: `judgement-${index}`,
              verdict: "act",
              decision: "Use the current cache",
              agreed: true,
            })),
          },
        ],
        "questions",
        1
      ),
    },
    { ...writer, id: "01JQ0000000000000000000000", config_at: configAt }
  );
  const sample = { ...(await population("questions", 45)), configAt };
  const round = await makeShadowRoundReceipt(sample, writer, 20);
  const shadow = makeShadowReportReceipt(
    {
      ...sample,
      sampled: 47,
      answered: 45,
      matched: 45,
      interval: { lower: 0.9, upper: 1, confidence: 0.9 },
    },
    round,
    acknowledgement,
    writer,
    owner,
    20
  );
  expect([historical, shadow]).toMatchObject([
    {
      config_at: configAt,
      owner_answer_refs: [ownerAnswer],
      type: "round",
      kind: "questions",
      state: "unmet",
      upper_disagreement: expect.any(Number),
    },
    {
      config_at: configAt,
      kind: "questions",
      type: "shadow_report",
      ask: acknowledgement.ref,
      answered_at: acknowledgement.answer.at,
      state: "met",
      upper_disagreement: round.upper_disagreement,
    },
  ]);
});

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
  const second = await population("code_owner_reviews", 1, {
    wakeId: "second-wake",
    share: 0.5,
    eventOffset: 100,
  });
  await expect(
    makeShadowRoundReceipt(
      { ...evidence, journal: [...evidence.journal, ...second.journal] },
      writer,
      10
    )
  ).rejects.toThrow(/selected in wakes/);
});

test("F2 refuses a projected shadow round receipt", async () => {
  const { journal, ...evidence } = await population("questions", 45);
  const { records, opened, answers } = readSampleJournal(journal);
  const projection = JSON.parse(JSON.stringify({ ...evidence, records, opened, answers }));
  await expect(makeShadowRoundReceipt(projection, writer, 20)).rejects.toThrow("sample journal");
});

test("F2 issues a round receipt for a journal whose Dispatch clock is behind the worker's", async () => {
  const evidence = await population("questions", 45, { openedAt: "2026-01-01T23:59:59.950Z" });
  expect(await makeShadowRoundReceipt(evidence, writer, 20)).toMatchObject({
    state: "met",
    owner_answers: 45,
    total: 47,
  });
});

test("a shadow round counts answers through its Dispatch cutoff at full precision", async () => {
  const evidence = await population("questions", 2, {
    answersAt: ["2026-01-03T00:00:00.050001Z", "2026-01-03T00:00:00.050002Z"],
  });
  const dispatchMeasuredAt = "2026-01-03T00:00:00.050001Z";
  const round = await makeShadowRoundReceipt({ ...evidence, dispatchMeasuredAt }, writer, 1);
  expect(round).toMatchObject({
    owner_answers: 1,
    total: 4,
    disagreements: 0,
    dispatch_measured_at: dispatchMeasuredAt,
  });
});

test("the report acknowledgement keeps Dispatch order across worker clock skew", async () => {
  const evidence = await population("questions", 1);
  const round = await makeShadowRoundReceipt(evidence, writer, 1);
  const counts = {
    kind: evidence.kind,
    project: evidence.project,
    report,
    sampled: 3,
    answered: 1,
    matched: 1,
    interval: { lower: 0, upper: 1, confidence: 0.9 },
  };
  const dispatchNow = Date.now() + 60_000;
  for (const [openedAt, answeredAt] of [
    ["2026-01-03T23:59:59.950Z", "2026-01-03T23:59:59.951Z"],
    [new Date(dispatchNow).toISOString(), new Date(dispatchNow + 1).toISOString()],
    ["2026-01-04T00:02:00.000001Z", "2026-01-04T00:02:00.000002Z"],
  ]) {
    const ask = {
      ...acknowledgement,
      openedAt,
      answer: { ...acknowledgement.answer, at: answeredAt },
    };
    expect(makeShadowReportReceipt(counts, round, ask, writer, owner, 1)).toMatchObject({
      round_id: round.id,
      opened_at: openedAt,
      answered_at: answeredAt,
    });
    expect(() =>
      makeShadowReportReceipt(counts, round, { ...ask, openedAt: answeredAt }, writer, owner, 1)
    ).toThrow(/owner's direct Dispatch answer/);
  }
});
