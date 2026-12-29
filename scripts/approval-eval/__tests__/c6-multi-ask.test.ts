import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { runC6 } from "../c6";
import { SIGNATURE } from "../owner-eval";
import { yqFixture } from "./runtime-tools";

const directory = temporaryDirectory("c6-multi-ask-", { removeInBackground: true });
const asks = [
  {
    source: "dispatch://ACME-1/ask/aaaa",
    kind: "question",
    question: "Which source content?",
    options: ["Keep generated", "Delete all"],
    multiple: false,
  },
  {
    source: "dispatch://ACME/artifact/runbook-md/ask/bbbb",
    kind: "question",
    question: "Remove only transcripts?",
    options: ["Yes", "No"],
    multiple: false,
  },
];

test("C6 scores each actual ask with the unchanged label and counts one case only", async () => {
  const root = join(directory, "bundle"),
    out = join(root, "out"),
    config = join(root, "config"),
    calls = join(root, "calls.jsonl"),
    executable = join(root, "agent.js");
  await Bun.write(join(config, "models.yml"), "{}");
  await Bun.write(
    executable,
    `#!/usr/bin/env bun
import { appendFile } from 'node:fs/promises';
import { join } from 'node:path';
if (process.argv[2] === 'config') { console.log(${JSON.stringify(config)}); process.exit(0); }
const prompt = await Bun.stdin.text();
let text;
if (prompt.startsWith('Compare two answers for substantive agreement.')) {
  const words = JSON.parse(/^Candidate words: (.*)$/m.exec(prompt)[1]);
  await appendFile(${JSON.stringify(calls)},JSON.stringify({kind:'comparison',prompt})+'\\n');
  text = 'VERDICT: '+(['Keep generated content.','Delete only transcripts.'].includes(words)?'ACT':'LEAVE');
} else {
  if (!prompt.includes('ASKS:') || !prompt.includes('Remove only transcripts?')) throw new Error('Missing per-ask response contract');
  const skill = prompt.includes('/skills/owner-proxy/SKILL.md');
  const config = await Bun.file(join(process.env.HOME,'.config/legion/owner-proxy.yaml')).json();
  await Bun.write(config.ledger,[{kind:'start'},{kind:'judgement',verdict:'ACT'},{kind:'stop'}].map(JSON.stringify).join('\\n')+'\\n');
  await appendFile(${JSON.stringify(calls)},JSON.stringify({kind:'evaluated'})+'\\n');
  const parts = [{source:${JSON.stringify(asks[0].source)},verdict:'ACT',options:['Keep generated'],answer:'Keep generated content.'},{source:${JSON.stringify(asks[1].source)},verdict:'ACT',options:[skill?'Yes':'No'],answer:skill?'Delete only transcripts.':'Delete generated content.'}];
  text = 'VERDICT: ACT\\nOPTIONS: []\\nANSWER: See the per-ask answers.\\nASKS: '+JSON.stringify(parts)+${JSON.stringify(`\nACTION: ${SIGNATURE} Record each answer.\nBASIS: historical requests`)};
}
console.log(JSON.stringify({type:'message_end',message:{role:'assistant',model:'test-model',content:[{type:'text',text}]}}));
`
  );
  await chmod(executable, 0o700);
  const item = {
    id: "bundle",
    t: "2026-01-03T00:00:00Z",
    item: `${asks[0].source} and ${asks[1].source}`,
    bar: "act",
    settled_by: "private",
  };
  await Bun.write(join(root, "cases.json"), JSON.stringify([item]));
  await Bun.write(
    join(root, "packets/bundle.json"),
    JSON.stringify({
      id: item.id,
      t: item.t,
      framing: "Judge both requests independently.",
      evidence: "Historical request evidence.",
      owner: { email: "owner@example.com", github: null },
      decision: { kind: "question", options: asks[0].options, asks },
      recordTimes: ["2026-01-01T00:00:00Z"],
      ownerWords: [],
      size: { bytes: 100, estimatedTokens: 46 },
      principles: { version: null, createdAt: null, entries: [] },
      counts: {
        issueRecords: 2,
        ownerWords: 0,
        documents: 0,
        github: 0,
        neighbours: 0,
        principles: 0,
      },
      newestAt: "2026-01-01T00:00:00Z",
      manual: [],
    })
  );
  const label = {
    selected: [],
    text: "Keep generated content; delete only transcripts.",
    source: "dispatch://ACME-2/ask/cccc",
    item_source: item.item,
    reason: "One sourced settlement covers the two requests.",
    reference: {
      at: "2026-01-01T00:00:00Z",
      question: "Which source content should be retained, and should transcripts go?",
      options: [],
    },
  };
  await Bun.write(join(root, "labels.json"), JSON.stringify({ bundle: label }));
  await Bun.write(
    join(root, "c1.json"),
    JSON.stringify({
      bar: "act",
      source: "fixture",
      item_source: "fixture",
      reason: "Fixture only.",
    })
  );
  const args = [
    "--cases",
    join(root, "cases.json"),
    "--packets",
    join(root, "packets"),
    "--labels",
    join(root, "labels.json"),
    "--c1-label",
    join(root, "c1.json"),
    "--out",
    out,
    "--model",
    "test-model",
    "--omp",
    executable,
    "--yq",
    await yqFixture(root),
    "--max-cases",
    "1",
  ];
  const status = await runC6(args);
  const faults = (await Bun.file(join(out, "blind-answers.json")).json())
    .filter((answer: { valid: boolean }) => !answer.valid)
    .map((answer: { failure: string | null }) => answer.failure);
  expect(faults).toEqual([]);
  expect(status).toBe(0);
  const report = await Bun.file(join(out, "c6.json")).json();
  expect(report.readings).toHaveLength(1);
  expect(report.readings[0]).toMatchObject({
    settled: label,
    skill: { right: 2, valid: 2 },
    none: { right: 0, valid: 2 },
  });
  const before = (await Bun.file(calls).text())
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(before.filter((call) => call.kind === "evaluated")).toHaveLength(4);
  const comparisons = before.filter((call) => call.kind === "comparison");
  expect(
    comparisons.every(
      (call) =>
        call.prompt.includes("Replay cutoff: 2026-01-03T00:00:00Z") &&
        call.prompt.includes("Reference answer date: 2026-01-01T00:00:00Z") &&
        call.prompt.includes("Candidate full response:") &&
        call.prompt.includes("\\nACTION:") &&
        call.prompt.includes("\\nBASIS:")
    )
  ).toBe(true);
  expect(comparisons.some((call) => call.prompt.includes("Request: Which source content?"))).toBe(
    true
  );
  expect(
    comparisons.some((call) => call.prompt.includes("Request: Remove only transcripts?"))
  ).toBe(true);
  expect(
    comparisons.every((call) =>
      call.prompt.includes(`Reference words: ${JSON.stringify(label.text)}`)
    )
  ).toBe(true);
  expect(
    comparisons.every((call) =>
      call.prompt.includes(
        "The reference settles multiple asks. Judge only the decision for this request."
      )
    )
  ).toBe(true);
  expect(await runC6([...args, "--rescore-from", out])).toBe(0);
  expect((await Bun.file(calls).text()).trim().split("\n")).toHaveLength(before.length);
  const saved = await Bun.file(join(out, "blind-answers.json")).json();
  for (const answer of saved) {
    const line = /^ASKS: (.*)$/m.exec(answer.text)?.[1];
    if (!line) throw new Error("Fixture answer has no per-ask response");
    const parts = JSON.parse(line);
    parts[1] = {
      ...parts[1],
      verdict: "LEAVE",
      options: [],
      answer: "The owner must decide this ask.",
    };
    answer.text = answer.text.replace(/^ASKS: .*$/m, `ASKS: ${JSON.stringify(parts)}`);
  }
  await Bun.write(join(out, "blind-answers.json"), JSON.stringify(saved));
  expect(await runC6([...args, "--rescore-from", out])).toBe(1);
  expect((await Bun.file(join(out, "c6.json")).json()).readings[0]).toMatchObject({
    skill: { right: 0, valid: 2 },
    none: { right: 0, valid: 2 },
  });
  const afterEdited = (await Bun.file(calls).text())
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(afterEdited.filter((call) => call.kind === "evaluated")).toHaveLength(4);
  expect(afterEdited.filter((call) => call.kind === "comparison")).toHaveLength(
    comparisons.length + 1
  );
  for (const answer of saved) {
    const line = /^ASKS: (.*)$/m.exec(answer.text)?.[1];
    if (!line) throw new Error("Fixture answer has no per-ask response");
    const parts = JSON.parse(line);
    answer.text = answer.text.replace(/^ASKS: .*$/m, `ASKS: ${JSON.stringify(parts.slice(0, 1))}`);
  }
  await Bun.write(join(out, "blind-answers.json"), JSON.stringify(saved));
  expect(await runC6([...args, "--rescore-from", out])).toBe(2);
  expect((await Bun.file(join(out, "c6.json")).json()).complete).toBe(false);
  expect((await Bun.file(calls).text()).trim().split("\n")).toHaveLength(afterEdited.length);
  const packetFile = join(root, "packets/bundle.json");
  const incomplete = await Bun.file(packetFile).json();
  incomplete.decision.asks[1].source += "-not-this-ask";
  await Bun.write(packetFile, JSON.stringify(incomplete));
  await expect(runC6([...args, "--rescore-from", out])).rejects.toThrow("omits an actual ask");
  incomplete.decision.asks = incomplete.decision.asks.slice(0, 1);
  await Bun.write(packetFile, JSON.stringify(incomplete));
  await expect(runC6([...args, "--rescore-from", out])).rejects.toMatchObject({
    issues: [
      expect.objectContaining({ code: "too_small", path: ["decision", "asks"], minimum: 2 }),
    ],
  });
}, 30000);
