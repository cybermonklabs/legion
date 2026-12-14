import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { expectNoMissingHelpers, nameMissingHelpers, scriptFunctions } from "./script-functions";

// Exercise the resolver's missing-fixture refusal through git's boundary, with no production
// prompt text or assertion of the historical revision's source spelling.
const script = join(import.meta.dir, "..", "merger-queued-conflict.sh");
const fn = scriptFunctions(script);
const lib = scriptFunctions(join(import.meta.dir, "live-daemon-proof.sh"));
const helperGuard = nameMissingHelpers(script);
const scratch = temporaryDirectories("merger-queued-conflict-base-test");

/** Runs queued_base in its arguments check with git refusing the fixture; the scratch root
 * contains no driver or prompt file. */
function queuedBase() {
  const root = scratch();
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
${helperGuard}
${lib("note")}
${lib("fail")}
${lib("refuse")}
git() {
  printf '%s\\n' "$*" >>"$SCRATCH_ROOT/git-calls"
  return 1
}
${fn("queued_base")}
root=$SCRATCH_ROOT check=arguments base_sha=fixture-commit
queued_base
echo "base_sha=$base_sha"`,
    ],
    { env: { ...process.env, SCRATCH_ROOT: root } }
  );
  const out = run.stdout.toString();
  const err = run.stderr.toString();
  expectNoMissingHelpers(out, err);
  return {
    code: run.exitCode,
    base: /^base_sha=(.*)$/m.exec(out)?.[1],
    calls: readFileSync(join(root, "git-calls"), "utf8").trimEnd().split("\n"),
  };
}

test("the merger base resolver refuses a missing fixture without another lookup", () => {
  const run = queuedBase();
  expect(run.code).toBe(2);
  expect(run.base).toBeUndefined();
  expect(run.calls).toHaveLength(1);
});
