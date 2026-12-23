import { beforeAll } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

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
  calls: string[];
};

export function workflowHarness(
  prefix: string,
  gh: string
): (script: string, env?: Record<string, string>) => WorkflowRun {
  const dir = temporaryDirectory(prefix);
  beforeAll(() => {
    writeFileSync(join(dir, "gh"), gh, { mode: 0o755 });
  });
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
