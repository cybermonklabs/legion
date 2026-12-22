import { expect } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync } from "node:fs";
import { release } from "node:os";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs } from "./row-waits";
import { heldPort, hostPidMaxMoved, pidMaxPerNamespace, probe, walks } from "./unread-proc-fixture";

const root = join(import.meta.dir, "..", "..", "..");
const dir = temporaryDirectory("unread-proc-sudo-test");

// The rows make private namespaces as root and run their probes as the caller with setpriv.
// In CI the row fails if a tool is missing or sudo needs a password.
const sudo = hostTool("sudo");
const sudoSaid =
  sudo === null ? null : Bun.spawnSync([sudo, "-n", "true"], { stdout: "ignore", stderr: "pipe" });
const sudoRefused =
  sudoSaid === null || sudoSaid.exitCode === 0
    ? ""
    : `\`sudo -n true\` exited ${sudoSaid.exitCode} (${sudoSaid.stderr.toString().trim() || "no message"}): these rows need root without a password to make a namespace of their own.`;
const privilegedNeeds = { programs: ["sudo", "unshare", "setpriv"], reason: sudoRefused };
const mountNamespace = hostGate({
  ...privilegedNeeds,
  programs: [...privilegedNeeds.programs, "mount"],
});
function asUserIn(namespace: string[], setup: string, script: string, env: Record<string, string>) {
  const uid = String(process.getuid?.() ?? 0);
  const gid = String(process.getgid?.() ?? 0);
  return Bun.spawnSync(
    [
      sudo ?? "sudo",
      "-n",
      "unshare",
      ...namespace,
      "bash",
      "-c",
      `set -e\n${setup}\nexec setpriv --reuid="$1" --regid="$2" --init-groups env -i ${Object.entries(
        env
      )
        .map(([key, value]) => `${key}=${JSON.stringify(value)}`)
        .join(" ")} bash -c "$3"`,
      "as-user",
      uid,
      gid,
      script,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
}

mountNamespace.test(
  "under an empty /proc every walk and every read of a process's tree fails and says why",
  () => {
    const scratch = mkdtempSync(join(dir, "empty-proc-"));
    const ran = asUserIn(
      ["--mount", "--propagation", "private"],
      "mount -t tmpfs tmpfs /proc",
      `${probe}
walk proc_children proc_children 4242
walk proc_descendants proc_descendants 4242
walk stop_tree stop_tree 4242`,
      {
        PATH: process.env.PATH ?? "",
        HOME: process.env.HOME ?? "",
        SCRATCH: scratch,
        PORT: String(heldPort()),
      }
    );
    expect(ran.stderr.toString()).toBe("");
    const got = walks(ran.stdout.toString());
    expect(got).toHaveLength(11);
    for (const { name, status, said } of got) {
      expect({ name, status, said: said !== "" }).toEqual({ name, status: 2, said: true });
    }
    expect(got.find((walk) => walk.name === "listening_holders")?.said).toMatch(
      /\/proc\/net\/tcp cannot be read/
    );
    for (const name of ["proc_children", "proc_descendants", "stop_tree"]) {
      expect(got.find((walk) => walk.name === name)?.said).toMatch(/\/proc has no self/);
    }
  }
);

const namespacePidMax = pidMaxPerNamespace(release());
const pidNamespace = hostGate({
  ...privilegedNeeds,
  reason: [
    sudoRefused,
    namespacePidMax
      ? ""
      : `Kernel ${release()} is older than 6.14, where pid_max is one value for the whole host, so the row's write to its namespace's pid_max would set the host's.`,
  ]
    .filter((said) => said !== "")
    .join(" "),
});

const hostPidMax = () => readFileSync("/proc/sys/kernel/pid_max", "utf8").trim();

const restoreHostPidMax = (value: string) => {
  const put = Bun.spawnSync(
    [sudo ?? "sudo", "-n", "sh", "-c", `echo ${value} >/proc/sys/kernel/pid_max`],
    { stdout: "ignore", stderr: "pipe" }
  );
  return { exitCode: put.exitCode, stderr: put.stderr.toString() };
};

// In a PID namespace whose pid_max is 2400, a daemon the rig started
// ends of itself, bash reaps it, and a stranger, no child of the rig's shell, is given its pid; the
// rig's cleanup then stops the daemon's recorded pid. The stranger must be left running. The write
// of 2400 is the namespace's own only from Linux 6.14 (pidMaxPerNamespace), so the row runs only
// there; and the host's pid_max is read before and after it, and the row fails if it ever moved
// (hostPidMaxMoved), naming the restore's result and the value read after it.
pidNamespace.test(
  "in a pid namespace whose pids wrap, stop_pid of a daemon that ended leaves the stranger that took its pid running",
  () => {
    const scratch = mkdtempSync(join(dir, "reuse-"));
    mkdirSync(join(scratch, "logs"));
    const script = `set -u
root=${JSON.stringify(root)} work=${JSON.stringify(scratch)} evidence=${JSON.stringify(scratch)} timeout_hook=
note() { :; }
fail() { echo "fail: $*" >&2; exit 1; }
. "$root/scripts/e2e/lib/rig.sh"
coproc SPAWNER { while read -r cmd arg; do
  case $cmd in
    spawn) sleep 600 & echo "$!" ;;
    kill) kill -KILL "$arg" 2>/dev/null; wait "$arg" 2>/dev/null; echo done ;;
  esac
done; }
spawn() { echo spawn >&"\${SPAWNER[1]}"; read -r Q <&"\${SPAWNER[0]}"; }
unspawn() { echo "kill $1" >&"\${SPAWNER[1]}"; read -r _ <&"\${SPAWNER[0]}"; }
while spawn; [ "$Q" -lt 400 ]; do unspawn "$Q"; done
unspawn "$Q"
start_process daemon sleep 0.2
sleep 1
n=0
while spawn; [ "$Q" != "$daemon_pid" ]; do
  unspawn "$Q"
  n=$((n + 1))
  [ "$n" -lt 20000 ] || { echo "no stranger took pid $daemon_pid" >&2; exit 1; }
done
stranger_start=$(proc_start "$daemon_pid")
stop_pid "$daemon_pid"
[ "$(proc_start "$daemon_pid")" = "$stranger_start" ] && echo "stranger alive" || echo "stranger signalled"
unspawn "$daemon_pid"`;
    const before = hostPidMax();
    let stdout = "";
    let stderr = "";
    try {
      const ran = asUserIn(
        ["--pid", "--fork", "--mount-proc"],
        "echo 2400 >/proc/sys/kernel/pid_max",
        script,
        { PATH: process.env.PATH ?? "", HOME: process.env.HOME ?? "" }
      );
      stdout = ran.stdout.toString();
      stderr = ran.stderr.toString();
    } finally {
      expect(hostPidMaxMoved(before, hostPidMax, restoreHostPidMax)).toBeNull();
    }
    expect(stderr).toBe("");
    expect(stdout).toBe("stranger alive\n");
  },
  libRowBoundMs
);
