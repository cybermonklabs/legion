import assert from "node:assert/strict";
import { join } from "node:path";
import { runC6 } from "../c6";
import { fakeModel, guideArgs, runC6Proof, type Staged } from "./c6-staged-proof-fixture";

async function invalidAttemptEndsCell(staged: Staged) {
  const marker = join(staged.root, "omitted-first-read");
  await fakeModel(staged.omp, { invalidMarker: marker });
  const { args, out } = await guideArgs({ ...staged, root: join(staged.root, "invalid-attempt") });
  const code = await runC6(args);
  assert.equal(await Bun.file(marker).text(), "omitted owner_proxy_instructions");
  const report = await Bun.file(join(out, "c6.json")).json();
  const attempts = await Bun.file(join(out, "staged-attempts.json")).json();
  assert.equal(attempts.historical.length, 3, "an invalid judgement is never retried into a score");
  assert.equal(
    code,
    0,
    "the two arms still differ after counting the invalid skill trial as wrong"
  );
  assert.equal(report.readings[0].skill.valid, 2);
  assert.equal(report.readings[0].none.valid, 2);
  assert.deepEqual(report.incomplete, []);
  assert.equal(report.invalid.length, 1);
  assert.equal(report.readings[0].skill.right, report.invalid[0].arm === "skill" ? 1 : 2);
  assert.match(report.invalid[0].reason, /required first read/);
  assert.equal(await runC6(args), 0, "resume retains this cell's terminal failure");
  const resumed = await Bun.file(join(out, "staged-attempts.json")).json();
  assert.deepEqual(resumed.historical, attempts.historical);
  assert.deepEqual(resumed.invalid, attempts.invalid);
}

export function run() {
  return runC6Proof(
    "an invalid attempt ends the cell and is preserved on resume",
    invalidAttemptEndsCell
  );
}

if (import.meta.main) await run();
