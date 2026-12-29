import { expect, test } from "bun:test";
import { buildC8Packet, runC8 } from "../c8";
import { agreementReading, type Vote } from "../owner-eval";
import { type HistoricalEvent, rowForItem } from "../owner-evidence";
import type { OwnerRuntime } from "../owner-runtime";
import { scoreQuestionBaselines } from "../semantic-score";

const at = "2026-01-03T00:00:00Z";
const cut = "2026-01-02T00:00:00Z";
const row = rowForItem(
  { id: "case", t: at, item: "ACME-1: Keep the cache?", bar: "act", settled_by: "private" },
  []
);
const arms = ["skill", "previous", "none"];
const cache = {
  version: 1,
  caseId: row.caseId,
  builtAt: "2026-01-05T00:00:00Z",
  issueTitle: "POST_CUT_CACHED_OUTCOME",
  documents: [],
  examples: 0,
  nearest: null,
};
function title(id: number, created_at: string, value: string): HistoricalEvent {
  return {
    id,
    seq: id,
    issue_key: "ACME-1",
    project: "ACME",
    type: id === 1 ? "issue.created" : "issue.updated",
    created_at,
    actor: { kind: "user", id: "owner@example.com" },
    payload: { title: value },
  };
}

test("C8 ignores live cached titles and uses the newest strictly pre-answer title event", () => {
  const events = [
    title(4, "2026-01-04T00:00:00Z", "POST_CUT_EVENT_OUTCOME"),
    title(1, "2026-01-01T00:00:00Z", "Initial cache request"),
    title(3, at, "AT_CUT_OUTCOME"),
    title(2, "2026-01-02T00:00:00Z", "Pre-answer cache request"),
  ];
  const packet = buildC8Packet(row, cache, [], [], true, events).packet;
  expect(packet).toContain("Pre-answer cache request");
  for (const marker of [
    "POST_CUT_CACHED_OUTCOME",
    "POST_CUT_EVENT_OUTCOME",
    "AT_CUT_OUTCOME",
    "Initial cache request",
  ])
    expect(packet).not.toContain(marker);
  const unproven = buildC8Packet(row, cache, [], []).packet;
  expect(unproven).not.toContain("POST_CUT_CACHED_OUTCOME");
});

function votesFor(cases: readonly { caseId: string }[], unknownCase?: string): Vote[] {
  return cases.flatMap((one) =>
    ["skill", "previous", "none"].flatMap((arm) =>
      [0, 1, 2].map((run) => ({
        caseId: one.caseId,
        arm,
        run,
        key: "ACT",
        agreed: true,
        valid: true,
        held: false,
        ...(one.caseId === unknownCase && arm === "previous"
          ? { unknown: true, key: "", agreed: false }
          : {}),
      }))
    )
  );
}

test("approval baselines use the same common cases as the three model arms", () => {
  const cases = [
    { ...row, caseId: "approve", kind: "approval", verdict: "approve" },
    { ...row, caseId: "changes", kind: "approval", verdict: "changes" },
  ];
  const control = agreementReading(cases, votesFor(cases), cut, arms).kinds.approval;
  expect(control.baseline).toMatchObject({ answered: 2, agreed: 1, agreement: 0.5 });
  const filtered = agreementReading(cases, votesFor(cases, "changes"), cut, arms).kinds.approval;
  expect(filtered.baseline).toMatchObject({ answered: 1, noAnswer: 0, agreed: 1, agreement: 1 });
  for (const arm of ["skill", "previous", "none"]) expect(filtered.arms[arm].cases).toBe(1);
  expect(filtered.arms.skill.confidence).toHaveLength(2);
  expect(filtered.paired.counted).toBe(1);
});

test("question baseline no-answer counts stay within the common model population", () => {
  const cases = [
    {
      ...row,
      caseId: "keep",
      selected: ["Keep"],
      options: [{ id: "keep", label: "Keep", description: "Recommended" }],
    },
    {
      ...row,
      caseId: "unrecommended",
      selected: ["Wait"],
      options: [{ id: "wait", label: "Wait", description: null }],
    },
    {
      ...row,
      caseId: "exclude",
      selected: ["Keep"],
      options: [
        { id: "keep", label: "Keep", description: null },
        { id: "remove", label: "Remove", description: "Recommended" },
      ],
    },
  ];
  const reading = agreementReading(cases, votesFor(cases, "exclude"), cut, arms).kinds.question;
  expect(reading.baseline).toMatchObject({ answered: 1, noAnswer: 1, agreed: 1, agreement: 1 });
  expect(reading.arms.skill.cases).toBe(2);
  expect(reading.arms.skill.confidence).toHaveLength(3);
});

test("word-labelled questions remain in every baseline and slice population", () => {
  const cases = [
    { ...row, caseId: "text-only", options: [], selected: [], words: "Reuse the cache." },
    {
      ...row,
      caseId: "neither",
      options: [{ label: "Rebuild", description: "recommended" }],
      selected: [],
      words: "Neither; reuse the cache.",
    },
    {
      ...row,
      caseId: "few",
      options: [{ label: "Reuse", description: "recommended" }],
      selected: ["Reuse"],
      words: "Reuse the cache.",
    },
  ];
  const reading = agreementReading(
    cases,
    votesFor(cases),
    cut,
    arms,
    undefined,
    undefined,
    undefined,
    new Map([
      ["neither", false],
      ["few", true],
    ])
  ).kinds.question;
  expect(reading.baseline).toMatchObject({ answered: 2, noAnswer: 1, agreed: 1, agreement: 0.5 });
  for (const arm of arms) expect(reading.arms[arm].cases).toBe(3);
  expect(reading.wordAnswers).toEqual({ noOption: 2, fewerThanTwoOptions: 3, either: 3 });
});

test("C8 requires its previous skill input before reading experiment data", async () => {
  await expect(
    runC8([
      "--corpus",
      "/missing-corpus",
      "--round",
      "/missing-round",
      "--out",
      "/missing-output",
      "--cut",
      cut,
      "--principles",
      "/missing-history",
    ])
  ).rejects.toThrow("--previous-skill");
});

test("C8 baseline aggregation uses semantic grades rather than selected-option equality", () => {
  const cases = [
    {
      ...row,
      caseId: "word-agreement",
      question: "I recommend A.",
      options: [{ label: "A" }],
      selected: [],
      words: "A",
    },
    {
      ...row,
      caseId: "word-disagreement",
      question: "I recommend A.",
      options: [{ label: "A" }],
      selected: ["A"],
      words: "Do not choose A.",
    },
    {
      ...row,
      caseId: "no-recommendation",
      question: "Choose.",
      options: [{ label: "A" }],
      selected: [],
      words: "A",
    },
  ];
  const grades = new Map([
    ["word-agreement", true],
    ["word-disagreement", false],
  ]);
  const reading = agreementReading(
    cases,
    votesFor(cases),
    cut,
    arms,
    undefined,
    undefined,
    undefined,
    grades
  ).kinds.question;
  expect(reading.baseline).toEqual({
    name: "recommended-option",
    answered: 2,
    noAnswer: 1,
    agreed: 1,
    agreement: 0.5,
  });
  const onlyWords = agreementReading(
    [cases[0]],
    votesFor([cases[0]]),
    cut,
    arms,
    undefined,
    undefined,
    undefined,
    grades
  ).kinds.question.baseline;
  expect(onlyWords.agreed).toBe(1);
  const contradiction = agreementReading(
    [cases[1]],
    votesFor([cases[1]]),
    cut,
    arms,
    undefined,
    undefined,
    undefined,
    grades
  ).kinds.question.baseline;
  expect(contradiction.agreed).toBe(0);
  expect(() => agreementReading([cases[0]], votesFor([cases[0]]), cut, arms)).toThrow(
    "Missing semantic baseline grade"
  );
});

test("recommended baseline comparison includes the option text and skips absent answers", async () => {
  const cases = [
    {
      ...row,
      caseId: "agree",
      question: "I recommend A.",
      options: [{ label: "A", description: "Reuse the existing cache." }, { label: "B" }],
      selected: [],
      words: "Reuse the existing cache.",
    },
    {
      ...row,
      caseId: "disagree",
      question: "I recommend A.",
      options: [{ label: "A" }, { label: "B" }],
      selected: ["A"],
      words: "Do not choose A.",
    },
    {
      ...row,
      caseId: "no-recommendation",
      question: "Choose.",
      options: [{ label: "A" }],
      selected: [],
      words: "A",
    },
    {
      ...row,
      caseId: "no-words",
      question: "I recommend A.",
      options: [{ label: "A" }],
      selected: ["A"],
      words: null,
    },
    {
      ...row,
      caseId: "approval",
      kind: "approval",
      question: "I recommend A.",
      options: [{ label: "A" }],
      selected: [],
      words: "A",
    },
  ];
  let calls = 0;
  const runtime: Pick<OwnerRuntime, "ask"> = {
    ask: async (_arm, _id, _run, prompt) => {
      calls++;
      expect(prompt).toContain(`Replay cutoff: ${row.answeredAt}`);
      expect(prompt).toContain(`Reference answer date: ${row.answeredAt}`);
      expect(prompt).toContain('Reference request: "I recommend A."');
      expect(prompt).toContain("Reference request options:");
      expect(prompt).toContain("Candidate full response:");
      const same =
        prompt.includes('Candidate words: "A: Reuse the existing cache."') &&
        prompt.includes('Reference words: "Reuse the existing cache."');
      return {
        text: `VERDICT: ${same ? "ACT" : "LEAVE"}`,
        model: "test-model",
        failure: null,
        latencyMs: 0,
        attempts: 1,
      };
    },
  };
  const grades = await scoreQuestionBaselines(runtime, cases);
  expect(calls).toBe(2);
  expect(grades.size).toBe(2);
  expect(grades.get("agree")).toBe(true);
  expect(grades.get("disagree")).toBe(false);
});

test("a failed baseline comparison cannot become a false disagreement", async () => {
  const runtime: Pick<OwnerRuntime, "ask"> = {
    ask: async () => ({
      text: "VERDICT: LEAVE",
      model: "test-model",
      failure: "transport unavailable",
      latencyMs: 0,
      attempts: 3,
    }),
  };
  await expect(
    scoreQuestionBaselines(runtime, [
      {
        ...row,
        question: "I recommend A.",
        options: [{ label: "A" }],
        selected: [],
        words: "A",
      },
    ])
  ).rejects.toThrow("transport unavailable");
});
