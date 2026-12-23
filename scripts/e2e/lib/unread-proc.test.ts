import { afterEach, expect, test } from "bun:test";
import { mkdtempSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { ownGroup, untilRunning } from "./own-group";
import { libRowBoundMs, rowWaits } from "./row-waits";
import { scriptFunctions } from "./script-functions";
import { heldPort, hostPidMaxMoved, pidMaxPerNamespace, probe, walks } from "./unread-proc-fixture";

const waits = rowWaits(libRowBoundMs);

const e2e = join(import.meta.dir, "..");
const root = join(e2e, "..", "..");
const dir = temporaryDirectory("unread-proc-test");
const perl = hostGate({ programs: ["perl"] });

const killed: number[] = [];
afterEach(() => {
  for (const pid of killed.splice(0)) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  }
});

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

function run(body: string) {
  const ran = Bun.spawnSync(["bash", "-c", `${rigPrelude()}\nmkdir -p "$work/logs"\n${body}`], {
    env: { PATH: process.env.PATH ?? "", TMPDIR: dir },
  });
  return { code: ran.exitCode, out: ran.stdout.toString(), err: ran.stderr.toString() };
}
const pidsIn = (out: string) => (out.match(/\b\d{2,}\b/g) ?? []).map(Number);
const goneOrRunning = `gone() { [ -z "$(proc_start "$1")" ]; }
state() { if gone "$1"; then echo gone; else echo running; fi; }`;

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

const states = scriptFunctions(join(e2e, "envoy-session-states.sh"));
const cleanStop = scriptFunctions(join(e2e, "clean-session-stop-tmux.sh"));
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
