import { beforeAll } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// The harness of lib/workflow.sh's tests. A run is a bash that takes the stage scripts' shell
// options, ERR trap and check helpers, sources the lib for the smoke repository, then runs the
// test's script, with a fake gh of the test file's own first on PATH. A script that can reach
// fail or the ERR trap sets `check`, the check they name. Each run has a fresh work directory
// ($work) and a log of its own for the fake's calls ($FAKE_GH_LOG).
const lib = join(import.meta.dir, "workflow.sh");
const prelude = `set -Eeuo pipefail
note() { printf '   %s\\n' "$*"; }
fail() { printf 'FAIL %s: %s\\n' "$check" "$*" >&2; exit 1; }
trap 'printf "FAIL %s: line %s exited %s: %s\\n" "$check" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
repo=sjawhar/legion-smoke project=S3TEST
. "$LIB"
`;

export type WorkflowRun = {
  status: number;
  stdout: string;
  stderr: string;
  /** The fake gh's log, one line a call. */
  calls: string[];
};

/** workflowHarness writes GH, the fake gh's script, into a fresh directory named for PREFIX
 *  before the file's tests, and returns the function that runs a script under it, with ENV
 *  beside the harness's own variables. */
export function workflowHarness(
  prefix: string,
  gh: string
): (script: string, env?: Record<string, string>) => WorkflowRun {
  const dir = temporaryDirectory(prefix);
  beforeAll(() => {
    writeFileSync(join(dir, "gh"), gh, { mode: 0o755 });
  }, 200_000);
  let runs = 0;
  return (script, env = {}) => {
    const work = join(dir, `run-${++runs}`);
    const log = join(dir, `calls-${runs}`);
    writeFileSync(log, "");
    mkdirSync(work);
    const result = Bun.spawnSync(["bash", "-c", prelude + script], {
      env: {
        ...env,
        PATH: `${dir}:/usr/bin:/bin`,
        HOME: dir,
        LIB: lib,
        work,
        FAKE_GH_LOG: log,
      },
    });
    return {
      status: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
      calls: readFileSync(log, "utf8").split("\n").filter(Boolean),
    };
  };
}
