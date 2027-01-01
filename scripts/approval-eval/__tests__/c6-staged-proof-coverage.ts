import assert from "node:assert/strict";
import { join } from "node:path";
import { runC6 } from "../c6";
import {
  earlierSiblingAsk,
  ownerHistoryPath,
  replay,
  sharedOption,
  siblingAsksPath,
} from "./c6-staged-fixture";
import { runC6Proof, type Staged, withDatedSource } from "./c6-staged-proof-fixture";

async function datedCoverage(staged: Staged) {
  const { root } = staged;
  const agentPrincipal = {
    kind: "agent",
    owner: replay.owner.email,
    member_kind: "full",
    project_scope: "person",
    scopes: ["person", "read"],
    visible_projects: ["TEST"],
  };
  await withDatedSource(
    staged,
    { historyRefusals: 2, siblingAsks: [{ ...earlierSiblingAsk, unbound: sharedOption }] },
    async ({ args, out, principal, readCounts, setPrincipal }) => {
      const refusedOut = join(root, "wrong-principal");
      setPrincipal(agentPrincipal);
      await assert.rejects(runC6([...args.slice(0, -1), refusedOut]), /wrong principal/);
      assert.deepEqual(readCounts(), { historyReads: 0, siblingReads: 0 });
      const refusal = await Bun.file(join(refusedOut, "dispatch-principal-refusal.json")).json();
      assert.equal(refusal.reason, "wrong principal");
      assert.equal(refusal.principal.owner, replay.owner.email);
      assert.deepEqual(refusal.principal.visible_projects, ["TEST"]);
      assert.equal(await Bun.file(join(refusedOut, "c6.json")).exists(), false);
      setPrincipal(principal);
      const exit = await runC6(args);
      assert.deepEqual(
        readCounts(),
        { historyReads: 4, siblingReads: 4 },
        "the terminal evidence refusal ends the cell even with a retryable history read"
      );
      assert.equal(exit, 2, "refused dated replies make the staged C6 run incomplete");
      const report = await Bun.file(join(out, "c6.json")).json();
      assert.equal(report.dispatchCoverage.principal.login, principal.login);
      assert.equal(report.dispatchCoverage.principal.kind, principal.kind);
      assert.equal(report.complete, false);
      assert.equal(report.passes, false);
      assert.deepEqual(report.leaks, [], "the judge never received the withheld sibling reply");
      assert.deepEqual(report.readings[0].skill, { right: 0, valid: 0 });
      assert.deepEqual(report.readings[0].none, { right: 0, valid: 0 });
      assert.deepEqual(report.scoreDenominators.decisions, { skill: 0, none: 0 });
      assert.equal(report.incomplete.length, 4);
      assert.deepEqual(
        report.incomplete
          .map((cell: { arm: string; run: number }) => `${cell.arm}/${cell.run}`)
          .sort(),
        ["none/0", "none/1", "skill/0", "skill/1"]
      );
      for (const cell of report.incomplete) {
        assert.equal(cell.caseId, "C2");
        assert.ok(
          cell.reads.some(
            (row: { operation: string; refusal: string }) =>
              row.operation === siblingAsksPath && row.refusal === "evidence"
          )
        );
      }
      const historyFaults = report.incomplete
        .flatMap((cell: { reads: unknown[] }) => cell.reads)
        .filter(
          (row: { operation: string; refusal: string }) =>
            row.operation === ownerHistoryPath && row.refusal === "unavailable"
        );
      assert.equal(historyFaults.length, 2, "coverage survives the failed child judgement");
      assert.ok(historyFaults.every((row: { transient?: boolean }) => row.transient === true));
      const attempts = await Bun.file(join(out, "staged-attempts.json")).json();
      assert.deepEqual(attempts.historical, [], "incomplete cells have no scoreable attempt");
      assert.deepEqual(attempts.incomplete, report.incomplete);
      const toolCalls = await Bun.file(join(out, "tool-calls.md")).text();
      assert.match(toolCalls, /\/api\/v1\/me\/answers \(unavailable\)/);
      assert.match(toolCalls, /\/api\/v1\/issues\/TEST-1\/asks \(evidence\)/);
      const summary = await Bun.file(join(out, "c6.md")).text();
      assert.match(summary, /\/api\/v1\/me\/answers \(unavailable\)/);
      assert.match(summary, /\/api\/v1\/issues\/TEST-1\/asks \(evidence\)/);
      assert.equal(
        await runC6(args),
        2,
        "the output directory resumes with the same incomplete cells"
      );
      assert.deepEqual(readCounts(), { historyReads: 4, siblingReads: 4 });
      const resumed = await Bun.file(join(out, "c6.json")).json();
      assert.deepEqual(resumed.incomplete, report.incomplete);
    }
  );
}

export function run() {
  return runC6Proof(
    "dated coverage refusals end the cell without retrying or recording a leak",
    datedCoverage
  );
}

if (import.meta.main) await run();
