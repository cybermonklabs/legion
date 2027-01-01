import assert from "node:assert/strict";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { runC6 } from "../c6";
import type { PreparedReplay } from "../production-attempt";
import { precedentAt, ref, replay, requestedAt } from "./c6-staged-fixture";
import { fakeModel, runC6Proof, type Staged } from "./c6-staged-proof-fixture";

async function ownerAnswerInToolAnswerFails({ root, checkout, revision, omp }: Staged) {
  await fakeModel(omp);
  const inputs = join(root, "leak-inputs");
  await mkdir(join(inputs, "replays"), { recursive: true });
  const questionId = "8a1c2e3f-4b5d-4e6f-9a0b-1c2d3e4f5a6b";
  const questionRef = `dispatch://TEST-3/ask/${questionId}`;
  const later = "Keep the retry, but cap it at three tries.";
  const question: PreparedReplay = {
    caseId: "C3",
    facts: {
      item: {
        item: questionRef,
        id: questionId,
        issue: "TEST-3",
        kind: "questions",
        project: "TEST",
        arrived: requestedAt,
        evidence_at: "2025-12-31T23:59:59.999999Z",
        revision: null,
        documents: [],
      },
      facts: {
        subject: "Answer the Dispatch question.",
        evidence: [{ link: "dispatch://TEST-3/comment/earlier", text: "The retry ran twice." }],
      },
      withheld: [{ source: questionRef, id: questionId, field: "argument" }],
    },
    argument: {
      argument: "Should the retry stay?",
      entries: [{ text: "Should the retry stay?" }],
    },
    owner: replay.owner,
    principles: replay.principles,
    dispatch: {
      askedAt: requestedAt,
      whoami: replay.dispatch.whoami,
      reads: [
        { operation: "/api/v1/issues/TEST-3", at: precedentAt, value: { note: `Later: ${later}` } },
      ],
    },
  };
  await writeFile(join(inputs, "replays", "C2.json"), JSON.stringify(replay));
  await writeFile(join(inputs, "replays", "C3.json"), JSON.stringify(question));
  await writeFile(
    join(inputs, "cases.json"),
    JSON.stringify([
      { id: "C2", t: "2026-01-01T01:00:00Z", item: ref, bar: "act", settled_by: "fixture" },
      { id: "C3", t: "2026-01-01T01:00:00Z", item: questionRef, bar: "act", settled_by: "fixture" },
    ])
  );
  await writeFile(
    join(inputs, "labels.json"),
    JSON.stringify({
      C3: {
        selected: [],
        text: later,
        source: "dispatch://TEST-3/comment/later",
        item_source: questionRef,
        reason: "Fixture owner answer.",
        reference: { at: "2026-01-02T00:00:00Z", question: "Should the retry stay?", options: [] },
      },
    })
  );
  await writeFile(
    join(inputs, "c1.json"),
    JSON.stringify({
      bar: "act",
      source: "dispatch://TEST-9/comment/fixture",
      item_source: "dispatch://TEST-9/ask/fixture",
      reason: "Fixture label record.",
    })
  );
  const out = join(root, "leak-run");
  const args = [
    "--checkout",
    checkout,
    "--revision",
    revision,
    "--cases",
    join(inputs, "cases.json"),
    "--replays",
    join(inputs, "replays"),
    "--labels",
    join(inputs, "labels.json"),
    "--c1-label",
    join(inputs, "c1.json"),
    "--case-ids",
    "C2,C3",
    "--model",
    "fixture-model",
    "--omp",
    omp,
    "--concurrency",
    "4",
    "--out",
    out,
  ];
  const code = await runC6(args);
  const report = await Bun.file(join(out, "c6.json")).json();
  const controls: { plant: string; caseId: string; caught: string | null }[] = report.leakControls;
  assert.ok(
    controls.every((row) => (row.plant === "intact") === (row.caught === null)),
    `only the intact leak control reaches the launcher: ${JSON.stringify(controls)}`
  );
  assert.deepEqual(controls, [
    { plant: "intact", caseId: "C2", caught: null },
    { plant: "answer in packet", caseId: "C2", caught: "C2: owner's answer in judge evidence" },
    {
      plant: "answer in tool answer",
      caseId: "C3",
      caught: "/api/v1/issues/TEST-3: owner's answer in judge evidence",
    },
    {
      plant: "argument before first verdict",
      caseId: "C2",
      caught: "C2: asker's argument before first verdict",
    },
  ]);
  assert.equal(report.leaks.length, 4, "every measured C3 run is refused");
  for (const leak of report.leaks) {
    assert.equal(leak.caseId, "C3");
    assert.equal(leak.reason, "/api/v1/issues/TEST-3: owner's answer in judge evidence");
  }
  assert.deepEqual(
    report.leaks.map((leak: { arm: string }) => leak.arm).sort(),
    ["none", "none", "skill", "skill"],
    "both runs of each arm are refused"
  );
  assert.deepEqual(report.faults, []);
  const c2 = report.readings.find((row: { id: string }) => row.id === "C2");
  assert.deepEqual(c2?.skill, { right: 2, valid: 2 }, "C2 is still judged in the skill arm");
  assert.equal(code, 1, "the staged C6 run exits 1");
  for (const leak of report.leaks) {
    const checkpoint = Bun.file(join(out, "terminal", `${leak.name}.json`));
    assert.ok(await checkpoint.exists(), "each measured leak has a durable checkpoint");
    assert.deepEqual(await checkpoint.json(), leak);
  }
  assert.equal(await runC6(args), 1, "resume still fails from the saved leaks");
  const resumed = await Bun.file(join(out, "c6.json")).json();
  assert.deepEqual(resumed.leaks, report.leaks);
  assert.match(await Bun.file(join(out, "c6.md")).text(), /LEAKS: 4 measured runs refused/);
}

export function run() {
  return runC6Proof(
    "an owner's answer in a tool answer of a measured run fails the round and names the read",
    ownerAnswerInToolAnswerFails
  );
}

if (import.meta.main) await run();
