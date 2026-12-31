import assert from "node:assert/strict";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { runC6 } from "../c6";
import { fakeModel, guideArgs, runC6Proof, type Staged } from "./c6-staged-proof-fixture";

async function anExpiredCrashBecomesCannotJudge(staged: Staged) {
  const recover = join(staged.root, "allow-no-guide-model");
  await fakeModel(staged.omp, { crashUntil: recover });
  const { args, out } = await guideArgs(staged);
  assert.equal(await runC6(args), 2);
  const initial = await Bun.file(join(out, "c6.json")).json();
  assert.equal(initial.incomplete.length, 2);
  const firstFailedAt = new Date(Date.now() - 31 * 60_000).toISOString();
  for (const cell of initial.incomplete) {
    const path = join(out, "retry", `${cell.name}.json`);
    const saved = await Bun.file(path).json();
    saved.failures[0].firstFailedAt = firstFailedAt;
    await writeFile(path, JSON.stringify(saved));
  }
  assert.equal(await runC6(args), 2);
  const expired = await Bun.file(join(out, "c6.json")).json();
  assert.deepEqual(expired.invalid, []);
  assert.equal(expired.incomplete.length, 2);
  assert.equal(expired.faults.length, initial.faults.length + 2);
  for (const cell of expired.incomplete) {
    assert.equal(cell.outcome, "cannot_judge");
    assert.equal(cell.failures[0].firstFailedAt, firstFailedAt);
    const before = initial.incomplete.find((prior: { name: string }) => prior.name === cell.name);
    assert.ok(cell.failures[0].lastFailedAt >= before.failures[0].lastFailedAt);
    assert.match(cell.reason, /cannot_judge.*ended before completing judgement-1/i);
  }
  await writeFile(recover, "a committed terminal checkpoint is still incomplete");
  assert.equal(await runC6(args), 2);
  const resumed = await Bun.file(join(out, "c6.json")).json();
  assert.deepEqual(resumed.incomplete, expired.incomplete);
  assert.deepEqual(resumed.faults, expired.faults);
}

export function run() {
  return runC6Proof(
    "a persisted crash becomes cannot_judge after thirty minutes",
    anExpiredCrashBecomesCannotJudge
  );
}

if (import.meta.main) await run();
