import { expect, test } from "bun:test";
import { firstSpecReviewAfter } from "../../../skills/owner-proxy/scripts/lib/spec-round-versions.ts";
import { scorePolicyRound } from "../policy-round";
import { evalRoundPublication } from "../publish-round";
import {
  type MeasuredRound,
  makeRoundReceipt,
  pairRoundReports,
  readRoundMetrics,
} from "../round-report";
import { excludeLearningAnswers, type SpecComparisonEvidence } from "../spec-round";
import { bindLearnedAnswers } from "../spec-round-input";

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

function publicationReport() {
  const approval = report("current", "manifest-1").round;
  const question = scorePolicyRound(
    approval.cases.map((row) => ({ ...row, kind: "questions" })),
    "questions",
    2
  );
  return {
    cohort: "a".repeat(64),
    revision: "b".repeat(40),
    model: "evaluation/fixture",
    k: 3,
    owner: tapePrincipal.login,
    measuredAt: "2026-01-02T00:01:00Z",
    principles: null,
    rounds: [approval, question],
  };
}

const publicationSource = "dispatch://EXAMPLE-1/artifact/measured-round";

const tapePrincipal = {
  kind: "user",
  login: "owner@example.test",
  member_kind: "full",
  scopes: ["person", "approve", "p0", "settings", "issue-create"],
};
const tapeCoverage = { mode: "strict", source: "sealed-tape", tapePrincipal };

test("publication carries actual model and repeat metadata into the comparison receipt", () => {
  const raw = {
    ...publicationReport(),
    dispatchCoverage: tapeCoverage,
  };
  const publication = evalRoundPublication(raw, publicationSource);
  expect(publication.measured).toHaveLength(2);
  for (const measured of publication.measured) {
    expect(measured).toMatchObject({ model: raw.model, repetitions: 3 });
  }
  expect(() => evalRoundPublication({ ...raw, k: 4 }, publicationSource)).toThrow();
});

test.each([
  undefined,
  { ...tapeCoverage, mode: "lenient" },
  { mode: "strict", source: "sealed-tape" },
  { mode: "strict" },
  { mode: "strict", source: "unverified" },
  { mode: "strict", source: "sealed-tape-and-dated-dispatch" },
])("publication rejects missing or unverified Dispatch coverage (%j)", (dispatchCoverage) => {
  expect(() =>
    evalRoundPublication({ ...publicationReport(), dispatchCoverage }, publicationSource)
  ).toThrow(/strict Dispatch coverage/);
});

const socketCoverage = {
  mode: "strict",
  source: "sealed-tape-and-dated-dispatch",
  tapePrincipal,
  principal: { ...tapePrincipal, scopes: ["person"] },
};

test("publication accepts a strict dated Dispatch report with its native owner principal", () => {
  const raw = { ...publicationReport(), dispatchCoverage: socketCoverage };
  expect(evalRoundPublication(raw, publicationSource).payload.readings).toHaveLength(8);
  expect(() =>
    evalRoundPublication({ ...raw, owner: "another-owner@example.test" }, publicationSource)
  ).toThrow(/strict Dispatch coverage/);
});

test.each([
  { ...socketCoverage.principal, member_kind: "restricted" },
  { ...socketCoverage.principal, scopes: [] },
  { kind: "agent", owner: "owner@example.test", project_scope: "person", scopes: ["person"] },
])(
  "publication rejects a dated Dispatch principal without proof of the owner's view (%j)",
  (principal) => {
    expect(() =>
      evalRoundPublication(
        { ...publicationReport(), dispatchCoverage: { ...socketCoverage, principal } },
        publicationSource
      )
    ).toThrow(/strict Dispatch coverage/);
  }
);

test.each([
  undefined,
  { ...tapePrincipal, member_kind: "restricted" },
  { ...tapePrincipal, login: "another-owner@example.test" },
])(
  "publication requires the tape to prove the same owner as the dated socket (%j)",
  (principal) => {
    expect(() =>
      evalRoundPublication(
        {
          ...publicationReport(),
          dispatchCoverage: { ...socketCoverage, tapePrincipal: principal },
        },
        publicationSource
      )
    ).toThrow(/strict Dispatch coverage/);
  }
);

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

test("the first review slot is strictly after the approved edit", () => {
  expect(firstSpecReviewAfter("2026-01-02T02:59:59Z", "03:00Z")).toBe("2026-01-02T03:00:00.000Z");
  expect(firstSpecReviewAfter("2026-01-02T03:00:00Z", "03:00Z")).toBe("2026-01-03T03:00:00.000Z");
});

test("both Spec scores use the same skill and exclude the contributing draw", () => {
  const learnedAsk = "dispatch://DEMO-2/ask/6d4a11e9-f5f9-4d0b-a67f-f6a906baa31f";
  const regularAsk = "dispatch://DEMO-2/ask/6d4a11e9-f5f9-4d0b-a67f-f6a906baa320";
  const editAsk = "dispatch://LEARN-1/ask/324ad576-b63f-43bb-87cf-7645c59e1d9c";
  const after = { DEMO: ["dispatch://DEMO/artifact/spec-guidance-md@v4"] };
  const before = { DEMO: ["dispatch://DEMO/artifact/spec-guidance-md@v3"] };
  const fixture = [learnedAsk, regularAsk].map((ask, index) => ({
    input: {
      caseId: `case-${index}`,
      facts: {
        item: {
          item: `dispatch://DEMO-${index + 3}/ask/original`,
          project: "DEMO",
          kind: "approvals" as const,
        },
      },
    },
    label: { answerRef: `${ask}#b-answer`, sampled: true },
  }));
  const proof = {
    source: `${learnedAsk}#b-answer`,
    ask: editAsk,
    option: "Edit 1",
    version: 4,
    block: "changed",
  };
  const { selected, excluded } = excludeLearningAnswers(fixture, [proof]);
  expect(selected.map(({ input }) => input.caseId)).toEqual(["case-1"]);
  expect(excluded).toEqual([
    {
      caseId: "case-0",
      kind: "approvals",
      source: `${learnedAsk}#b-answer`,
      edit: editAsk,
      option: "Edit 1",
    },
  ]);
  expect(() => excludeLearningAnswers([fixture[0], ...fixture], [proof])).toThrow(
    /more than one answer/
  );

  function specArm(arm: SpecComparisonEvidence["arm"], agreed: boolean): MeasuredRound {
    const measured = report(arm, "manifest-1", [agreed]);
    measured.round.cases[0].caseId = "case-1";
    return {
      ...measured,
      revision: "same-skill",
      specComparison: {
        arm,
        previous: before,
        current: after,
        previousReadSource: { source: "operator-read-tape", sha256: "c".repeat(64) },
        currentReadSource: { source: "native-dated-dispatch" },
        excluded,
        scheduledAt: "2026-01-02T00:00:00.000Z",
      },
    };
  }
  const previous = specArm("previous", false);
  const current = specArm("current", true);
  expect(pairRoundReports(previous, current)).toMatchObject({
    cases: 1,
    previous: { agreement: 0, specVersions: before },
    current: { agreement: 1, specVersions: after },
    excluded,
  });
  const overlapping = {
    ...current,
    round: { ...current.round, cases: [{ ...current.round.cases[0], caseId: "case-0" }] },
  };
  expect(() => pairRoundReports(previous, overlapping)).toThrow(/same case population/);
  const writer = {
    id: "01JQ0000000000000000000000",
    session: "session",
    actor: "tester",
    at: "2026-01-02T00:02:00.000Z",
  };
  const receipt = makeRoundReceipt(current, writer);
  expect(receipt).toMatchObject({
    spec_versions: { previous: before, current: after },
    excluded_cases: 1,
  });
  expect(makeRoundReceipt(current, { ...writer, at: "2026-01-03T00:02:00Z" })).toEqual(receipt);
  const remeasured = {
    ...current,
    measuredAt: "2026-01-02T00:01:30.000Z",
    platformRun: `${current.platformRun}-remeasured`,
  };
  const laterReceipt = makeRoundReceipt(remeasured, writer);
  expect(laterReceipt.arrived).toBe(receipt.arrived);
  expect(laterReceipt.id).not.toBe(receipt.id);
  expect(makeRoundReceipt(remeasured, writer).id).toBe(laterReceipt.id);
  expect(receipt.arrived).toBe(current.specComparison?.scheduledAt);
  expect(() => makeRoundReceipt(previous, writer)).toThrow(/current Spec/);
});

function sameAskLearningAnswers() {
  const ask = "dispatch://DEMO-2/ask/6d4a11e9-f5f9-4d0b-a67f-f6a906baa31f";
  const original = `${ask}#b-first-answer`;
  const later = {
    input: {
      caseId: "later-answer",
      facts: { item: { item: ask, kind: "questions" as const, project: "DEMO" } },
    },
    label: { answerRef: `${ask}#b-changed-answer`, answeredAt: "2026-01-03T00:01:00Z" },
  };
  const edit = {
    ask: "dispatch://LEARN-1/ask/324ad576-b63f-43bb-87cf-7645c59e1d9c",
    option: "Edit 1",
    version: 4,
    block: "changed",
  };
  return { ask, original, later, edit };
}

test("C8 learning exclusion retains a changed answer when the exact contributor is outside the roster", () => {
  const { original, later, edit } = sameAskLearningAnswers();
  expect(excludeLearningAnswers([later], [{ ...edit, source: original }])).toEqual({
    selected: [later],
    excluded: [],
  });
});

test("C8 learning exclusion refuses a bare proof against a later answer to the same ask", () => {
  const { ask, later, edit } = sameAskLearningAnswers();
  expect(() => excludeLearningAnswers([later], [{ ...edit, source: ask }])).toThrow();
});

test("C8 binds a bare citation through the native v1 ask history at the learning cutoff", async () => {
  const { ask, later, edit } = sameAskLearningAnswers();
  const original = {
    input: { ...later.input, caseId: "earlier-answer" },
    label: { answerRef: ask, answeredAt: "2026-01-01T10:00:00Z" },
  };
  const owner = "owner@example.test";
  const learningAt = "2026-01-02T00:00:00Z";
  const cutoff = "2026-01-04T00:00:00Z";
  const editId = "324ad576-b63f-43bb-87cf-7645c59e1d9c";
  const sourceId = "6d4a11e9-f5f9-4d0b-a67f-f6a906baa31f";
  const artifactId = "5afa3ca2-02c3-4f67-afb8-b054651ec222";
  const editPath = `/api/v1/asks/${editId}?as_of=2026-01-04T00%3A00%3A00Z`;
  const documentPath = `/api/v1/artifacts/${artifactId}?as_of=2026-01-04T00%3A00%3A00Z`;
  const answerPath = `/api/v1/asks/${sourceId}?as_of=2026-01-02T00%3A00%3A00Z`;
  const answeredAt = "2026-01-01T10:00:00.000Z";
  const bind = (answers: unknown[], issue = "DEMO-2") =>
    bindLearnedAnswers(
      [{ ...edit, ask: `dispatch://LEARN/artifact/learning-md/ask/${editId}`, source: ask }],
      [later.label.answerRef],
      owner,
      cutoff,
      async (path) => {
        if (path === editPath)
          return {
            ask: { id: editId, issue_key: null, artifact_id: artifactId, created_at: learningAt },
          };
        if (path === documentPath)
          return { id: artifactId, issue_key: null, project: "LEARN", slug: "learning-md" };
        if (path === answerPath)
          return {
            ask: { id: sourceId, issue_key: issue, created_at: "2026-01-01T08:00:00Z" },
            answers,
          };
        throw new Error(`Unexpected read ${path}`);
      }
    );
  const [proof] = await bind([
    { user: owner, at: answeredAt, selected: [], text: "The earlier answer." },
    { user: owner, at: "2026-01-01T11:00:00Z", act: { kind: "agent" } },
    { user: "other@example.test", at: "2026-01-01T12:00:00Z" },
  ]);
  expect(proof.answerAt).toBe(answeredAt);
  await expect(
    bind([
      { user: owner, at: answeredAt },
      { user: owner, at: "2026-01-01T11:00:00Z" },
    ])
  ).rejects.toThrow(/needs one exact owner's answer/);
  await expect(bind([{ user: owner, at: answeredAt }], "DEMO-3")).rejects.toThrow();
  await expect(bind([{ user: owner, at: "2026-01-02T00:00:00.000001Z" }])).rejects.toThrow(
    /Unreadable dated answer history/
  );
  expect(excludeLearningAnswers([later], [proof]).selected).toEqual([later]);
  expect(excludeLearningAnswers([original, later], [proof]).excluded).toMatchObject([
    { caseId: "earlier-answer", source: ask },
  ]);
});

test("the registered baseline receipt carries the Spec version the judge measured", () => {
  const raw = {
    ...publicationReport(),
    specSnapshot: {
      at: "2026-01-02T00:00:00Z",
      versions: { DEMO: ["dispatch://DEMO/artifact/policy@v3"] },
      readSource: { source: "operator-read-tape" as const, sha256: "c".repeat(64) },
    },
    dispatchCoverage: tapeCoverage,
  };
  const {
    measured: [record],
  } = evalRoundPublication(raw, publicationSource);
  const receipt = makeRoundReceipt(record, {
    id: "01JQ0000000000000000000000",
    session: "session",
    actor: "tester",
    at: "2026-01-02T00:01:01Z",
  });
  expect(receipt).toMatchObject({
    spec_guidance_at: raw.specSnapshot.at,
    spec_versions: { current: raw.specSnapshot.versions },
  });
});
