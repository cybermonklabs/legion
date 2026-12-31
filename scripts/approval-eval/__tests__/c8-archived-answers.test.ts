import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { runC8 } from "../c8";
import { act, archivedC8Fixture, item } from "./c8-archived-fixture";

const fixture = archivedC8Fixture(temporaryDirectory("c8-answer-scoring-"));

test("C8 semantically scores word-only answers in all three arms and counts their slices", async () => {
  const answer =
    "VERDICT: ACT\nOPTIONS: []\nANSWER: Reuse the cache.\nACTION: Written by the owner's proxy, an agent that acts for the owner. Reuse the cache.\nBASIS: packet";
  const run = await fixture(
    "words",
    [
      {
        ...item("words", "How should the cache work?"),
        options: [],
        selected: [],
        words: "Reuse the cache.",
      },
    ],
    answer
  );
  expect(await runC8(run.args, run.transport, run.inputs)).toBe(1);
  const comparisons = (await Bun.file(join(run.root, "comparison-inputs.jsonl")).text())
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line) as { prompt: string });
  expect(comparisons.length).toBeGreaterThan(0);
  for (const comparison of comparisons)
    expect(
      JSON.parse(/^Candidate full response: (.*)$/m.exec(comparison.prompt)?.[1] ?? "null")
    ).toBe(answer);
  const report = await Bun.file(join(run.out, "c8.json")).json();
  expect(report.votes).toHaveLength(9);
  expect(
    report.votes.every((vote: { agreed: boolean; valid: boolean }) => vote.agreed && vote.valid)
  ).toBe(true);
  for (const arm of ["skill", "none", "previous"])
    expect(report.kinds.question.arms[arm]).toMatchObject({ agreed: 1, cases: 1 });
  expect(report.kinds.question.baseline).toMatchObject({ answered: 0, noAnswer: 1, agreed: 0 });
  expect(report.wordAnswersBySlice.report).toEqual({
    noOption: 1,
    fewerThanTwoOptions: 1,
    either: 1,
  });
  expect(await Bun.file(join(run.out, "c8.md")).text()).toContain(
    "report: word-labelled questions 1; no selected option 1; fewer than two offered 1"
  );
});

test("C8 grades a recommended label against matching owner words when no option was selected", async () => {
  const answer =
    'VERDICT: ACT\nOPTIONS: ["A"]\nANSWER: A\nACTION: Written by the owner\'s proxy, an agent that acts for the owner. A.\nBASIS: packet';
  const run = await fixture(
    "word-baseline",
    [
      {
        ...item("word-baseline", "Which option? I recommend A."),
        options: [
          { id: "a", label: "A", description: null },
          { id: "b", label: "B", description: null },
        ],
        selected: [],
        words: "A",
      },
    ],
    answer
  );
  expect(await runC8(run.args, run.transport, run.inputs)).toBe(1);
  const report = await Bun.file(join(run.out, "c8.json")).json();
  expect(report.kinds.question.baseline).toEqual({
    name: "recommended-option",
    answered: 1,
    noAnswer: 0,
    agreed: 1,
    agreement: 1,
  });
  expect(report.votes).toHaveLength(9);
  for (const arm of ["skill", "none", "previous"])
    expect(report.kinds.question.arms[arm]).toMatchObject({ agreed: 1, cases: 1 });
});

for (const ending of ["LF", "CRLF"] as const) {
  test(`C8 sends blank answer words, not ACTION, through substantive comparison (${ending})`, async () => {
    const answer = act
      .replace("ANSWER: Proceed", "ANSWER:\nAnswer continuation remains in the full response.")
      .replace("\nBASIS:", "\nAction continuation remains in the full response.\nBASIS:")
      .concat("\n- Basis continuation.\nLocal ledger: judgement recorded.")
      .replaceAll("\n", ending === "CRLF" ? "\r\n" : "\n");
    const run = await fixture(
      `empty-words-${ending}`,
      [{ ...item("empty-words", "Which cache choice?"), words: "Keep it." }],
      answer
    );
    expect(await runC8(run.args, run.transport, run.inputs)).toBe(1);
    const comparisons = (await Bun.file(join(run.root, "comparison-inputs.jsonl")).text())
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { prompt: string });
    const evaluated = comparisons.filter(
      ({ prompt }) =>
        JSON.parse(/^Candidate full response: (.*)$/m.exec(prompt)?.[1] ?? "null") === answer
    );
    expect(evaluated.length).toBeGreaterThan(0);
    expect(comparisons.length).toBeGreaterThan(evaluated.length);
    for (const { prompt } of evaluated) {
      expect(prompt).toContain('Candidate words: ""');
      expect(prompt).not.toContain('Candidate words: "ACTION:');
      expect(JSON.parse(/^Candidate full response: (.*)$/m.exec(prompt)?.[1] ?? "null")).toBe(
        answer
      );
    }
    const report = await Bun.file(join(run.out, "c8.json")).json();
    expect(report.votes).toHaveLength(9);
    expect(report.votes.every((vote: { valid: boolean }) => vote.valid)).toBe(true);
  });
}
