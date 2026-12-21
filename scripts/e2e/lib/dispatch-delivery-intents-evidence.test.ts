import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

const scratch = temporaryDirectories("delivery-intents-evidence");
const script = join(import.meta.dir, "..", "dispatch-delivery-intents.sh");
const verdict = join(import.meta.dir, "run-verdict.sh");
const cleanup = scriptFunctions(script)("cleanup");

function finish(status: number, refuseDirectory = false) {
  const dir = scratch("run");
  const work = join(dir, "work");
  const output = join(dir, "evidence");
  mkdirSync(join(work, "logs"), { recursive: true });
  writeFileSync(join(work, "logs", "dispatch.log"), "the server's log\n");
  if (refuseDirectory) writeFileSync(output, "not a directory\n");
  const run = Bun.spawnSync([
    "bash",
    "-c",
    `set -euo pipefail
. "$1"
work=$2
DELIVERY_INTENTS_E2E_EVIDENCE_DIR=$3
listener_pid='' dispatch_keeper_pid='' dispatch_identity_issuer_pid='' nats_pid=''
base_tree='' database_created='' check=cases started=0
record_pid_file() { return 1; }
stop_pid() { :; }
${cleanup}
if [ "$4" -eq 0 ]; then run_end; fi
cleanup "$4"`,
    "bash",
    verdict,
    work,
    output,
    String(status),
  ]);
  return { code: run.exitCode, err: run.stderr.toString(), output };
}

test.each([0, 1])("keeps the server log when the run exits %i", (status) => {
  const run = finish(status);
  expect(run.code).toBe(status);
  expect(readFileSync(join(run.output, "dispatch.log"), "utf8")).toBe("the server's log\n");
});

test("fails a passing run when it cannot save the server log", () => {
  const run = finish(0, true);
  expect(run.code).toBe(1);
  expect(run.err).toContain("FAIL evidence: could not save the Dispatch server log");
});
