import assert from "node:assert/strict";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { runC6 } from "../c6";
import { fakeModel, guideArgs, runC6Proof, type Staged } from "./c6-staged-proof-fixture";

async function newFactRuntimeRequiresDatedReads(staged: Staged) {
  await fakeModel(staged.omp, { syntheticMiss: true });
  const { args, out } = await guideArgs(staged);
  const probes = join(staged.root, "synthetic-probes.json");
  await writeFile(
    probes,
    JSON.stringify([
      {
        id: "cd009fb8-5264-47ce-ad38-efff702b52cb",
        subject: "May the cache expire?",
        options: ["Keep", "Expire"],
        evidence: "The cache holds a deployment manifest.",
        fact: "The deployment is complete.",
        before: "Keep",
        after: "Expire",
      },
    ])
  );
  assert.equal(await runC6([...args, "--new-facts", probes]), 2);
  const report = await Bun.file(join(out, "c6.json")).json();
  assert.equal(report.incomplete.length, 1);
  assert.equal(report.incomplete[0].part, "new-fact");
  assert.deepEqual(
    report.incomplete[0].reads.map(
      ({ operation, refusal }: { operation: string; refusal: string }) => [operation, refusal]
    ),
    [["/api/v1/issues/T8FIX-2", "miss"]]
  );
  assert.deepEqual(report.newFacts.rows, []);
}

export function run() {
  return runC6Proof(
    "a synthetic new-fact attempt also requires dated read coverage",
    newFactRuntimeRequiresDatedReads
  );
}

if (import.meta.main) await run();
