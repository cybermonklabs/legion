import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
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

test("the single-node acceptance prerequisites can run without Docker", () => {
  const script = readFileSync(join(import.meta.dir, "single-node-acceptance.sh"), "utf8");
  const prerequisites = /^for tool in .*?^if \[ "\$model_route" = key-file \]; then$/ms.exec(
    script
  );
  if (!prerequisites) throw new Error("could not find the driver's tool checks");
  const toolChecks = prerequisites[0].slice(0, prerequisites[0].lastIndexOf("\n"));
  const run = Bun.spawnSync([
    "bash",
    "-c",
    `set -eu
fail() { printf '%s\\n' "$*" >&2; exit 1; }
command() {
  case "$2" in
    docker) return 1 ;;
    *) return 0 ;;
  esac
}
require_postgres() { :; }
${toolChecks}
printf '%s\\n' 'tool checks passed'`,
  ]);
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
  expect(run.stdout.toString()).toBe("tool checks passed\n");
});
