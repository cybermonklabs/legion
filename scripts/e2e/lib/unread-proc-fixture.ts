import { join } from "node:path";
import { scriptFunctions } from "./script-functions";

const root = join(import.meta.dir, "..", "..", "..");

const skillRig = scriptFunctions(join(root, "packages/pi-legion/scripts/skill-scenarios/rig.sh"));

// The probe runs each walk in a shell with the rigs' helpers sourced and the skill-scenario rig's
// two (run_env_pids and stop_env_processes, the sweep its exit handlers run) taken from its script,
// each a one-line definition (stop_walked, which stop_env_processes runs, comes with the
// lib/process-tree.sh that lib/rig.sh sources), and prints one line a walk: its name, its exit
// status, and the last line it wrote on stderr.
// `fail` prints and returns so the probe can report refuse_leftovers' status and message.
// A socket table that names PORT lets the port walks continue to the descriptor directory check.
export const probe = `set -u
root=${JSON.stringify(root)} timeout_hook=
work=$(mktemp -d "$SCRATCH/work.XXXXXX")
evidence=$work
mkdir -p "$work/runs/r1"
note() { :; }
fail() { echo "fail: $*" >&2; return 1; }
export LEGION_E2E_RUN=$work
. "$root/scripts/e2e/lib/rig.sh"
. "$root/scripts/e2e/lib/leftovers.sh"
${skillRig("run_env_pids")}
${skillRig("stop_env_processes")}
walk() {
  local name=$1 status=0 said
  shift
  said=$( ("$@") 2>&1 >/dev/null) || status=$?
  printf '%s %s %s\\n' "$name" "$status" "\${said##*$'\\n'}"
}
walk procs_naming procs_naming "$work" LEGION_E2E_RUN XDG_CONFIG_HOME
walk marked_processes marked_processes "$work"
walk stop_marked_processes stop_marked_processes "$work"
walk listening_holders listening_holders "$PORT"
walk held_only_by held_only_by "$PORT" 4242
walk run_env_pids run_env_pids "$work/runs"
walk stop_env_processes stop_env_processes "$work/runs"
walk refuse_leftovers refuse_leftovers legion-e2e-unread
`;

type Walk = { name: string; status: number; said: string };
export function walks(out: string): Walk[] {
  return out
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      const [name, status, ...said] = line.split(" ");
      return { name: name ?? "", status: Number(status), said: said.join(" ") };
    });
}
