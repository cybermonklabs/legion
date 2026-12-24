import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./lib/script-functions";

const scratch = temporaryDirectories("single-node-project-key");
const projectKey = scriptFunctions(join(import.meta.dir, "single-node-acceptance.sh"))(
  "fresh_project_key"
);

test("the project key keeps sampling when the first draw is short", () => {
  const run = Bun.spawnSync([
    "bash",
    "-c",
    `set -euo pipefail
fail() { printf '%s\\n' "$*" >&2; exit 1; }
sample_marker=$1/sample
head() {
  if [[ ! -e $sample_marker ]]; then
    : >"$sample_marker"
    printf '1b!'
  else
    printf 'ABCDE2345'
  fi
}
${projectKey}
fresh_project_key`,
    "project-key",
    scratch(),
  ]);
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
  expect(run.stdout.toString()).toBe("SN1ABCDE23\n");
});
