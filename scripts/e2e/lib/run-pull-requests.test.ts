import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// close_run_pull_requests (lib/workflow.sh) against a fake gh first on PATH, which answers as the
// devbox shim does: its leak check refuses a call that changes GitHub when an option comes before
// the command, sending nothing, and passes a read with one there. The fake logs each call, each
// argument as a shell word (printf %q), so one argument holding spaces does not read as several,
// and answers `pr list` with FAKE_GH_PRS, the open pull requests as run_pull_requests' --jq leaves
// them.
const lib = join(import.meta.dir, "workflow.sh");
const dir = temporaryDirectory("run-pull-requests-test");
beforeAll(() => {
  writeFileSync(
    join(dir, "gh"),
    `#!/usr/bin/env bash
call=$(printf ' %q' "$@")
printf '%s\\n' "\${call# }" >>"$FAKE_GH_LOG"
case " $* " in
*" pr list "*) printf '%s\\n' $FAKE_GH_PRS ;;
*" pr view "*) ;;
" -"*)
  printf 'LEAK CHECK: refusing gh %s %s: its options come before the command. Nothing was sent. Put the options after the command.\\n' "$1" "$2" >&2
  exit 1
  ;;
esac
`,
    { mode: 0o755 }
  );
});

// The stage scripts' shell options, ERR trap, and check helpers, then the lib.
const prelude = `set -Eeuo pipefail
check=cleanup
note() { printf '   %s\\n' "$*"; }
fail() { printf 'FAIL %s: %s\\n' "$check" "$*" >&2; exit 1; }
trap 'printf "FAIL %s: line %s exited %s: %s\\n" "$check" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
repo=sjawhar/legion-smoke project=S3TEST
. "$LIB"
`;

let runs = 0;
function run(script: string, prs: readonly number[]) {
  const log = join(dir, `calls-${++runs}`);
  writeFileSync(log, "");
  const result = Bun.spawnSync(["bash", "-c", prelude + script], {
    env: {
      PATH: `${dir}:/usr/bin:/bin`,
      HOME: dir,
      LIB: lib,
      FAKE_GH_LOG: log,
      FAKE_GH_PRS: prs.join(" "),
    },
  });
  return {
    status: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
    calls: readFileSync(log, "utf8").split("\n").filter(Boolean),
  };
}

describe("close_run_pull_requests", () => {
  test("closes each of the run's open pull requests with its branch, naming the command before -R", () => {
    const r = run("close_run_pull_requests", [7, 9]);
    expect(r.stdout).toBe(
      "closed sjawhar/legion-smoke#7 and deleted its branch\nclosed sjawhar/legion-smoke#9 and deleted its branch\n"
    );
    expect(r.stderr).toBe("");
    expect(r.status).toBe(0);
    expect(r.calls[0]).toContain("pr list");
    expect(r.calls.slice(1)).toEqual([
      "pr close 7 -R sjawhar/legion-smoke --delete-branch",
      "pr close 9 -R sjawhar/legion-smoke --delete-branch",
    ]);
  });
});
