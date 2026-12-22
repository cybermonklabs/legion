import { expect } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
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

hostGate({
  programs: ["bash", "go", "git", "bun", "awk", "python3", "true"],
}).test("checkout listener uses the pinned grants without requiring a prebuilt listener", () => {
  const checkout = scratch();
  const prebuilt = join(checkout, "prebuilt");
  const pins = join(checkout, "packages/daemon/internal/testenvoy");
  const revision = "a".repeat(40);
  const envoy = join(checkout, "packages/envoy");
  for (const path of [prebuilt, pins, envoy, join(checkout, "node_modules")])
    mkdirSync(path, { recursive: true });
  symlinkSync(join(import.meta.dir, "../.."), join(checkout, "scripts"), "dir");
  symlinkSync(
    join(import.meta.dir, "../../../packages/envoy/scripts"),
    join(envoy, "scripts"),
    "dir"
  );
  writeFileSync(
    join(pins, "pinned.go"),
    `\tPinnedRelease = "v1"\n\tPinnedRevision = "${"b".repeat(40)}"\n\tPinnedImage = "envoy"\n\tPinnedGrantsRelease = "v2"\n\tPinnedGrantsRevision = "${revision}"\n`
  );
  const grants = join(prebuilt, "grants.json");
  writeFileSync(grants, JSON.stringify({ revision }));
  writeFileSync(
    join(prebuilt, "driver"),
    `#!/bin/bash
set -euo pipefail
[[ ! -v LEGION_E2E_ENVOY_LISTENER ]]
python3 -c 'import json, sys; assert json.load(open(sys.argv[1]))["revision"] == sys.argv[2]' "$LEGION_E2E_RIG_GRANTS" "${revision}"
printf '%s\\n' '=== RUN   TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive' '--- PASS: TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive (0s)'
`
  );
  const run = (entry: string, evidence: string) => {
    const result = Bun.spawnSync(["bash", join(checkout, "scripts/e2e", entry)], {
      env: {
        PATH: process.env.PATH ?? "",
        TMPDIR: checkout,
        LEGION_TEST_PG_DSN: "postgres://test@127.0.0.1:5433/test?sslmode=disable",
        LEGION_OMP_PATH: Bun.which("true") ?? "",
        LEGION_E2E_NATS_BIN: Bun.which("true") ?? "",
        LEGION_E2E_ENVOY_LISTENER: "/not-a-listener",
        LIVE_RIG_PREBUILT: prebuilt,
        LIVE_RIG_SMOKE_EVIDENCE_DIR: join(checkout, evidence),
        MESSAGE_REFUSED_RIG_EVIDENCE_DIR: join(checkout, evidence),
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    return { code: result.exitCode, output: result.stdout.toString() + result.stderr.toString() };
  };
  const pinned = run("live-rig-smoke.sh", "pinned");
  expect(pinned).toMatchObject({
    code: 2,
    output: expect.stringContaining("holds no envoy-listener"),
  });
  const name = "message-refused-rig.sh";
  const head = run(name, "checkout");
  expect(head).toMatchObject({
    code: 0,
    output: expect.stringContaining("message refused rig e2e: PASS"),
  });
  writeFileSync(grants, JSON.stringify({ revision: "c".repeat(40) }));
  const wrongGrants = run(name, "wrong-grants");
  expect(wrongGrants).toMatchObject({
    code: 1,
    output: expect.stringContaining("prebuilt grants are not the grants of"),
  });
});
