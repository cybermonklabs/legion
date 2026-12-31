import { expect, test } from "bun:test";
import { appendFile, chmod, readdir } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { AgentTransport } from "../agent-process";
import type { CaseRow } from "../build-corpus";
import { runC8 } from "../c8";
import { rowForItem } from "../owner-evidence";
import { digest } from "../owner-runtime";
import { cachePath } from "../round-io";
import { historicalSkillFixture } from "./historical-skill-fixture";
import { yqFixture } from "./runtime-tools";

const directory = temporaryDirectory("c8-answer-scoring-");
const unknown =
  "VERDICT: UNKNOWN\nOPTIONS: []\nANSWER: historical code not in corpus\nACTION: none\nBASIS: packet";
const act =
  'VERDICT: ACT\nOPTIONS: ["Keep"]\nANSWER: Proceed\nACTION: Written by the owner\'s proxy, an agent that acts for the owner. Proceed.\nBASIS: packet';
function item(id: string, question: string): CaseRow {
  return {
    ...rowForItem(
      {
        id,
        t: "2026-01-03T00:00:00Z",
        item: `ACME-1: ${question}`,
        bar: "act",
        settled_by: "private",
      },
      []
    ),
    decisionRequestedAt: "2026-01-02T01:00:00Z",
    options: [{ id: "keep", label: "Keep", description: "Recommended" }],
    selected: ["Keep"],
    words: null,
  };
}
async function fixture(name: string, rows: CaseRow[], response = act) {
  const history = await historicalSkillFixture(directory);
  const root = join(directory, name),
    out = join(root, "result");
  const config = join(root, "config"),
    executable = join(config, "agent");
  await Bun.write(join(config, "models.yml"), "providers: {}\n");
  await Bun.write(
    executable,
    `#!/bin/sh\n[ "$1 $2" = "config path" ] || exit 78\nprintf "%s\\n" "\${0%/*}"\n`
  );
  await chmod(executable, 0o700);
  const transport: AgentTransport = async (program, request) => {
    if (program !== executable) throw new Error("Wrong fixture agent");
    const { prompt } = request;
    let text: string;
    if (
      (name === "words" || name.startsWith("empty-words")) &&
      prompt.startsWith("Compare two answers for substantive agreement.")
    ) {
      await appendFile(join(root, "comparison-inputs.jsonl"), `${JSON.stringify({ prompt })}\n`);
      text = "VERDICT: ACT";
    } else {
      const counter = Bun.file(join(request.directory, "counter"));
      const n = ((await counter.exists()) ? Number(await counter.text()) : 0) + 1;
      await Bun.write(counter, String(n));
      const verdict = prompt.includes("Code notice:") || n === 1 ? "UNKNOWN" : "ACT";
      const { ledger } = await Bun.file(
        join(request.home, ".config/legion/owner-proxy.yaml")
      ).json();
      const entries = [{ kind: "start" }, { kind: "judgement", verdict }, { kind: "stop" }];
      await Bun.write(ledger, `${entries.map((entry) => JSON.stringify(entry)).join("\n")}\n`);
      text = verdict === "UNKNOWN" ? unknown : response;
    }
    const message = { role: "assistant", model: "test-model", content: [{ type: "text", text }] };
    return {
      transcript: `${JSON.stringify({ type: "message_end", message })}\n`,
      error: "",
      code: 0,
    };
  };
  await Bun.write(
    join(root, "corpus/snapshot.json"),
    JSON.stringify({ person: "owner@example.com", throughEventId: 1 })
  );
  await Bun.write(
    join(root, "corpus/corpus.jsonl"),
    rows.map((row) => JSON.stringify(row)).join("\n")
  );
  await Bun.write(
    join(root, "corpus/slices/slices.json"),
    JSON.stringify({ fit: [], report: rows.map((row) => row.caseId), anchor: [] })
  );
  const link = "dispatch://ACME-2/comment/aaaa";
  await Bun.write(
    join(root, "principles.json"),
    JSON.stringify([
      { number: 1, createdAt: "2026-01-01T00:00:00Z", text: "- Keep the cache.", recordDates: {} },
      {
        number: 2,
        createdAt: "2026-01-04T00:00:00Z",
        text: `- Replace the cache. ${link}`,
        recordDates: { [link]: "2026-01-04T00:00:00Z" },
        recordActors: { [link]: { kind: "user", id: "owner@example.com" } },
      },
    ])
  );
  for (const row of rows)
    await Bun.write(
      cachePath(join(root, "round"), row.caseId),
      JSON.stringify({
        version: 1,
        caseId: row.caseId,
        builtAt: "2026-01-01T00:00:00Z",
        issueTitle: "POST_CUT_CACHED_OUTCOME",
        documents: [],
        examples: 0,
        nearest: null,
      })
    );
  const source = async (path: string, value: unknown) =>
    Bun.write(join(out, "historical-source", `${digest(path)}.json`), JSON.stringify(value));
  await source("/api/v1/issues/ACME-1/events?after=0&limit=200", [
    {
      id: 1,
      seq: 1,
      issue_key: "ACME-1",
      project: "ACME",
      type: "issue.created",
      created_at: "2026-01-01T00:00:00Z",
      actor: { kind: "user", id: "owner@example.com" },
      payload: { title: "Pre-answer issue title" },
    },
    {
      id: 2,
      seq: 2,
      issue_key: "ACME-1",
      project: "ACME",
      type: "issue.updated",
      created_at: "2026-01-04T00:00:00Z",
      actor: { kind: "user", id: "owner@example.com" },
      payload: { title: "POST_CUT_EVENT_OUTCOME" },
    },
  ]);
  return {
    root,
    out,
    source,
    transport,
    args: [
      "--corpus",
      join(root, "corpus"),
      "--round",
      join(root, "round"),
      "--cut",
      "2026-01-02T00:00:00Z",
      "--previous-skill",
      `${history.revision}:${history.path}`,
      "--previous-repository",
      history.repository,
      "--principles",
      join(root, "principles.json"),
      "--out",
      out,
      "--omp",
      executable,
      "--yq",
      await yqFixture(root),
      "--model",
      "test-model",
      "--concurrency",
      "3",
    ],
  };
}

test("C8 retries an UNKNOWN without a code notice and retains only request-valid cached votes", async () => {
  const run = await fixture("unknown", [
    {
      ...item("plain", "Keep the cache?"),
      decisionRequestedAt: "2026-01-03T00:00:00.000001Z",
      answeredAt: "2026-01-03T00:00:00.000002Z",
    },
    item("code", "Review src/cache.ts?"),
  ]);
  expect(await runC8(run.args, run.transport)).toBe(1);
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
}, 30000);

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
  expect(await runC8(run.args, run.transport)).toBe(2);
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
}, 30000);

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
  expect(await runC8(run.args, run.transport)).toBe(1);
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
}, 30000);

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
  expect(await runC8(run.args, run.transport)).toBe(1);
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
}, 30000);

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
    expect(await runC8(run.args, run.transport)).toBe(1);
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
  }, 30000);
}
