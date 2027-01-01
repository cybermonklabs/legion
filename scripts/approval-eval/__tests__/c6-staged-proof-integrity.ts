import assert from "node:assert/strict";
import { join } from "node:path";
import { runC6 } from "../c6";
import { fakeModel, guideArgs, runC6Proof, type Staged } from "./c6-staged-proof-fixture";

async function integrityFailsWithoutScoring(staged: Staged) {
  await fakeModel(staged.omp, { corruptRead: true });
  const { args, out } = await guideArgs(staged);
  assert.equal(await runC6(args), 1);
  const report = await Bun.file(join(out, "c6.json")).json();
  assert.equal(report.complete, false);
  assert.deepEqual(report.invalid, []);
  assert.deepEqual(report.leaks, []);
  assert.deepEqual(report.readings[0].skill, { right: 0, valid: 0 });
  assert.deepEqual(report.readings[0].none, { right: 0, valid: 0 });
  assert.equal(report.integrity.length, 4);
  for (const cell of report.integrity) {
    assert.match(cell.reason, /owner_proxy_facts: undated judge tool read/);
    assert.deepEqual(await Bun.file(join(out, "terminal", `${cell.name}.json`)).json(), cell);
  }
}

export function run() {
  return runC6Proof(
    "a read integrity error fails C6 without scoring a verdict",
    integrityFailsWithoutScoring
  );
}

if (import.meta.main) await run();
