import { expect } from "bun:test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits, untilGone } from "./row-waits";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

const lib = join(import.meta.dir, "live-rig.sh");
const processTree = join(import.meta.dir, "process-tree.sh");
const runVerdict = join(import.meta.dir, "run-verdict.sh");
const fn = scriptFunctions(lib);
const assigned = scriptAssignments(lib);

const waits = rowWaits(libRowBoundMs);
const scratch = temporaryDirectories("live-rig-test");
const host = hostGate({ programs: ["bash", "perl", "sleep"] });
const session = hostGate({ programs: ["setsid"] });

function harness(
  names: readonly string[],
  body: string,
  env: Record<string, string> = {},
  sources: readonly string[] = [],
  launcher: readonly string[] = []
) {
  const script = `set -euo pipefail
${nameMissingHelpers(lib)}
${sources.map((source) => `. ${JSON.stringify(source)}`).join("\n")}
${assigned("live_rig_repository")}
${names.map(fn).join("\n")}
${body}`;
  const result = Bun.spawnSync([...launcher, "bash", "-c", script], {
    env: { PATH: process.env.PATH ?? "", ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
  const run = {
    code: result.exitCode,
    out: result.stdout.toString(),
    err: result.stderr.toString(),
  };
  expectNoMissingHelpers(run.out, run.err);
  return run;
}

host.describe("live_rig_cleanup, the run's EXIT trap", () => {
  session.test(
    "ends every marked process, one of the run's own process group among them, and prints the run's last line",
    async () => {
      const dir = scratch();
      const work = join(dir, "work");
      mkdirSync(work);
      const body = `export LEGION_E2E_RUN=$WORK
work=$WORK evidence=$EVIDENCE proof_label='live rig cleanup' check=proof started=$SECONDS
shell_group=$(proc_group "$$")
kill() {
  local group=
  [ "$1" != -STOP ] || group=$(proc_group "$2")
  builtin kill "$@" || return
  [ -n "$group" ] && [ "$group" = "$shell_group" ] || return 0
  echo "sent the shell's group SIGHUP and SIGCONT after stopping $2"
  builtin kill -HUP 0
  builtin kill -CONT 0
}
( trap '' HUP; exec sleep 600 ) </dev/null >/dev/null 2>&1 {harness_stderr}>&- &
echo "group $!"
setsid sleep 600 </dev/null >/dev/null 2>&1 {harness_stderr}>&- &
echo "own $!"
mkdir "$PROCROOT"
ln -s "/proc/$$" "$PROCROOT/$$"
for pid in $(jobs -p); do
  ln -s "/proc/$pid" "$PROCROOT/$pid"
  for try in $(seq 200); do
    environ=$(tr '\\0' '\\n' <"/proc/$pid/environ" 2>/dev/null) || environ=
    [[ $'\\n'$environ$'\\n' == *$'\\n'"LEGION_E2E_RUN=$WORK"$'\\n'* ]] && break
    [ "$try" -lt 200 ] || { echo "no mark on $pid" >&2; exit 1; }
    sleep 0.05
  done
done
proc_root=$PROCROOT
live_rig_cleanup`;
      const run = harness(
        ["live_rig_cleanup"],
        body,
        { WORK: work, EVIDENCE: dir, PROCROOT: join(dir, "proc") },
        [processTree, runVerdict],
        ["setsid", "--wait"]
      );
      const pids = [...run.out.matchAll(/^(?:group|own) (\d+)$/gm)].map((found) =>
        Number(found[1])
      );
      try {
        expect(pids).toHaveLength(2);
        expect(run.err).toContain("live rig cleanup e2e: FAIL at proof after ");
        expect(run.out).toContain(
          `sent the shell's group SIGHUP and SIGCONT after stopping ${pids[0]}\n`
        );
        for (const pid of pids)
          await untilGone(pid, "a marked process the EXIT trap swept", waits.end());
      } finally {
        for (const pid of pids) {
          try {
            process.kill(pid, "SIGKILL");
          } catch {}
        }
      }
    }
  );
});
