import assert from "node:assert/strict";
import { join } from "node:path";
import { runC6 } from "../c6";
import { ownerHistoryPath } from "./c6-staged-fixture";
import { runC6Proof, type Staged, withDatedSource } from "./c6-staged-proof-fixture";

async function datedTransientRead(staged: Staged) {
  await withDatedSource(
    staged,
    { historyRefusals: 1, siblingAsks: [] },
    async ({ args, out, readCounts }) => {
      assert.equal(await runC6(args), 0);
      assert.deepEqual(
        readCounts(),
        { historyReads: 9, siblingReads: 9 },
        "four scored cells read in both stages, plus the failed first-stage reads"
      );
      const recovered = await Bun.file(join(out, "staged-attempts.json")).json();
      assert.equal(recovered.historical.length, 4);
      assert.deepEqual(recovered.incomplete, []);
      const retries = (await Bun.file(join(out, "faults.jsonl")).text())
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      assert.equal(retries.length, 1);
      assert.equal(retries[0].retry, true);
      assert.equal(retries[0].reads[0].operation, ownerHistoryPath);
      assert.equal(retries[0].reads[0].transient, true);
      assert.match(retries[0].reads[0].refused, /HTTP 403/);
      const saved = await Bun.file(join(out, "retry", `${retries[0].name}.json`)).json();
      assert.deepEqual(saved.failures, [], "the repeated history read retires its failure");
    }
  );
}

export function run() {
  return runC6Proof(
    "a staged C6 attempt retries a transient failure and serves the failed read",
    datedTransientRead
  );
}

if (import.meta.main) await run();
