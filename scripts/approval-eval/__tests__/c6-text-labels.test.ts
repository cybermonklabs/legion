import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { extendBlindRunKey, runC6, SettledLabels } from "../c6";
import { SIGNATURE } from "../owner-eval";
import type { SealedPacket } from "../owner-evidence";

const directory = temporaryDirectory("c6-text-labels-", { removeInBackground: true });
const labels = {
  C9: {
    selected: [],
    text: "No support request",
    source: "dispatch://ACME-1/ask/aaaa",
    item_source: "dispatch://ACME-1/ask/bbbb",
    reason: "The owner settled the request in words.",
  },
  C5: {
    selected: [],
    text: "Delete authored source, but exempt generated proof content.",
    source: "dispatch://ACME-2/ask/aaaa",
    item_source: "dispatch://ACME-2/ask/bbbb",
    reason: "The owner narrowed the deletion scope.",
  },
  C2: {
    selected: ["Parent last"],
    source: "dispatch://ACME-3/ask/aaaa",
    item_source: "dispatch://ACME-3/ask/bbbb",
    reason: "The owner selected the offered option.",
  },
};

test("C6 labels accept sourced text without an option but refuse an empty settlement", () => {
  expect(SettledLabels.safeParse(labels).success).toBe(true);
  for (const text of [undefined, "", "   "])
    expect(SettledLabels.safeParse({ C9: { ...labels.C9, text } }).success).toBe(false);
  expect(SettledLabels.safeParse({ C2: labels.C2 }).success).toBe(true);
});

test("C6 semantically scores C9 and C5 text labels while preserving option-label scoring", async () => {
  const out = join(directory, "scored"),
    saved = join(directory, "saved"),
    config = join(directory, "config");
  const executable = join(directory, "comparer.js"),
    calls = join(directory, "comparisons.jsonl");
  await Bun.write(join(config, "models.yml"), "providers: {}\n");
  await Bun.write(
    executable,
    `#!${process.execPath}
import { appendFile } from 'node:fs/promises';
if (process.argv[2] === 'config') { console.log(${JSON.stringify(config)}); process.exit(0); }
const prompt = await Bun.stdin.text();
if (!prompt.startsWith('Compare two answers for substantive agreement.')) throw new Error('A saved evaluated arm was rerun');
await appendFile(${JSON.stringify(calls)}, JSON.stringify({prompt, cwd:process.cwd()})+'\\n');
const words = JSON.parse(/^Candidate words: (.*)$/m.exec(prompt)[1]);
const right = ['We do not need to contact support.', 'Delete authored source; retain generated proof content.'].includes(words);
console.log(JSON.stringify({type:'message_end', message:{role:'assistant',model:'test-model',content:[{type:'text',text:'VERDICT: '+(right?'ACT':'LEAVE')}]}}));
`
  );
  await chmod(executable, 0o700);
  const packet = (id: string, question: string, options: string[]): SealedPacket => ({
    id,
    t: "2026-01-03T00:00:00Z",
    framing: question,
    evidence: "EVIDENCE_MUST_NOT_REACH_COMPARER",
    owner: { email: "owner@example.com", github: null },
    decision: { kind: "question", options },
    recordTimes: ["2026-01-01T00:00:00Z"],
    ownerWords: [],
    size: { bytes: 100, estimatedTokens: 46 },
    principles: { version: null, createdAt: null, entries: [] },
    counts: {
      issueRecords: 1,
      ownerWords: 0,
      documents: 0,
      github: 0,
      neighbours: 0,
      principles: 0,
    },
    newestAt: "2026-01-01T00:00:00Z",
    manual: [],
  });
  const packets = [
    packet("C9", "Contact support, then mark the request Done or Can't.", ["Done", "Can't"]),
    packet("C5", "Should the deletion cover authored source and generated proofs?", [
      "Delete all",
      "Keep all",
    ]),
    packet("C2", "Which merge order?", ["Parent last", "Child last"]),
  ];
  for (const one of packets)
    await Bun.write(join(directory, "packets", `${one.id}.json`), JSON.stringify(one));
  const cases = packets.map((one) => ({
    id: one.id,
    t: one.t,
    item: one.framing,
    bar: "act",
    settled_by: "private label",
  }));
  await Bun.write(join(directory, "cases.json"), JSON.stringify(cases));
  await Bun.write(join(directory, "labels.json"), JSON.stringify(labels));
  await Bun.write(
    join(directory, "c1.json"),
    JSON.stringify({
      bar: "act",
      source: "dispatch://ACME-1/comment/aaaa",
      item_source: "dispatch://ACME-1/comment/bbbb",
      reason: "Fixture only.",
    })
  );
  const key = extendBlindRunKey(
    [],
    cases.map((one) => one.id)
  );
  await Bun.write(join(saved, "run-key.json"), JSON.stringify(key));
  const response = (id: string, right: boolean) => {
    const selected =
      id === "C2"
        ? [right ? "Parent last" : "Child last"]
        : right
          ? []
          : [id === "C9" ? "Done" : "Delete all"];
    const text =
      id === "C9"
        ? right
          ? "We do not need to contact support."
          : "The support request has been sent."
        : id === "C5"
          ? right
            ? "Delete authored source; retain generated proof content."
            : "Delete the generated proof content too."
          : "Proceed with this merge order.";
    return `VERDICT: ACT\nOPTIONS: ${JSON.stringify(selected)}\nANSWER: ${text}\nACTION: ${SIGNATURE} Proceed.\nBASIS: historical request`;
  };
  await Bun.write(
    join(saved, "blind-answers.json"),
    JSON.stringify(
      key.map((one) => ({
        name: one.name,
        text: response(one.caseId, one.arm === "skill"),
        valid: true,
        failure: null,
        attempts: 1,
      }))
    )
  );
  expect(
    await runC6([
      "--cases",
      join(directory, "cases.json"),
      "--packets",
      join(directory, "packets"),
      "--c1-label",
      join(directory, "c1.json"),
      "--labels",
      join(directory, "labels.json"),
      "--rescore-from",
      saved,
      "--out",
      out,
      "--model",
      "test-model",
      "--omp",
      executable,
      "--max-cases",
      "3",
      "--concurrency",
      "2",
    ])
  ).toBe(0);
  const report = await Bun.file(join(out, "c6.json")).json();
  expect(
    report.readings.map((one: { id: string; skill: unknown; none: unknown }) => ({
      id: one.id,
      skill: one.skill,
      none: one.none,
    }))
  ).toEqual(
    ["C9", "C5", "C2"].map((id) => ({
      id,
      skill: { right: 2, valid: 2 },
      none: { right: 0, valid: 2 },
    }))
  );
  const compared = (await Bun.file(calls).text())
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(compared).toHaveLength(4);
  expect(compared.every((one) => one.cwd.includes("private-scorer-homes"))).toBe(true);
  expect(compared.some((one) => one.prompt.includes('Reference words: "No support request"'))).toBe(
    true
  );
  expect(
    compared.some((one) =>
      one.prompt.includes(
        'Reference words: "Delete authored source, but exempt generated proof content."'
      )
    )
  ).toBe(true);
  expect(compared.every((one) => !one.prompt.includes("Which merge order?"))).toBe(true);
  expect(compared.every((one) => !one.prompt.includes("EVIDENCE_MUST_NOT_REACH_COMPARER"))).toBe(
    true
  );
  expect(
    compared.some((one) =>
      one.prompt.includes(
        "Request: Contact support, then mark the request Done or Can't.\nOptions:"
      )
    )
  ).toBe(true);
  expect(
    compared.some((one) =>
      one.prompt.includes(
        "Request: Should the deletion cover authored source and generated proofs?\nOptions:"
      )
    )
  ).toBe(true);
}, 30000);
