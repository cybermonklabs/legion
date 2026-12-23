import { onTestFinished } from "bun:test";
import { join } from "node:path";
import { scriptFunctions } from "./script-functions";

const root = join(import.meta.dir, "..", "..", "..");

const skillRig = scriptFunctions(join(root, "packages/pi-legion/scripts/skill-scenarios/rig.sh"));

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

export function heldPort(): number {
  const listener = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  onTestFinished(() => listener.stop(true));
  return listener.port;
}

export function pidMaxPerNamespace(kernel: string): boolean {
  const version = /^(\d+)\.(\d+)/.exec(kernel);
  if (version === null) return false;
  const [major, minor] = [Number(version[1]), Number(version[2])];
  return major > 6 || (major === 6 && minor >= 14);
}

type Restore = { exitCode: number; stderr: string };
export function hostPidMaxMoved(
  before: string,
  read: () => string,
  restore: (value: string) => Restore
): string | null {
  const after = read();
  if (after === before) return null;
  const put = restore(before);
  const again = read();
  const said = put.stderr.trim() === "" ? "" : ` saying ${JSON.stringify(put.stderr.trim())}`;
  const left =
    again === before
      ? `reads ${again} again`
      : `reads ${again}, not ${before}: put it back by hand`;
  return `the namespace's pid_max write moved the host's pid_max from ${before} to ${after}; the restore exited ${put.exitCode}${said}, and the host's pid_max now ${left}`;
}
