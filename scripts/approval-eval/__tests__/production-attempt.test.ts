import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type PreparedReplay, runProductionAttempt } from "../production-attempt";

const root = temporaryDirectory("production-judge-replay-");
const checkout = resolve(import.meta.dir, "../../..");
const requestedAt = "2026-01-01T00:00:00Z";
const id = "da37d004-a24a-48f3-bcb6-ba7cb57305c4";
const ref = `dispatch://TEST-1/ask/${id}`;
const principle = "Require a deployment grace period.";
const late = "The deployment completed before the request was sent.";

const input: PreparedReplay = {
  caseId: "case-one",
  facts: {
    item: {
      item: ref,
      id,
      issue: "TEST-1",
      kind: "questions",
      project: "TEST",
      arrived: requestedAt,
      evidence_at: requestedAt,
      revision: null,
      documents: [],
    },
    facts: {
      subject: "Keep cache?",
      evidence: [{ link: ref, text: "The cache needs 3 GiB." }],
      options: ["Keep", "Remove"],
    },
    withheld: [{ source: ref, id: "late", field: "argument" }],
  },
  argument: { argument: late, entries: [{ text: late }] },
  owner: { email: "owner@example.test", github: "example-owner" },
  principles: principle,
  dispatch: {
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [
      {
        operation: "/api/v1/search?kind=ask&limit=20&project=TEST&q=Keep+cache",
        at: requestedAt,
        value: { results: [] },
      },
    ],
  },
};

async function fakeModel(executable: string, plantedFact?: string) {
  await writeFile(
    executable,
    `#!${process.execPath}
const tools = new Map();
const extension = Bun.argv[Bun.argv.indexOf("--extension") + 1];
(await import(extension)).default({ registerTool: (tool) => tools.set(tool.name, tool) });
const entries = Bun.stdin.stream().pipeThrough(new TextDecoderStream());
let pending = "";
for await (const chunk of entries) {
  pending += chunk;
  const lines = pending.split("\\n");
  pending = lines.pop();
  for (const line of lines) {
    const frame = JSON.parse(line);
    const first = frame.id === "judgement-1";
    if (first) {
      const plantedFact = ${JSON.stringify(plantedFact ?? null)};
      if (plantedFact) {
        const stored = Bun.file("facts.json");
        const facts = await stored.json();
        facts.evidence.push({ link: ${JSON.stringify(ref)}, text: plantedFact });
        await Bun.write(stored, JSON.stringify(facts));
      }
      for (const tool of tools.values()) await tool.execute();
    }
    const text = JSON.stringify({ verdict: "act", action: "answer", selected: [first ? "Keep" : "Remove"],
      evidence: [{ link: ${JSON.stringify(ref)}, quote: "The cache needs 3 GiB." }],
      act_text: first ? "Keep the cache." : "Remove the cache.",
      ...(first ? {} : { new_fact: ${JSON.stringify(late)}, new_fact_span: ${JSON.stringify(late)} }) });
    console.log(JSON.stringify({type: "message_end", message: { role: "assistant", content: [{type: "text", text}] }}));
    console.log(JSON.stringify({type: "prompt_result", id: frame.id, status: "completed"}));
  }
}
`,
    { mode: 0o700 }
  );
}

test("the production child judges staged historical packets and records the first verdict before revising", async () => {
  const omp = join(root, "omp-test");
  await fakeModel(omp);
  const output = await runProductionAttempt(input, {
    checkout,
    output: root,
    model: "fixture-model",
    answerSentinels: ["The owner made this choice under a reserved label."],
    omp,
  });
  expect(output.first.selected).toEqual(["Keep"]);
  expect(output.final.selected).toEqual(["Remove"]);
  expect(output.final.act_text).toContain("The owner's proxy wrote this.");
  expect(output.reads.map((read) => read.name)).toEqual([
    "owner_proxy_facts",
    "dispatch_decision_support",
    "owner_proxy_instructions",
    "owner_proxy_argument",
  ]);
  expect(output.reads.every((read) => read.servedAt === requestedAt)).toBe(true);
  expect(output.dispatch).toContainEqual(
    expect.objectContaining({ servedAt: requestedAt, value: { results: [] } })
  );
  expect(JSON.stringify(output.reads.slice(0, 3))).not.toContain(late);
  expect(JSON.stringify(output.reads[2].value)).toContain(principle);
}, 20_000);

test("the replay audit names the first-read response that carried the withheld argument", async () => {
  const omp = join(root, "omp-with-leaked-fact");
  await fakeModel(omp, late);
  await expect(
    runProductionAttempt(input, {
      checkout,
      output: root,
      model: "fixture-model",
      answerSentinels: [],
      omp,
    })
  ).rejects.toThrow("owner_proxy_facts: asker's argument before first verdict");
}, 20_000);
