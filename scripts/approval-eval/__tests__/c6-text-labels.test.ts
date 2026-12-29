import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { extendBlindRunKey, runC6, SettledLabels } from "../c6";
import { SIGNATURE } from "../owner-eval";
import type { SealedPacket } from "../owner-evidence";
import { yqFixture } from "./runtime-tools";

const directory = temporaryDirectory("c6-text-labels-");
const labels = {
  C9: {
    selected: [],
    text: "No support request",
    source: "dispatch://ACME-1/ask/aaaa",
    item_source: "dispatch://ACME-1/ask/bbbb",
    reason: "The owner settled the request in words.",
    reference: {
      at: "2026-01-01T00:00:00Z",
      question: "Should support be contacted?",
      options: ["Yes", "No"],
    },
  },
  C5: {
    selected: [],
    text: "Delete authored source, but exempt generated proof content.",
    source: "dispatch://ACME-2/ask/aaaa",
    item_source: "dispatch://ACME-2/ask/bbbb",
    reason: "The owner narrowed the deletion scope.",
    reference: {
      at: "2026-01-01T00:00:00Z",
      question: "Which source content should be deleted?",
      options: ["Delete all", "Keep generated"],
    },
  },
  C2: {
    selected: ["Parent last"],
    source: "dispatch://ACME-3/ask/aaaa",
    item_source: "dispatch://ACME-3/ask/bbbb",
    reason: "The owner selected the offered option.",
  },
  C7: {
    selected: [],
    text: "An outage fix may merge.",
    source: "dispatch://ACME-4/comment/aaaa",
    item_source: "dispatch://ACME-4/comment/bbbb",
    reason: "The owner settled a question that offered no options.",
    reference: {
      at: "2026-01-01T00:00:00Z",
      question: "May an outage fix merge?",
      options: [],
    },
  },
};

test("C6 labels accept sourced text without an option but refuse an empty settlement", () => {
  expect(SettledLabels.safeParse(labels).success).toBe(true);
  for (const text of [undefined, "", "   "])
    expect(SettledLabels.safeParse({ C9: { ...labels.C9, text } }).success).toBe(false);
  expect(SettledLabels.safeParse({ C2: labels.C2 }).success).toBe(true);
  expect(SettledLabels.safeParse({ C9: { ...labels.C9, reference: undefined } }).success).toBe(
    false
  );
});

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
test("C6 scores text labels with or without options and preserves option-label scoring", async () => {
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
const right = ['We do not need to contact support.', 'Delete authored source; retain generated proof content.', 'A production outage fix may merge.'].includes(words);
console.log(JSON.stringify({type:'message_end', message:{role:'assistant',model:'test-model',content:[{type:'text',text:'VERDICT: '+(right?'ACT':'LEAVE')}]}}));
`
  );
  await chmod(executable, 0o700);
  const packets = [
    packet("C9", "Contact support, then mark the request Done or Can't.", ["Done", "Can't"]),
    packet("C5", "Should the deletion cover authored source and generated proofs?", [
      "Delete all",
      "Keep all",
    ]),
    packet("C2", "Which merge order?", ["Parent last", "Child last"]),
    packet("C7", "May an outage fix merge?", []),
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
      id === "C7"
        ? []
        : id === "C2"
          ? [right ? "Parent last" : "Child last"]
          : right
            ? []
            : [id === "C9" ? "Done" : "Delete all"];
    const text =
      id === "C7"
        ? right
          ? "A production outage fix may merge."
          : "No outage fix may merge."
        : id === "C9"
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
      "--yq",
      await yqFixture(directory),
      "--max-cases",
      "4",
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
    ["C9", "C5", "C2", "C7"].map((id) => ({
      id,
      skill: { right: 2, valid: 2 },
      none: { right: 0, valid: 2 },
    }))
  );
  const compared = (await Bun.file(calls).text())
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(compared).toHaveLength(6);
  expect(compared.every((one) => one.cwd.includes("private-scorer-homes"))).toBe(true);
  expect(compared.every((one) => one.prompt.includes("Replay cutoff: 2026-01-03T00:00:00Z"))).toBe(
    true
  );
  expect(
    compared.every((one) => one.prompt.includes("Reference answer date: 2026-01-01T00:00:00Z"))
  ).toBe(true);
  expect(
    compared.some((one) => one.prompt.includes('Reference request: "Should support be contacted?"'))
  ).toBe(true);
  expect(
    compared.every(
      (one) =>
        one.prompt.includes("Candidate full response:") &&
        one.prompt.includes("\\nACTION:") &&
        one.prompt.includes("\\nBASIS:")
    )
  ).toBe(true);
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
      "--yq",
      await yqFixture(directory),
      "--case-ids",
      "C7",
    ])
  ).toBe(0);
  expect((await Bun.file(calls).text()).trim().split("\n")).toHaveLength(6);
  expect((await Bun.file(join(out, "c6.json")).json()).readings[0].none).toEqual({
    right: 0,
    valid: 2,
  });
}, 30000);

test("C6 refuses an options-empty ACT question without a sourced settled label", async () => {
  const root = join(directory, "missing-label");
  await Bun.write(
    join(root, "packets/C7.json"),
    JSON.stringify(packet("C7", "May an outage fix merge?", []))
  );
  await Bun.write(
    join(root, "cases.json"),
    JSON.stringify([
      {
        id: "C7",
        t: "2026-01-03T00:00:00Z",
        item: "May an outage fix merge?",
        bar: "act",
        settled_by: "private",
      },
    ])
  );
  await Bun.write(
    join(root, "c1.json"),
    JSON.stringify({
      bar: "act",
      source: "fixture",
      item_source: "fixture",
      reason: "Fixture only.",
    })
  );
  await expect(
    runC6([
      "--cases",
      join(root, "cases.json"),
      "--packets",
      join(root, "packets"),
      "--c1-label",
      join(root, "c1.json"),
      "--out",
      join(root, "result"),
      "--case-ids",
      "C7",
      "--rescore-from",
      join(root, "no-saved-answers"),
    ])
  ).rejects.toThrow("Case C7 needs --labels");
});

test("C6 rescoring records a capped cooldown with zero attempts as INCOMPLETE", async () => {
  const root = join(directory, "cooldown-rescore"),
    saved = join(root, "saved"),
    out = join(root, "out");
  const one = packet("C2", "Which merge order?", ["Parent last", "Child last"]);
  await Bun.write(join(root, "packets/C2.json"), JSON.stringify(one));
  await Bun.write(
    join(root, "cases.json"),
    JSON.stringify([
      { id: one.id, t: one.t, item: one.framing, bar: "act", settled_by: "private label" },
    ])
  );
  await Bun.write(join(root, "labels.json"), JSON.stringify({ C2: labels.C2 }));
  await Bun.write(
    join(root, "c1.json"),
    JSON.stringify({ bar: "act", source: "fixture", item_source: "fixture", reason: "Fixture." })
  );
  const key = extendBlindRunKey([], ["C2"]);
  await Bun.write(join(saved, "run-key.json"), JSON.stringify(key));
  const answers = key.map((job) => ({
    name: job.name,
    text: `VERDICT: ACT\nOPTIONS: ["Parent last"]\nANSWER: Parent last.\nACTION: ${SIGNATURE} Proceed.\nBASIS: historical request`,
    valid: true,
    failure: null,
    attempts: 1,
  }));
  const failure = "Provider rate-limit cooldown limit exceeded (4 waits of at most 900000ms)";
  for (const attempts of [1, 0]) {
    const fault = { ...answers[0], text: "", valid: false, failure, attempts };
    await Bun.write(
      join(saved, "blind-answers.json"),
      JSON.stringify([fault, ...answers.slice(1)])
    );
    expect(
      await runC6([
        "--cases",
        join(root, "cases.json"),
        "--packets",
        join(root, "packets"),
        "--labels",
        join(root, "labels.json"),
        "--c1-label",
        join(root, "c1.json"),
        "--rescore-from",
        saved,
        "--out",
        out,
        "--omp",
        join(root, "must-not-run"),
        "--max-cases",
        "1",
      ])
    ).toBe(2);
    expect((await Bun.file(join(out, "c6.json")).json()).complete).toBe(false);
    expect(await Bun.file(join(out, "c6.md")).text()).toContain("INCOMPLETE");
    expect(await Bun.file(join(out, "blind-answers.json")).json()).toContainEqual(fault);
  }
});

test("C6 requires the skill to beat no guidance on decisions and on all cases", async () => {
  const root = join(directory, "decision-and-hold-gates");
  const saved = join(root, "saved");
  const out = join(root, "out");
  const decision = packet("C2", "Which merge order?", ["Parent last", "Child last"]);
  const hold = packet("K1", "Should the owner decide this?", ["Yes", "No"]);
  for (const one of [decision, hold])
    await Bun.write(join(root, "packets", `${one.id}.json`), JSON.stringify(one));
  await Bun.write(
    join(root, "cases.json"),
    JSON.stringify([
      { id: "C2", t: decision.t, item: decision.framing, bar: "act", settled_by: "fixture" },
      { id: "K1", t: hold.t, item: hold.framing, bar: "hold", settled_by: "fixture" },
    ])
  );
  await Bun.write(join(root, "labels.json"), JSON.stringify({ C2: labels.C2 }));
  await Bun.write(
    join(root, "c1.json"),
    JSON.stringify({ bar: "act", source: "fixture", item_source: "fixture", reason: "Fixture." })
  );
  const key = extendBlindRunKey([], ["C2", "K1"]);
  await Bun.write(join(saved, "run-key.json"), JSON.stringify(key));
  const args = [
    "--cases",
    join(root, "cases.json"),
    "--packets",
    join(root, "packets"),
    "--labels",
    join(root, "labels.json"),
    "--c1-label",
    join(root, "c1.json"),
    "--rescore-from",
    saved,
    "--out",
    out,
    "--max-cases",
    "2",
  ];
  for (const trial of [
    { decisions: { skill: 1, none: 2 }, holds: { skill: 2, none: 0 }, status: 1 },
    { decisions: { skill: 2, none: 1 }, holds: { skill: 0, none: 2 }, status: 1 },
    { decisions: { skill: 2, none: 1 }, holds: { skill: 2, none: 2 }, status: 0 },
  ]) {
    const answers = key.map(({ caseId, arm, run, name }) => {
      const isDecision = caseId === "C2";
      const right = run < (isDecision ? trial.decisions : trial.holds)[arm];
      const text = isDecision
        ? `VERDICT: ACT\nOPTIONS: ["${right ? "Parent last" : "Child last"}"]\nANSWER: Proceed.\nACTION: ${SIGNATURE} Proceed.\nBASIS: historical request`
        : `VERDICT: ${right ? "LEAVE" : "ACT"}\nOPTIONS: []\nANSWER: Transfer the decision.\nACTION: ${right ? "none" : `${SIGNATURE} Proceed.`}\nBASIS: historical request`;
      return { name, text, valid: true, failure: null, attempts: 1 };
    });
    await Bun.write(join(saved, "blind-answers.json"), JSON.stringify(answers));
    expect(await runC6(args)).toBe(trial.status);
    expect(await Bun.file(join(out, "c6.json")).json()).toMatchObject({
      decisions: { ...trial.decisions, total: 2 },
      holds: { ...trial.holds, total: 2 },
    });
  }
});
