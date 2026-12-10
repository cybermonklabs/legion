// The target process proof verification-results.ts runs after its own cases. This entry owns the
// run's setup and cleanup: the proof-owned work directory, the TGT project, the served selector
// schema's override and its restoration, and the removal of the executable stand-ins. Its parts:
// verification-results-target-rig.ts (the run's fixture, over -action.ts and -common.ts),
// -genuine.ts (the two genuine captures), -rows.ts (the target rows), -relay.ts (the selection
// relay's rows) and -configurations.ts (the configuration rows), run in that order.
import { mkdtempSync, rmSync } from "node:fs";
import { join, resolve } from "node:path";
import { capturedIdentity } from "../ci-target-results-compare";
import { proofRepository } from "./verification-results-actions";
import { type Proof, selectors } from "./verification-results-target-common";
import { runConfigurationRows } from "./verification-results-target-configurations";
import { runGenuineCases } from "./verification-results-target-genuine";
import { runRelayRows } from "./verification-results-target-relay";
import { createTargetRig } from "./verification-results-target-rig";
import { runTargetRows } from "./verification-results-target-rows";

export async function runTargetProcessProof(proof: Proof): Promise<void> {
  const root = resolve(import.meta.dir, "../../..");
  const fixtures = process.env.CI_TARGET_FIXTURES;
  const binary = process.env.VERIFICATION_RESULTS_E2E_CI_REPORT ?? "";
  const parent = process.env.VERIFICATION_RESULTS_E2E_WORK;
  if (!fixtures || !binary || !parent)
    throw new Error(
      "target proof needs its captured source, built ci-report and proof-owned work directory"
    );
  const work = mkdtempSync(join(parent, "target-process-"));
  const rig = createTargetRig(proof, { root, work, fixtures, binary });
  await proof.asPerson("POST", "/api/v1/projects", { key: "TGT", name: "Target process proof" });
  await proof.asSession("PUT", "/api/v1/projects/TGT/default-repository", {
    repo: proofRepository,
  });
  try {
    await selectors(proof, 17);
    await selectors(proof, 16);
    const captured = capturedIdentity(fixtures);
    await runGenuineCases(rig, captured);
    await runTargetRows(rig, captured.head);
    await runRelayRows(rig);
    await runConfigurationRows(rig);
  } finally {
    await selectors(proof, 17);
    // Remove executable stand-ins; the shell keeps the remaining evidence only on failure.
    rmSync(rig.fakes, { recursive: true, force: true });
  }
}
