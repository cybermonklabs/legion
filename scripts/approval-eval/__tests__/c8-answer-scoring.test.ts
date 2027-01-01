import { expect, test } from "bun:test";
import { readdir } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { runC8 } from "../c8";
import { act, archivedC8Fixture, item } from "./c8-archived-fixture";

const fixture = archivedC8Fixture(temporaryDirectory("c8-answer-scoring-"));

test("C8 retries an UNKNOWN without a code notice and retains only request-valid cached votes", async () => {
  const run = await fixture("unknown", [
    {
      ...item("plain", "Keep the cache?"),
      decisionRequestedAt: "2026-01-03T00:00:00.000001Z",
      answeredAt: "2026-01-03T00:00:00.000002Z",
    },
    item("code", "Review src/cache.ts?"),
  ]);
  expect(await runC8(run.args, run.transport, run.inputs)).toBe(1);
  const report = await Bun.file(join(run.out, "c8.json")).json();
  const packets = await Bun.file(join(run.out, "packets.json")).json();
  expect(packets).toHaveLength(2);
  expect(
    packets.every(
      (one: { packet: string }) =>
        one.packet.includes("Pre-answer issue title") && !one.packet.includes("POST_CUT_")
    )
  ).toBe(true);
  const plain = report.votes.filter((vote: { caseId: string }) => vote.caseId === "sealed:plain");
  expect(plain).toHaveLength(9);
  expect(plain.every((vote: { unknown?: boolean }) => !vote.unknown)).toBe(true);
  expect(report.unknownByKindAndArm.question).toEqual({ skill: 3, none: 3, previous: 3 });
  const caches = await readdir(join(run.out, "judgements"));
  const answers = await Promise.all(
    caches.map((name) => Bun.file(join(run.out, "judgements", name, "answer.json")).json())
  );
  expect(
    answers
      .filter((answer) => answer.text.includes("VERDICT: ACT"))
      .map((answer) => answer.attempts)
  ).toEqual(Array(9).fill(2));
  const markdown = await Bun.file(join(run.out, "c8.md")).text();
  expect(markdown).toContain(
    "Common scored report cases: skill 1/1 = 1.000 (dropped 0) | none 1/1 = 1.000 (dropped 0) | previous 1/1 = 1.000 (dropped 0)"
  );
});

test("C8 records missing and unreadable question documents per case and still judges the readable case", async () => {
  const run = await fixture("documents", [
    item("missing", "Read dispatch://ACME-2/spec and choose."),
    item("unreadable", "Read dispatch://ACME-3/spec and choose."),
    item("image", "See dispatch://ACME-4/artifact/before@v1 and keep the cache?"),
    item("readable", "Keep the cache?"),
  ]);
  await run.source("/api/v1/issues/ACME-2/artifacts", []);
  await run.source("/api/v1/issues/ACME-3/artifacts", [
    { id: "doc", name: "spec.md", primary: true },
  ]);
  await run.source("/api/v1/artifacts/doc", {
    id: "doc",
    name: "spec.md",
    versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
  });
  await run.source("/api/v1/artifacts/doc/versions/1", {
    markdown: "Unreadable timestamp",
    created_at: "not-a-date",
  });
  await run.source("/api/v1/issues/ACME-4/artifacts/before", {
    id: "image",
    kind: "image",
    name: "before.png",
    versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
  });
  expect(await runC8(run.args, run.transport, run.inputs)).toBe(2);
  const report = await Bun.file(join(run.out, "c8.json")).json();
  expect(report.caseFaults).toHaveLength(2);
  expect(report.caseFaults.map((fault: { caseId: string }) => fault.caseId).sort()).toEqual([
    "sealed:missing",
    "sealed:unreadable",
  ]);
  expect(report.caseFaults.every((fault: { fault: string }) => /document/.test(fault.fault))).toBe(
    true
  );
  expect(report.votes).toHaveLength(18);
  expect(
    report.votes.filter((vote: { caseId: string }) => vote.caseId === "sealed:readable")
  ).toHaveLength(9);
  expect(
    report.votes.filter((vote: { caseId: string }) => vote.caseId === "sealed:image")
  ).toHaveLength(9);
  expect(report.passes).toBe(false);
  expect(report.kinds.question.arms.skill.cases).toBe(2);
  const markdown = await Bun.file(join(run.out, "c8.md")).text();
  expect(markdown).toContain("packet faults 2");
  expect(markdown).toContain("sealed:missing");
  expect(markdown).toContain("sealed:unreadable");
});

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

test("C8 sends blank answer words, not ACTION, through substantive comparison", async () => {
  const endings = ["LF", "CRLF"] as const;
  const runs = await Promise.all(
    endings.map(async (ending) => {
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
      const status = await runC8(run.args, run.transport, run.inputs);
      return { answer, run, status };
    })
  );
  for (const { answer, run, status } of runs) {
    expect(status).toBe(1);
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
  }
});
