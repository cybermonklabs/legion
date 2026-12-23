import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { probe, walks } from "./unread-proc-fixture";

const root = join(import.meta.dir, "..", "..", "..");
const dir = temporaryDirectory("unread-proc-fixtures");

function run(scratch: string, script: string) {
  return Bun.spawnSync(["bash", "-c", script], {
    env: {
      PATH: process.env.PATH ?? "",
      TMPDIR: scratch,
      SCRATCH: scratch,
      PORT: "4242",
      procfs_root: mkdtempSync(join(scratch, "proc-")),
    },
  });
}

test("under an empty procfs every walk and every read of a process's tree fails and says why", () => {
  const scratch = mkdtempSync(join(dir, "empty-proc-"));
  const ran = run(
    scratch,
    `${probe}
walk proc_children proc_children 4242
walk proc_descendants proc_descendants 4242
walk stop_tree stop_tree 4242`
  );
  expect(ran.exitCode).toBe(0);
  expect(ran.stderr.toString()).toBe("");
  const got = walks(ran.stdout.toString());
  expect(got).toHaveLength(11);
  for (const { name, status, said } of got) {
    expect({ name, status, said: said !== "" }).toEqual({ name, status: 2, said: true });
  }
  expect(got.find((walk) => walk.name === "listening_holders")?.said).toMatch(
    /\/net\/tcp cannot be read/
  );
  for (const name of ["proc_children", "proc_descendants", "stop_tree"]) {
    expect(got.find((walk) => walk.name === name)?.said).toMatch(/has no self/);
  }
});

test("a substituted procfs never fills missing process data from ps or pgrep", () => {
  const scratch = mkdtempSync(join(dir, "no-fallback-"));
  const ran = run(
    scratch,
    `set -euo pipefail
root=${JSON.stringify(root)}
. "$root/scripts/e2e/lib/process-tree.sh"
ps() { echo 'host process'; }
pgrep() { echo 'host child'; }
[ -z "$(proc_start 4242)" ]
[ -z "$(proc_parent 4242)" ]
[ -z "$(proc_describe 4242)" ]
mkdir -p "$procfs_root/self" "$procfs_root/4242"
status=0
proc_children 4242 || status=$?
[ "$status" = 2 ]`
  );
  expect(ran.exitCode).toBe(0);
  expect(ran.stdout.toString()).toBe("");
  expect(ran.stderr.toString()).toMatch(/proc_children: .*\/4242\/task\/4242\/children cannot be read/);
});

// Put the old daemon's start time at the stranger's PID before recording it. Then put that
// PID's live stat file in the same slot. Both stop attempts send real signals if allowed.
test("stop_pid leaves the stranger that took a daemon's PID slot running", () => {
  const scratch = mkdtempSync(join(dir, "reuse-"));
  const ran = run(
    scratch,
    `set -euo pipefail
root=${JSON.stringify(root)} timeout_hook=
. "$root/scripts/e2e/lib/rig.sh"
sleep 600 &
stranger=$!
trap 'builtin kill -KILL %1 2>/dev/null || :; wait "$stranger" 2>/dev/null || :' EXIT
signals=
kill() { signals+="$*"$'\\n'; builtin kill "$@"; }
mkdir -p "$procfs_root/self" "$procfs_root/$stranger"
IFS= read -r live <"/proc/$stranger/stat"
read -r -a fields <<<"\${live##*) }"
live_start=\${fields[19]}
old_start=$((live_start - 1))
fields[19]=$old_start
wrong_parent=$(( $$ + 1 ))
fields[1]=$wrong_parent
printf '%s (daemon) %s\\n' "$stranger" "\${fields[*]}" >"$procfs_root/$stranger/stat"
record_start "$stranger"
[ "\${started_at[$stranger]}" = "$old_start" ] || { echo "did not record the old daemon's start" >&2; exit 1; }
if freeze_if "$stranger" "$old_start" TERM; then
  echo "the fixture's old start authorized a signal" >&2
  exit 1
fi
stop_tree "$stranger" "$wrong_parent"
[ "$(procfs_root= proc_start "$stranger")" = "$live_start" ]
ln -sf "/proc/$stranger/stat" "$procfs_root/$stranger/stat"
[ "$(proc_start "$stranger")" = "$live_start" ]
stop_pid "$stranger"
[ "$(proc_start "$stranger")" = "$live_start" ] || { echo "stop_pid signalled the stranger" >&2; exit 1; }
[ -z "$signals" ] || { echo "sent signals to the stranger: $signals" >&2; exit 1; }
echo 'stranger alive'
record_start "$stranger"
stop_pid "$stranger"
status=0
wait "$stranger" 2>/dev/null || status=$?
case "$status" in
  137 | 143) ;;
  *) echo "the recorded process exited with $status instead of TERM or KILL" >&2; exit 1 ;;
esac
trap - EXIT
echo 'recorded process stopped'`
  );
  expect(ran.stderr.toString()).toBe("");
  expect(ran.exitCode).toBe(0);
  expect(ran.stdout.toString()).toBe("stranger alive\nrecorded process stopped\n");
});
