import { afterEach, expect, onTestFinished, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync } from "node:fs";
import { release } from "node:os";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { ownGroup, untilRunning } from "./own-group";
import { libRowBoundMs, rowWaits } from "./row-waits";
import { scriptFunctions } from "./script-functions";

// Each wait of a row, its shell's (until_true) and the TypeScript side's (untilRunning), ends on the
// event it waits for, and is bounded only by the row's bound, 20 s before it (lib/row-waits.ts),
// never by the wait's own seconds: on a loaded host the kernel's end of a signalled process can
// take longer than a proof's bound. The file sets its rows' bound itself (rowWaits), first, so
// every row and every runner reads it, whatever its command line; Bun ends a row at its bound and
// kills what the row's shell left running, so a wait must give up first to name what it waited for.
const waits = rowWaits(libRowBoundMs);

// Every walk of the rig helpers that cannot read the processes it walks must say why and fail, so
// no caller reads a walk that saw nothing as one that found nothing: a proc root that lists no
// process (an empty directory where `proc_root` points), and a /proc that cannot be read at all (an
// empty tmpfs mounted on /proc). And a pid the proof recorded is signalled only while it is still
// the process recorded: stop_pid and signal_group (lib/process-tree.sh) hold it to its start time.
const e2e = join(import.meta.dir, "..");
const root = join(e2e, "..", "..");
const dir = temporaryDirectory("unread-proc-test");
// perl: three rows start a process in a group of its own through ownGroup (lib/own-group.ts); a
// host without perl skips them by name outside CI and fails them by name under GITHUB_ACTIONS
// (hostGate).
const perl = hostGate({ programs: ["perl"] });

const killed: number[] = [];
afterEach(() => {
  for (const pid of killed.splice(0)) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  }
});

const skillRig = scriptFunctions(join(root, "packages/pi-legion/scripts/skill-scenarios/rig.sh"));

// The probe runs each walk in a shell with the rigs' helpers sourced and the skill-scenario rig's
// two (run_env_pids and stop_env_processes, the sweep its exit handlers run) taken from its script,
// each a one-line definition (stop_walked, which stop_env_processes runs, comes with the
// lib/process-tree.sh that lib/rig.sh sources), and prints one line a walk: its name, its exit
// status, and the last line it wrote on stderr.
// `fail` is a driver's, here one that prints and returns, so refuse_leftovers' report reaches the
// line. The two port walks ask for PORT, a port this test listens on (heldPort), so the socket is
// found in /proc/net/tcp and each walk goes on to the processes it must read; a port nothing
// listens on ends them earlier, with 1, at "0 sockets listen".
const probe = `set -u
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
function walks(out: string): Walk[] {
  return out
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      const [name, status, ...said] = line.split(" ");
      return { name: name ?? "", status: Number(status), said: said.join(" ") };
    });
}

function heldPort(): number {
  const listener = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  onTestFinished(() => listener.stop(true));
  return listener.port;
}

perl.test(
  "over a proc root that lists no process, every walk fails with 2 and says it read nothing",
  () => {
    const scratch = mkdtempSync(join(dir, "empty-root-"));
    const empty = mkdtempSync(join(dir, "proc-"));
    const ran = Bun.spawnSync(ownGroup(["bash", "-c", probe]), {
      env: {
        PATH: process.env.PATH ?? "",
        HOME: process.env.HOME ?? "",
        SCRATCH: scratch,
        PORT: String(heldPort()),
        proc_root: empty,
      },
    });
    expect(ran.stderr.toString()).toBe("");
    const got = walks(ran.stdout.toString());
    expect(got.map(({ name }) => name)).toEqual([
      "procs_naming",
      "marked_processes",
      "stop_marked_processes",
      "listening_holders",
      "held_only_by",
      "run_env_pids",
      "stop_env_processes",
      "refuse_leftovers",
    ]);
    for (const { name, status, said } of got) {
      expect({ name, status, said: said !== "" }).toEqual({ name, status: 2, said: true });
    }
    for (const name of ["procs_naming", "marked_processes", "run_env_pids"]) {
      expect(got.find((walk) => walk.name === name)?.said).toMatch(/lists no process's environ/);
    }
    expect(got.find((walk) => walk.name === "refuse_leftovers")?.said).toMatch(/lists no process/);
    for (const name of ["listening_holders", "held_only_by"]) {
      expect(got.find((walk) => walk.name === name)?.said).toMatch(
        /lists no process's fd directory/
      );
    }
    expect(got.find((walk) => walk.name === "stop_env_processes")?.said).toMatch(
      /stopped no process of the run under \S+, since none could be named/
    );
  }
);

// Root is used only to make the mount namespace and mount an empty tmpfs on its /proc; the probe
// runs as this user (setpriv). The rows that need it are gated (hostGate): a host without sudo,
// unshare or setpriv, or whose sudo asks for a password, skips them outside CI naming what it
// lacks, and fails them by name under GITHUB_ACTIONS, whose runner gives all three and a sudo that
// asks for none.
const sudo = hostTool("sudo");
const sudoSaid =
  sudo === null ? null : Bun.spawnSync([sudo, "-n", "true"], { stdout: "ignore", stderr: "pipe" });
const sudoRefused =
  sudoSaid === null || sudoSaid.exitCode === 0
    ? ""
    : `\`sudo -n true\` exited ${sudoSaid.exitCode} (${sudoSaid.stderr.toString().trim() || "no message"}): these rows need root without a password to make a namespace of their own.`;
const privilegedNeeds = { programs: ["sudo", "unshare", "setpriv"], reason: sudoRefused };
const privileged = hostGate(privilegedNeeds);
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

privileged.test(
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

// A pid recorded with its start (record_start) is signalled only while the start reads the same: a
// recorded start that is not the process's own stands in for a daemon that ended and whose pid
// another process took since. stop_pid and signal_group send that process nothing. The shell sources
// lib/rig.sh as a proof does, so the row reads the stop_pid a proof calls, and its waits end with
// the row's (rowWaits), read as the shell starts.
const rigPrelude = () => `root=${JSON.stringify(root)} work=$(mktemp -d) timeout_hook=
evidence=$work
note() { :; }
fail() { echo "fail: $*" >&2; exit 1; }
. "$root/scripts/e2e/lib/rig.sh"
until_true_deadline=$((SECONDS + ${waits.secondsLeft()}))`;
perl.test(
  "stop_pid and signal_group leave alone a process whose start is not the one recorded for its pid",
  async () => {
    const stranger = Bun.spawn(ownGroup(["sleep", "60"]), { stdout: "ignore", stderr: "ignore" });
    killed.push(stranger.pid);
    await untilRunning(stranger.pid, "sleep", waits.end());
    const start = readFileSync(`/proc/${stranger.pid}/stat`, "utf8")
      .replace(/^[\s\S]*\) /, "")
      .split(" ")[19];
    const ran = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -u
${rigPrelude()}
started_at[${stranger.pid}]=$((${start} + 1))
stop_pid ${stranger.pid}; echo "stop_pid $?"
signal_group ${stranger.pid} KILL; echo "signal_group $?"
read -r s </proc/${stranger.pid}/stat; s=\${s##*) }; echo "state \${s%% *}"`,
      ],
      { env: { PATH: process.env.PATH ?? "", TMPDIR: dir } }
    );
    expect(ran.stderr.toString()).toBe("");
    expect(ran.stdout.toString()).toBe("stop_pid 0\nsignal_group 0\nstate S\n");
    const own = Bun.spawnSync(
      [
        "bash",
        "-c",
        `${rigPrelude()}\nstarted_at[${stranger.pid}]=${start}\nstop_pid ${stranger.pid}`,
      ],
      { env: { PATH: process.env.PATH ?? "", TMPDIR: dir } }
    );
    expect(own.exitCode).toBe(0);
    expect(await stranger.exited).not.toBe(0);
  }
);

// pidMaxPerNamespace says whether a kernel of release KERNEL (`uname -r`) keeps pid_max per pid
// namespace, as Linux does from 6.14: there /proc/sys/kernel/pid_max inside a pid namespace of its
// own is that namespace's value. Before 6.14 it is one value for the whole host, and a write from
// a namespace, as real root, sets the host's. A release it cannot read is taken for an older one.
function pidMaxPerNamespace(kernel: string): boolean {
  const version = /^(\d+)\.(\d+)/.exec(kernel);
  if (version === null) return false;
  const [major, minor] = [Number(version[1]), Number(version[2])];
  return major > 6 || (major === 6 && minor >= 14);
}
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

test("pidMaxPerNamespace takes a kernel from 6.14 on for one with a per-namespace pid_max, and any older or unreadable release for one without", () => {
  const verdicts = Object.fromEntries(
    [
      "7.0.0-1017-gcp",
      "7.0.0-1017-azure",
      "6.14.0",
      "6.14.11-1-aws",
      "6.13.12",
      "6.12.0-1027-azure",
      "6.8.0-87-generic",
      "5.15.0",
      "",
      "linux",
    ].map((kernel) => [kernel, pidMaxPerNamespace(kernel)])
  );
  expect(verdicts).toEqual({
    "7.0.0-1017-gcp": true,
    "7.0.0-1017-azure": true,
    "6.14.0": true,
    "6.14.11-1-aws": true,
    "6.13.12": false,
    "6.12.0-1027-azure": false,
    "6.8.0-87-generic": false,
    "5.15.0": false,
    "": false,
    linux: false,
  });
});

const hostPidMax = () => readFileSync("/proc/sys/kernel/pid_max", "utf8").trim();

type Restore = { exitCode: number; stderr: string };
// hostPidMaxMoved answers null while the host's pid_max, read by READ, is still BEFORE. Once it has
// moved, it writes BEFORE back through RESTORE, reads the value again and answers why the row
// fails: the value the row left, the restore's exit status and stderr, and the value read after
// the restore, which a restore that failed (a sudo that now asks for a password) leaves moved.
function hostPidMaxMoved(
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
const restoreHostPidMax = (value: string): Restore => {
  const put = Bun.spawnSync(
    [sudo ?? "sudo", "-n", "sh", "-c", `echo ${value} >/proc/sys/kernel/pid_max`],
    { stdout: "ignore", stderr: "pipe" }
  );
  return { exitCode: put.exitCode, stderr: put.stderr.toString() };
};

// The restore is the one backstop for a write that reached the host, so a restore that failed must
// say so: it is planted here, since on a kernel that keeps pid_max per namespace no write moves it.
test("hostPidMaxMoved answers null while the host's pid_max holds, and once it moved names the restore's exit status, its stderr and the value read again", () => {
  const reads =
    (...values: string[]) =>
    () =>
      values.shift() ?? "no read left";
  const noRestore = () => {
    throw new Error("a pid_max that did not move was restored");
  };
  expect(hostPidMaxMoved("4194304", reads("4194304"), noRestore)).toBeNull();
  expect(
    hostPidMaxMoved("4194304", reads("2400", "2400"), () => ({
      exitCode: 1,
      stderr: "sudo: a password is required\n",
    }))
  ).toBe(
    `the namespace's pid_max write moved the host's pid_max from 4194304 to 2400; the restore exited 1 saying "sudo: a password is required", and the host's pid_max now reads 2400, not 4194304: put it back by hand`
  );
  expect(
    hostPidMaxMoved("4194304", reads("2400", "4194304"), () => ({ exitCode: 0, stderr: "" }))
  ).toBe(
    "the namespace's pid_max write moved the host's pid_max from 4194304 to 2400; the restore exited 0, and the host's pid_max now reads 4194304 again"
  );
});

// The same with a real reuse: in a pid namespace whose pid_max is 2400, a daemon the rig started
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

function run(body: string) {
  const ran = Bun.spawnSync(["bash", "-c", `${rigPrelude()}\nmkdir -p "$work/logs"\n${body}`], {
    env: { PATH: process.env.PATH ?? "", TMPDIR: dir },
  });
  return { code: ran.exitCode, out: ran.stdout.toString(), err: ran.stderr.toString() };
}
const pidsIn = (out: string) => (out.match(/\b\d{2,}\b/g) ?? []).map(Number);
const goneOrRunning = `gone() { [ -z "$(proc_start "$1")" ]; }
state() { if gone "$1"; then echo gone; else echo running; fi; }`;

// start_process starts each service under job control, so the job leads a process group of its
// own and its pid is that group's leader: signal_group then stop_pid, the broker walkthrough rig's
// stop, end it with what it started. A setsid in front, as the rig had, forks, since the job already
// leads its group: the recorded pid is a setsid that exits at once, and the stop reaches neither the
// service nor its child. Whether that setsid has exited when start_process reads its start is the
// machine's (on a loaded gVisor pod it often has): start_process records its start or `gone`, and
// either way the stop reaches neither and says nothing. Each row also waits for the recorded setsid
// to end and says so, so a pid the stop leaves alone is a process that is gone, never one still
// running unsignalled. The next row forces the second.
test("start_process starts a service that leads its own group, and signal_group then stop_pid end it with its child; with setsid in front they reach neither", async () => {
  const r = run(`${goneOrRunning}
start_process svc bash -c 'sleep 300 & echo $! >"$0"; wait' "$work/child"
echo "start $?"
until_true 10 "the service's child" test -s "$work/child"
child=$(<"$work/child")
[ "$(proc_group "$svc_pid")" = "$svc_pid" ] && echo "leads its group" || echo "not its group's leader"
signal_group "$svc_pid" TERM
stop_pid "$svc_pid"
until_true 10 "the service's child to end" gone "$child"
echo "service $(state "$svc_pid"), child $(state "$child")"
start_process svc2 setsid bash -c 'echo $$ >"$0.leader"; sleep 300 & echo $! >"$0"; wait' "$work/child2"
until_true 10 "the setsid service's child" test -s "$work/child2"
leader2=$(<"$work/child2.leader") child2=$(<"$work/child2")
echo "setsid's pids $leader2 $child2"
[ "$svc2_pid" != "$leader2" ] && echo "with setsid the recorded pid is not the service's"
signal_group "$svc2_pid" TERM
stop_pid "$svc2_pid"
until_true 10 "the recorded setsid to end" gone "$svc2_pid"
echo "with setsid: recorded $(state "$svc2_pid"), service $(state "$leader2"), child $(state "$child2")"`);
  killed.push(...pidsIn(/^setsid's pids (.*)$/m.exec(r.out)?.[1] ?? ""));
  expect(r.err).toBe("");
  expect(r.out.replace(/^setsid's pids .*\n/m, "")).toBe(
    "start 0\nleads its group\nservice gone, child gone\nwith setsid the recorded pid is not the service's\nwith setsid: recorded gone, service running, child running\n"
  );
});

// The same setsid start, forced to the shape a loaded machine gives at random: the setsid has exited
// before start_process reads its start (proc_start answers nothing for that one read). It is
// recorded `gone`, and signal_group and stop_pid of it send nothing and say nothing, while the
// service and its child run on; the setsid recorded `gone` has in fact ended.
test("with setsid in front and the setsid gone when start_process reads its start, signal_group then stop_pid reach neither and say nothing", async () => {
  const r = run(`${goneOrRunning}
eval "real_$(declare -f proc_start)"
proc_start() { :; }
start_process svc3 setsid bash -c 'echo $$ >"$0.leader"; sleep 300 & echo $! >"$0"; wait' "$work/child3"
eval "$(declare -f real_proc_start | sed '1s/^real_//')"
until_true 10 "the setsid service's child" test -s "$work/child3"
leader3=$(<"$work/child3.leader") child3=$(<"$work/child3")
echo "setsid's pids $leader3 $child3"
echo "recorded: \${started_at[$svc3_pid]-none}"
signal_group "$svc3_pid" TERM
stop_pid "$svc3_pid"
until_true 10 "the setsid recorded gone to have ended" gone "$svc3_pid"
echo "with setsid gone at the read: recorded $(state "$svc3_pid"), service $(state "$leader3"), child $(state "$child3")"`);
  killed.push(...pidsIn(/^setsid's pids (.*)$/m.exec(r.out)?.[1] ?? ""));
  expect(r.err).toBe("");
  expect(r.out.replace(/^setsid's pids .*\n/m, "")).toBe(
    "recorded: gone\nwith setsid gone at the read: recorded gone, service running, child running\n"
  );
});

// A service that has exited before start_process reads its start is recorded `gone`. start_process
// still succeeds under a driver's `set -e`, so await_start, not the shell's exit, names its log,
// and stop_pid and signal_group of it say nothing. proc_start answers nothing in the row, as it
// does for a service already gone or a zombie, since how fast a service exits is the machine's.
test("start_process of a service that is gone when its start is read succeeds, stop_pid and signal_group of it say nothing, and await_start names the service's log", () => {
  const r = run(`set -euo pipefail
proc_start() { :; }
start_process quick true
echo "start_process returned"
stop_pid "$quick_pid"
signal_group "$quick_pid" TERM
echo "stopped"
await_start quick "$quick_pid" 5 "the quick service" false`);
  expect(r.code).toBe(1);
  expect(r.out).toBe("start_process returned\nstopped\n");
  expect(r.err).toMatch(
    /^fail: the quick service: the process exited; see \S+\/logs\/quick\.log\n$/
  );
});

test("the broker walkthrough rig starts no service through setsid", () => {
  const rig = readFileSync(join(root, "docs/site/media/broker/rig.sh"), "utf8");
  expect(rig.split("\n").filter((line) => /\bstart_process \S+ setsid\b/.test(line))).toEqual([]);
});

// The broker walkthrough rig's helper writes its own pid and start before it runs (record_pid_sh),
// and the rig reads both (record_pid_file), at its start and in a cleanup that runs before that
// read. The row runs the rig's own cleanup: a pid the kernel has given to another process since is
// held to the helper's start, so the stranger is left running; the helper's own start lets the
// cleanup end it.
const broker = scriptFunctions(join(root, "docs/site/media/broker/rig.sh"));
perl.test(
  "the broker rig holds a helper pid it reads late to the start the helper wrote, so a stranger given that pid is left running",
  async () => {
    const stranger = Bun.spawn(ownGroup(["sleep", "60"]), { stdout: "ignore", stderr: "ignore" });
    killed.push(stranger.pid);
    await untilRunning(stranger.pid, "sleep", waits.end());
    const start = readFileSync(`/proc/${stranger.pid}/stat`, "utf8")
      .replace(/^[\s\S]*\) /, "")
      .split(" ")[19];
    const r = run(`${goneOrRunning}
${broker("cleanup")}
mkdir -p "$work/agent"
helper_pid='' dispatch_pid='' fake_github_pid='' fake_envoy_pid='' broker_pid='' issuer_pid=''
dispatch_keeper_pid='' broker_database=''
printf '%s %s\\n' ${stranger.pid} ${Number(start) + 1} >"$work/agent/helper.pid"
(cleanup)
echo "cleanup, a stranger given the helper's pid: $(state ${stranger.pid})"
printf '%s %s\\n' ${stranger.pid} ${start} >"$work/agent/helper.pid"
(cleanup)
until_true 10 "the helper to end" gone ${stranger.pid}
echo "cleanup, the helper itself: $(state ${stranger.pid})"`);
    // stderr first: a wait that gave up names what it waited for there.
    expect(r.err).toBe("");
    expect(r.out).toBe(
      "cleanup, a stranger given the helper's pid: running\ncleanup, the helper itself: gone\n"
    );
    const rig = readFileSync(join(root, "docs/site/media/broker/rig.sh"), "utf8");
    expect(rig).toMatch(/"\$record_pid_sh" "\$work\/agent\/helper\.pid"/);
    expect(rig).toMatch(
      /^until_true 30 "the helper's pid" record_pid_file "\$work\/agent\/helper\.pid" helper_pid$/m
    );
  }
);

// stop_agent (envoy-session-states.sh and clean-session-stop-tmux.sh) ends an agent by its group's
// TERM and its own stop_pid; a member of the group that outlives the TERM cannot be reached
// through the group once its leader has gone. The Envoy session-states stop_agent, which Claude
// Code's mid-run stop calls before a `--resume` of the same session id, reads the agent's
// descendants while it holds the agent stopped and ends each that outlives the TERM by its start.
// The clean-session-stop one runs only in its cleanup, whose sweep ends that member: it carries the
// run's mark, as every agent does. Both cleanups run the sweep. The sweep reads a proc root of the
// row's two processes (proc-root.ts's, made in the shell), so its time is the row's and not the
// host's process count.
const states = scriptFunctions(join(e2e, "envoy-session-states.sh"));
const cleanStop = scriptFunctions(join(e2e, "clean-session-stop-tmux.sh"));
// memberRig starts an agent as the rigs do (own_session, agent_pid) whose child ignores TERM, gives
// the walks a proc root of the two, runs STOP_AGENT's stop_agent, and then THEN.
const memberRig = (stopAgent: string, then: string) => `${goneOrRunning}
export LEGION_E2E_RUN=$work
${states("own_session")}
${states("agent_pid")}
${stopAgent}
printf '%s\\n' "trap '' TERM" 'echo $$ >"$1"' 'exec sleep 300' >"$work/member.sh"
own_session "$work/agent.pid" bash -c 'bash "$1" "$2" & wait' agent "$work/member.sh" "$work/agent.member"
agent_pid "$work/agent.pid" agent
until_true 10 "the agent's member" test -s "$work/agent.member"
member=$(<"$work/agent.member")
echo "pids $agent $member"
mkdir "$work/proc"
ln -s "/proc/$agent" "$work/proc/$agent"
ln -s "/proc/$member" "$work/proc/$member"
export proc_root=$work/proc
stop_agent "$agent"
until_true 10 "the agent to end" gone "$agent"
${then}`;
test("the Envoy session-states stop_agent ends an agent's member that outlives its TERM, so nothing of a stopped Claude Code runs beside its resume", () => {
  const r = run(
    memberRig(
      states("stop_agent"),
      `until_true 10 "stop_agent to end the agent's member" gone "$member"
echo "after stop_agent: member $(state "$member")"`
    )
  );
  killed.push(...pidsIn(/^pids (.*)$/m.exec(r.out)?.[1] ?? ""));
  expect(r.err).toBe("");
  expect(r.out.replace(/^pids .*\n/m, "")).toBe("after stop_agent: member gone\n");
});
test("the clean-session-stop stop_agent leaves an agent's member that outlives its TERM to the cleanup sweep, and both agents' cleanups run the sweep", () => {
  const r = run(
    memberRig(
      cleanStop("stop_agent"),
      `echo "after stop_agent: member $(state "$member")"
stop_marked_processes "$work"
echo "sweep $?"
until_true 10 "the member to end" gone "$member"
echo "after the sweep: member $(state "$member")"`
    )
  );
  killed.push(...pidsIn(/^pids (.*)$/m.exec(r.out)?.[1] ?? ""));
  expect(r.err).toBe("");
  expect(r.out.replace(/^pids .*\n/m, "")).toBe(
    "after stop_agent: member running\nsweep 0\nafter the sweep: member gone\n"
  );
  for (const cleanup of [states("cleanup"), cleanStop("cleanup")]) {
    expect(cleanup).toMatch(/^\s+stop_marked_processes "\$work"/m);
  }
  for (const stopAgent of [states("stop_agent"), cleanStop("stop_agent")]) {
    expect(stopAgent).not.toMatch(/stop_pid "\$1"\n\s+signal_group/);
  }
});

const python = hostGate({ programs: ["python3"] });
python.test(
  "the EXIT sweep rejects an unreadable marked child, not an unrelated login",
  () => {
    const pythonPath = Bun.spawnSync(["python3", "-I", "-c", "import sys; print(sys.executable)"])
      .stdout.toString()
      .trim();
    expect(pythonPath).toStartWith("/");
    const r = run(`
py=${JSON.stringify(pythonPath)}
e2e=${JSON.stringify(e2e)}
cat >"$work/nondump.py" <<'PY'
import ctypes, sys, time
from pathlib import Path

libc = ctypes.CDLL(None, use_errno=True)
if libc.prctl(15, sys.argv[2].encode(), 0, 0, 0) or libc.prctl(4, 0, 0, 0, 0):
    raise OSError(ctypes.get_errno(), "prctl")
stamp = Path(sys.argv[1])
stamp.with_suffix(".tmp").write_text("ready")
stamp.with_suffix(".tmp").rename(stamp)
time.sleep(300)
PY
cat >"$work/proof.sh" <<'BASH'
set -eu
work=$1 e2e=$2 py=$3
export LEGION_E2E_RUN=$work
. "$e2e/lib/process-tree.sh"
cleanup() {
  local status=0
  proc_root=$work/proc procs_naming_report_other_users=1 stop_marked_processes "$work" || status=$?
  printf 'with leak: %s\\n' "$status"
  # The unreadable process must be left alone by the sweep. End only that fixture, then sweep again.
  kill -0 "$unreadable"
  kill "$unreadable"
  wait "$unreadable" || :
  status=0
  proc_root=$work/proc procs_naming_report_other_users=1 stop_marked_processes "$work" || status=$?
  printf 'without leak: %s\\n' "$status"
  wait "$marked" || :
}
trap cleanup EXIT
"$py" -I "$work/nondump.py" "$work/own.ready" own-leak </dev/null >/dev/null 2>&1 &
unreadable=$!
sleep 300 </dev/null >/dev/null 2>&1 &
marked=$!
printf 'fixture pids: %s %s\\n' "$unreadable" "$marked"
while [ ! -s "$work/ambient.pid" ] || [ ! -s "$work/own.ready" ] ||
      ! names_dir "$work" LEGION_E2E_RUN "$marked"; do sleep 0.05; done
ambient=$(<"$work/ambient.pid")
[ ! -r "/proc/$unreadable/environ" ] && [ ! -r "/proc/$ambient/environ" ] || exit 3
mkdir "$work/proc"
for pid in "$$" "$unreadable" "$marked" "$ambient"; do
  ln -s "/proc/$pid" "$work/proc/$pid"
done
if [ ! -O /proc/1 ]; then
  ln -s /proc/1 "$work/proc/1"
  echo "other UID present"
fi
true
BASH
# The ancestor that launches the SSH-shaped process is older than the proof.
# The SSH-shaped process itself is younger, lives outside the proof's process group, and is unreadable.
set -m
"$py" -I "$e2e/lib/subreaper.py" bash "$work/proof.sh" "$work" "$e2e" "$py" >"$work/proof.out" 2>"$work/proof.err" &
proof=$!
"$py" -I "$work/nondump.py" "$work/ambient.ready" sshd </dev/null >/dev/null 2>&1 &
ambient=$!
set +m
trap 'kill "$ambient" 2>/dev/null || :; wait "$ambient" 2>/dev/null || :' EXIT
until_true 30 "the unreadable login fixture" test -s "$work/ambient.ready"
printf '%s\\n' "$ambient" >"$work/ambient.tmp"
mv "$work/ambient.tmp" "$work/ambient.pid"
echo "ambient pid: $ambient"
status=0
wait "$proof" || status=$?
cat "$work/proof.out"
cat "$work/proof.err" >&2
exit "$status"
`);
    const pids = pidsIn(/^fixture pids: (.*)$/m.exec(r.out)?.[1] ?? "");
    expect(r.code).toBe(0);
    expect(pids).toHaveLength(2);
    expect(r.out).toContain("with leak: 2");
    expect(r.out).toContain("without leak: 0");
    expect(r.err).toContain(`process ${pids[0]} (own-leak)`);
    const sshd = /^ambient pid: (\d+)$/m.exec(r.out)?.[1];
    expect(sshd).toBeDefined();
    expect(r.err).not.toContain(`process ${sshd} (sshd)`);
    if (r.out.includes("other UID present")) {
      expect(r.err).toContain("not this run's (other user): 1");
    }
  },
  libRowBoundMs
);

// A process of the run that runs nothing any more is passed by the walk, though the kernel gives its
// environment to root: a zombie, here a child its parent never reaps (a bash that execs sleep after
// it started the child), and one that is exiting. The walk's proc root holds the zombie and its
// holder, which carries the run's mark, so the walk names the holder and passes the zombie.
test("procs_naming passes a zombie of the run, whose environment the kernel gives to root, and names its holder", () => {
  const r = run(`export LEGION_E2E_RUN=$work
bash -c 'sleep 0.3 & echo $! >"$1"; exec sleep 300' holder "$work/zombie.pid" &
holder=$!
until_true 10 "the holder's child" test -s "$work/zombie.pid"
zombie=$(<"$work/zombie.pid")
echo "pids $holder $zombie"
state_of() { local s=; { IFS= read -r -d '' s <"/proc/$1/stat"; } 2>/dev/null || :; s=\${s##*) }; printf '%s' "\${s%% *}"; }
is_zombie() { [ "$(state_of "$1")" = Z ]; }
until_true 10 "the holder's child to end unreaped" is_zombie "$zombie"
[ -r "/proc/$zombie/environ" ] && echo "zombie environ readable" || echo "zombie environ unreadable"
mkdir "$work/proc"
ln -s "/proc/$holder" "$work/proc/$holder"
ln -s "/proc/$zombie" "$work/proc/$zombie"
status=0
named=$(proc_root=$work/proc procs_naming "$work" LEGION_E2E_RUN) || status=$?
echo "walk $status names $(printf '%s' "$named" | cut -d' ' -f1 | tr '\\n' ' ')"
kill "$holder"`);
  const pids = pidsIn(/^pids (.*)$/m.exec(r.out)?.[1] ?? "");
  killed.push(...pids);
  expect(r.err).toBe("");
  expect(r.out.replace(/^pids .*\n/m, "")).toBe(
    `zombie environ unreadable\nwalk 0 names ${pids[0]} \n`
  );
});

// A killed process frees its memory before it becomes a zombie: for that while (about 1.2 s at
// 3 GiB on a loaded devbox) its state reads R, its size (field 23 of its stat) reads 0 and the
// kernel gives its environment to root, as a zombie's. A walk that met one there took it for a live
// process of the run it could not read and failed with 2 (T37 of controller-p0-run.test.ts, at
// a Dispatch the capture had just killed). The row kills a child of 512 MiB, waits for that
// window, and asks the walk's two judgments of an unreadable environment, unread_may_carry and
// run_descendant, inside it: the child's line reaches this shell, so only its exit passes it. Each
// attempt counts only when the child is still inside the window after both answers; the whole
// walk takes longer than the window on a loaded host, its judgments a few milliseconds. A kernel
// that shows no sizes (field 23 reads 0 for this process too) cannot tell an exiting process, so
// there the row is skipped outside CI and failed under GITHUB_ACTIONS, naming why (hostGate).
const ownSize = Number(
  readFileSync("/proc/self/stat", "utf8")
    .replace(/^[\s\S]*\) /, "")
    .split(" ")[20]
);
const exiting = hostGate({
  programs: ["perl"],
  reason:
    ownSize > 0
      ? ""
      : "this kernel shows no process size in /proc/<pid>/stat (field 23), so an exiting process cannot be told",
});
exiting.test(
  "the walk's judgments pass a process of the run that is exiting, whose memory is gone and whose environment the kernel gives to root",
  () => {
    const r = run(`export LEGION_E2E_RUN=$work
shell_start=$(proc_start $$)
stat_fields() { local s=; { IFS= read -r -d '' s <"/proc/$1/stat"; } 2>/dev/null || :; if [ -n "$s" ]; then read -r -a fields <<<"\${s##*) }"; else fields=(gone); fi; }
for attempt in 1 2 3 4 5; do
  perl -e '$x = "x" x (512 << 20); open(my $f, ">", $ARGV[0]); close $f; sleep 300' "$work/ready.$attempt" &
  child=$!
  echo "pids $child"
  until_true 30 "the child's memory" test -e "$work/ready.$attempt"
  kill -KILL "$child"
  stat_fields "$child"
  while [ "\${fields[0]}" != gone ] && [ "\${fields[0]}" != Z ] && [ "\${fields[20]}" != 0 ]; do stat_fields "$child"; done
  if [ "\${fields[0]}" = gone ] || [ "\${fields[0]}" = Z ]; then wait "$child" 2>/dev/null; continue; fi
  carry=0
  unread_may_carry "$child" "$shell_start" || carry=$?
  descendant=0
  run_descendant "$child" "$shell_start" || descendant=$?
  readable=yes
  [ -r "/proc/$child/environ" ] || readable=no
  stat_fields "$child"
  after=\${fields[0]}/\${fields[20]:-}
  wait "$child" 2>/dev/null
  case $after in gone/* | Z/*) continue ;; esac
  echo "inside the exit window: environ readable $readable; unread_may_carry $carry; run_descendant $descendant"
  exit 0
done
echo "no attempt read the child inside its exit window"`);
    killed.push(...pidsIn(r.out.match(/^pids .*$/gm)?.join(" ") ?? ""));
    expect(r.err).toBe("");
    expect(r.out.replace(/^pids .*\n/gm, "")).toBe(
      "inside the exit window: environ readable no; unread_may_carry 1; run_descendant 1\n"
    );
  }
);
