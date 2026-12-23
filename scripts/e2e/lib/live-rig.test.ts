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

// The EXIT trap runs with the test shell as a session leader. It must end marked processes,
// including members of the shell's own group, and print the last line despite the group's SIGHUP.

const lib = join(import.meta.dir, "live-rig.sh");
const processTree = join(import.meta.dir, "process-tree.sh");
const runVerdict = join(import.meta.dir, "run-verdict.sh");
const fn = scriptFunctions(lib);
const assigned = scriptAssignments(lib);

// Every row's bound (rowWaits sets it), registered before the hooks of temporaryDirectories, whose
// removals run under it.
const waits = rowWaits(libRowBoundMs);
const scratch = temporaryDirectories("live-rig-test");
const host = hostGate({ programs: ["bash", "perl", "sleep"] });
// setsid: the EXIT trap's row runs its shell as the leader of a session of its own, as an agent's
// bash tool runs an entry script in an issue pod.
const session = hostGate({ programs: ["setsid"] });

/** Runs BODY under the entry scripts' options with the functions NAMES of live-rig.sh above it
 * and, when SOURCES is given, those libraries sourced first, in an environment of PATH and ENV
 * alone, so no variable of the host's (an issue pod's ANTHROPIC_BASE_URL among them) reaches it.
 * LAUNCHER, when given, is the command bash runs under (`setsid --wait`). */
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
  // The sweep a run's EXIT trap makes (stop_marked_processes) over the processes a run leaves when
  // it ends by a signal: one in the run's own process group, as the driver and the nats-server it
  // starts are, which here ignores SIGHUP as the nats-server does (a reload), and one in a group
  // of its own, as each pane is. The shell is the leader of a session of its own, as an agent's
  // bash tool runs live-rig-smoke.sh in an issue pod, so its group is orphaned. An issue pod's
  // kernel sends that group SIGHUP and then SIGCONT when the sweep's next read exits after a
  // SIGSTOP (live_rig_cleanup's comment), and Linux, CI's kernel, sends nothing then, so the row
  // sends them itself, on every run and on any kernel: its `kill`, a function over the builtin
  // that freeze_if and stop_tree call by name, sends them to the shell's group (`kill 0`) right
  // after each SIGSTOP of a process of that group. It reads the process's group before the stop,
  // so no read of its own exits while that process is stopped. A watcher that read the process's
  // state could miss a stop that the sweep turns into a kill within a millisecond. The sweep reads
  // a proc root of the row's own processes (lib/proc-root.ts), which the shell makes with one
  // `ln -s` an entry.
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
        // The row's SIGHUP reached the shell's group inside the sweep, and the line above came after.
        expect(run.out).toContain(
          `sent the shell's group SIGHUP and SIGCONT after stopping ${pids[0]}\n`
        );
        for (const pid of pids)
          await untilGone(pid, "a marked process the EXIT trap swept", waits.end());
      } finally {
        for (const pid of pids) {
          try {
            process.kill(pid, "SIGKILL");
          } catch {
            // ended already
          }
        }
      }
    }
  );
});

host.describe("the engine case's omission verdict", () => {
  const failed =
    "    rig_e6_daemon_live_test.go:246: FAIL: after a dropped stop, the daemon read todo\n";
  const unknown = "    rig_e6_daemon_live_test.go:233: UNKNOWN: the driver has no fault hook\n";
  const subtest = "    --- FAIL: TestEngineContract/v-engine-replay (0.00s)\n";
  const rows = [
    ["positive case passed", 0, subtest.replace("FAIL", "PASS"), 0, ""],
    ["positive case skipped", 0, subtest.replace("FAIL", "SKIP"), 3, ""],
    ["requested omission", 1, failed + subtest, 1],
    ["another failure", 1, "    rig_e6_daemon_live_test.go:161: setup failed\n" + subtest, 3],
    ["unreadable control", 1, unknown + subtest, 3],
    ["unreadable positive case", 1, unknown + subtest, 3, ""],
    ["right words but wrong test", 1, failed + subtest.replace("v-engine-replay", "other"), 3],
    ["right words but no failing run", 0, failed, 3],
    ["interrupted run", 2, failed + subtest, 3],
  ] as const;
  for (const [name, driverStatus, log, want, omission = "FAIL: after a dropped stop,"] of rows) {
    host.test(name, () => {
      const run = harness(
        ["live_rig_engine_verdict"],
        'live_rig_engine_verdict "$DRIVER_STATUS" TestEngineContract/v-engine-replay "$OMISSION" < <(printf "%s" "$PROOF")',
        { DRIVER_STATUS: String(driverStatus), OMISSION: omission, PROOF: log }
      );
      expect(run.code).toBe(want);
    });
  }
});
