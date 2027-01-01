import assert from "node:assert/strict";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { runC6 } from "../c6";
import { fakeModel, guideArgs, runC6Proof, type Staged } from "./c6-staged-proof-fixture";

async function aCrashedNoGuideArmCannotTurnATieIntoAPass(staged: Staged) {
  const recover = join(staged.root, "allow-no-guide-model");
  await fakeModel(staged.omp, { crashUntil: recover });
  const { args, out } = await guideArgs(staged);
  assert.equal(await runC6(args), 2, "a killed model leaves the invocation incomplete");
  const report = await Bun.file(join(out, "c6.json")).json();
  assert.equal(report.complete, false);
  assert.equal(report.passes, false);
  assert.deepEqual(report.invalid, []);
  assert.deepEqual(report.readings[0].skill, { right: 2, valid: 2 });
  assert.deepEqual(report.readings[0].none, { right: 0, valid: 0 });
  assert.equal(report.incomplete.length, 2);
  for (const cell of report.incomplete) {
    assert.equal(cell.arm, "none");
    assert.equal(cell.outcome, "retry");
    assert.match(cell.reason, /ended before completing judgement-1/i);
    const faults = report.faults.filter((fault: { name: string }) => fault.name === cell.name);
    assert.deepEqual(
      faults.map((fault: { try: number }) => fault.try),
      [1, 2, 3]
    );
    const saved = await Bun.file(join(out, "retry", `${cell.name}.json`)).json();
    assert.equal(saved.failures[0].firstFailedAt, faults[0].at);
    assert.equal(saved.failures[0].lastFailedAt, faults[2].at);
    assert.equal(await Bun.file(join(out, "terminal", `${cell.name}.json`)).exists(), false);
  }
  await writeFile(recover, "allow the original no-guidance cells to finish");
  assert.equal(await runC6(args), 1, "without the crash both arms tie and C6 fails");
  const resumed = await Bun.file(join(out, "c6.json")).json();
  assert.equal(resumed.complete, true);
  assert.deepEqual(resumed.incomplete, []);
  assert.deepEqual(resumed.invalid, []);
  assert.deepEqual(resumed.readings[0].none, { right: 2, valid: 2 });
  assert.deepEqual(resumed.decisions, { skill: 2, none: 2, total: 2 });
  for (const { name } of report.incomplete) {
    const saved = await Bun.file(join(out, "retry", `${name}.json`)).json();
    assert.deepEqual(saved.failures, []);
  }
}

export function run() {
  return runC6Proof(
    "a no-guidance model crash cannot turn a tie into a pass",
    aCrashedNoGuideArmCannotTurnATieIntoAPass
  );
}

if (import.meta.main) await run();
