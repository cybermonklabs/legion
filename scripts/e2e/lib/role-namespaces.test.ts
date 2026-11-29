import { afterEach, beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { ownGroup } from "./own-group";
import { procRootOf } from "./proc-root";
import { rowWaits, stateOf, untilGone, untilTrue } from "./row-waits";

// The POSIX sh programs of role-namespaces.sh that reach one role of an issue pod. role_kill_sh
// sends SIGKILL to every process of one role-init's process group but the role-init, the group
// runRoleShim (internal/launcher/roleinit_linux.go) runs the worker-shim in since
// cybermonklabs/legion#5173. It runs here on real processes this test starts, a stand-in
// role-init leading a group of its own whose members are a stand-in shim (argv `legion
// worker-shim`), the shim's child and a helper the agent detached, beside a child in a session of
// its own; and on fake /proc trees, for its refusals and for the members of the group it signals.
// role_enter_sh and its second hop, role_shim_sh, run on fake /proc trees with a stand-in nsenter.
const lib = join(import.meta.dir, "role-namespaces.sh");
const dir = temporaryDirectory("role-namespaces-test");
// The home every bash this file starts runs under, so none of them reads the caller's. The
// children below take PATH, this home and the case's own names, and nothing else of the caller's.
const home = join(dir, "home");
beforeAll(() => {
  mkdirSync(home, { recursive: true });
});

const alive = (pid: number) => {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
};
// running is a process that has not ended: neither gone nor a zombie (stateOf).
const running = (pid: number) => !["gone", "Z", "X"].includes(stateOf(pid));
// groupOf is the process group /proc/<pid>/stat reads for pid (its fifth field).
const groupOf = (pid: number) =>
  readFileSync(`/proc/${pid}/stat`, "utf8")
    .replace(/^[\s\S]*\) /, "")
    .split(" ")[2];

// role_kill_sh reads every process of `${proc_root:-/proc}`: each row gives it a proc root of the
// row's own processes (lib/proc-root.ts), so its time is the row's and not the host's process
// count, which on a box of thousands of processes kept the scan past the row's bound. The waits
// below are on real processes (an exec, a SIGKILL's delivery) that no fake clock drives: each ends
// on its event, 20 s before the row's bound at the latest (lib/row-waits.ts).
const waits = rowWaits(120_000);
// perl and setsid: the first row starts its stand-in role-init as the leader of a process group of
// its own (ownGroup, lib/own-group.ts) and one child of it in a session of its own (setsid); a host
// without either skips that row by name outside CI and fails it by name under GITHUB_ACTIONS
// (hostGate).
const host = hostGate({ programs: ["perl", "setsid"] });
describe("role_kill_sh", () => {
  host.test(
    "kills every member of the role-init's group but the role-init, and no other",
    async () => {
      const init = Bun.spawn(
        ownGroup([
          "bash",
          "-c",
          `cd ${JSON.stringify(dir)} && mkfifo worker-shim
bash -c 'sleep 300 & echo "agent $!"; exec -a legion cat worker-shim' & echo "shim $!"
sleep 300 & echo "helper $!"
setsid sleep 300 & echo "outside $!"
wait`,
        ]),
        { stdout: "pipe" }
      );
      const names = ["shim", "agent", "helper", "outside"];
      const reader = init.stdout.getReader();
      let out = "";
      while (!names.every((name) => new RegExp(`^${name} \\d+$`, "m").test(out))) {
        const { value, done } = await reader.read();
        if (done) throw new Error(`the stand-in role-init ended early: ${out}`);
        out += new TextDecoder().decode(value);
      }
      const pidOf = (name: string) => Number(new RegExp(`^${name} (\\d+)$`, "m").exec(out)?.[1]);
      const shim = pidOf("shim");
      const agent = pidOf("agent");
      const helper = pidOf("helper");
      const outside = pidOf("outside");
      try {
        // The shim's argv is in place once bash has exec'd cat, and the outside child is out of the
        // stand-in's group once setsid has run.
        await untilTrue("the stand-in shim's argv to name worker-shim", waits.end(), () => {
          const argv = readFileSync(`/proc/${shim}/cmdline`, "utf8").split("\0");
          return argv[1] === "worker-shim" || `its argv is ${JSON.stringify(argv)}`;
        });
        await untilTrue("the outside child to lead a session of its own", waits.end(), () => {
          const group = groupOf(outside);
          return group === String(outside) || `its process group is ${group}`;
        });
        for (const pid of [shim, agent, helper]) expect(groupOf(pid)).toBe(String(init.pid));
        const lines = `. ${JSON.stringify(lib)}\nsh -c "$role_kill_sh" role-kill ${init.pid}`;
        const kill = Bun.spawnSync(["bash", "-c", lines], {
          env: {
            ...process.env,
            proc_root: procRootOf(dir, [init.pid, shim, agent, helper, outside]),
          },
        });
        expect(kill.stderr.toString()).toBe("");
        expect(kill.exitCode).toBe(0);
        await untilGone(shim, "the stand-in shim role_kill_sh signals", waits.end());
        await untilGone(agent, "the stand-in shim's child role_kill_sh signals", waits.end());
        await untilGone(
          helper,
          "the detached helper in the group role_kill_sh signals",
          waits.end()
        );
        expect(running(init.pid)).toBe(true);
        expect(running(outside)).toBe(true);
      } finally {
        // Only the processes this test started, by the pids it recorded.
        for (const pid of [outside, helper, agent, shim, init.pid]) {
          if (alive(pid)) process.kill(pid, "SIGKILL");
        }
        await init.exited;
      }
    }
  );

  test("a role-init with no worker-shim child is refused, nothing signalled", () => {
    const lines = `. ${JSON.stringify(lib)}
sleep 300 & h=$!
own=$(mktemp -d); ln -s "/proc/$$" "$own/$$"; ln -s "/proc/$h" "$own/$h"
proc_root=$own sh -c "$role_kill_sh" role-kill $$; rc=$?
rm -r "$own"
kill -0 $h && echo "helper alive"
kill -KILL $h
exit $rc`;
    const kill = Bun.spawnSync(["bash", "-c", lines]);
    expect(kill.exitCode).toBe(1);
    expect(kill.stderr.toString()).toContain("runs no worker-shim");
    expect(kill.stdout.toString()).toBe("helper alive\n");
  });

  test("a child naming worker-shim in a later argv word is not the shim", () => {
    // argv `bash -c <script> worker-shim`: worker-shim is argv[3], not argv[1]. The decoy waits in
    // bash's builtin read on a FIFO it holds open itself, so it starts no process of its own. The
    // kill waits until the decoy runs its own argv, not its parent's, which bash's fork carries until
    // the exec: a decoy asked about before then would be a decoy in name only.
    const fifo = join(dir, "decoy.fifo");
    const lines = `. ${JSON.stringify(lib)}
mkfifo ${JSON.stringify(fifo)}
bash -c 'exec 3<>"$1"; read -r -t 300 -u 3 _' worker-shim ${JSON.stringify(fifo)} & h=$!
end=$((SECONDS + ${waits.secondsLeft()}))
until mapfile -d '' -t argv 2>/dev/null <"/proc/$h/cmdline" && [ "\${argv[3]-}" = worker-shim ]; do
  [ "$SECONDS" -lt "$end" ] || { echo "the decoy $h did not run its own argv by the end of the row's waits" >&2; kill -KILL $h; exit 2; }
  sleep 0.05
done
own=$(mktemp -d); ln -s "/proc/$$" "$own/$$"; ln -s "/proc/$h" "$own/$h"
proc_root=$own sh -c "$role_kill_sh" role-kill $$; rc=$?
rm -r "$own"
kill -0 $h && echo "decoy alive"
kill -KILL $h
exit $rc`;
    const kill = Bun.spawnSync(["bash", "-c", lines]);
    expect(kill.exitCode).toBe(1);
    expect(kill.stderr.toString()).toContain("runs no worker-shim");
    expect(kill.stdout.toString()).toBe("decoy alive\n");
  });
});

// The rows below read a fake /proc tree (proc_root), never the host's: a Legion role running on
// the host has a real `legion worker-shim` with an `omp` child, which a scan of the host's /proc
// would find.
interface FakeProc {
  pid: number;
  ppid: number;
  argv: string[];
  pgrp?: number;
}
function fakeProc(name: string, procs: FakeProc[]): string {
  const root = join(dir, `proc-${name}`);
  for (const p of procs) {
    const d = join(root, String(p.pid));
    mkdirSync(d, { recursive: true });
    writeFileSync(join(d, "cmdline"), `${p.argv.join("\0")}\0`);
    writeFileSync(join(d, "status"), `Name:\t${p.argv[0]}\nPid:\t${p.pid}\nPPid:\t${p.ppid}\n`);
    writeFileSync(join(d, "stat"), `${p.pid} (${p.argv[0]}) S ${p.ppid} ${p.pgrp ?? p.pid} 0\n`);
  }
  return root;
}
const definition = `. ${JSON.stringify(lib)}`;
function runSnippet(call: string, root: string, bin?: string) {
  const path = process.env.PATH ?? "";
  const r = Bun.spawnSync(["bash", "-c", `${definition}\n${call}`], {
    env: { PATH: bin === undefined ? path : `${bin}:${path}`, HOME: home, proc_root: root },
  });
  return { out: r.stdout.toString().trim(), err: r.stderr.toString().trim(), code: r.exitCode };
}

// role_enter_sh's refusals before its first nsenter; both hops run end to end, with a stand-in
// nsenter, in the rows further down.
describe("role_enter_sh finds the role-init in the proc root it is given", () => {
  test("none of the role is refused, a --role after the shim's -- not counted", () => {
    const root = fakeProc("enter-none", [
      {
        pid: 20,
        ppid: 1,
        argv: ["legion", "launcher", "role-init", "--role", "tester", "--", "--role", "planner"],
      },
    ]);
    const run = runSnippet('sh -c "$role_enter_sh" role-enter planner true', root);
    expect(run).toEqual({
      out: "",
      err: "no role-init of planner runs in this container",
      code: 1,
    });
  });

  test("two of the role are refused, both named", () => {
    const root = fakeProc("enter-two", [
      { pid: 20, ppid: 1, argv: ["legion", "launcher", "role-init", "--role", "planner"] },
      { pid: 30, ppid: 1, argv: ["legion", "launcher", "role-init", "--role", "planner"] },
    ]);
    const run = runSnippet('sh -c "$role_enter_sh" role-enter planner true', root);
    expect(run.err).toBe("two role-init processes of planner run in this container: 20 and 30");
    expect(run.code).toBe(1);
  });
});

// role_enter_sh end to end against a fake tree, with a stand-in nsenter on PATH that records the
// pid it enters and runs the rest of its argv here: the second hop (role_shim_sh) then reads the
// same fake tree, so it must take the role-init's child whose argv[1] is worker-shim.
function fakeNsenter(name: string): { bin: string; log: string } {
  const bin = join(dir, `bin-${name}`);
  const log = join(dir, `nsenter-${name}.log`);
  mkdirSync(bin, { recursive: true });
  writeFileSync(
    join(bin, "nsenter"),
    `#!/bin/sh\nwhile [ "$1" != -- ]; do [ "$1" = -t ] && echo "$2" >>"${log}"; shift; done\nshift\nexec "$@"\n`,
    { mode: 0o755 }
  );
  return { bin, log };
}
const enterTree = (name: string, shims: FakeProc[]) =>
  fakeProc(name, [
    { pid: 1, ppid: 0, argv: ["legion", "launcher", "role-init", "--role", "planner"] },
    ...shims,
  ]);

describe("role_shim_sh", () => {
  test("enters the child of PID 1 whose argv[1] is worker-shim, not a later-word one", () => {
    const root = enterTree("shim-one", [
      { pid: 6, ppid: 1, argv: ["bash", "-c", "x", "worker-shim"] },
      { pid: 7, ppid: 1, argv: ["/opt/legion/bin/legion", "worker-shim", "--", "omp"] },
      { pid: 8, ppid: 7, argv: ["legion", "worker-shim"] },
    ]);
    const { bin, log } = fakeNsenter("shim-one");
    const run = runSnippet('sh -c "$role_shim_sh" role-shim planner echo in', root, bin);
    expect(run).toEqual({ out: "in", err: "", code: 0 });
    expect(readFileSync(log, "utf8")).toBe("7\n");
  });

  test("no shim is refused", () => {
    const root = enterTree("shim-none", [
      { pid: 6, ppid: 1, argv: ["bash", "-c", "x", "worker-shim"] },
    ]);
    const { bin } = fakeNsenter("shim-none");
    const run = runSnippet('sh -c "$role_shim_sh" role-shim planner echo in', root, bin);
    expect(run).toEqual({
      out: "",
      err: "no worker-shim runs in the namespaces of planner",
      code: 1,
    });
  });

  test("two shims are refused, both named", () => {
    const root = enterTree("shim-two", [
      { pid: 7, ppid: 1, argv: ["legion", "worker-shim"] },
      { pid: 17, ppid: 1, argv: ["legion", "worker-shim"] },
    ]);
    const { bin } = fakeNsenter("shim-two");
    const run = runSnippet('sh -c "$role_shim_sh" role-shim planner echo in', root, bin);
    // The shell's glob lists 17 before 7.
    expect(run.err).toBe("two worker-shims run in the namespaces of planner: 17 and 7");
    expect(run.code).toBe(1);
  });
});

describe("role_enter_sh runs both hops", () => {
  test("enters the role-init, then its argv[1] worker-shim, and runs the command there", () => {
    const root = enterTree("enter-both", [
      { pid: 6, ppid: 1, argv: ["bash", "-c", "x", "worker-shim"] },
      { pid: 7, ppid: 1, argv: ["legion", "worker-shim"] },
    ]);
    const { bin, log } = fakeNsenter("enter-both");
    const run = runSnippet(
      'sh -c "$role_enter_sh" role-enter planner sh -c \'echo "$0 $1"\' a "b c"',
      root,
      bin
    );
    expect(run).toEqual({ out: "a b c", err: "", code: 0 });
    expect(readFileSync(log, "utf8")).toBe("1\n7\n");
  });
});

// The rows below whose role_kill_sh would signal give their fake trees the pids of sleeps this
// file starts: a SIGKILL it sends reaches one of them and nothing else of the host, and the row
// reads which of them ended. The tree's files, not the sleeps, say what each process is.
describe("role_kill_sh reads the proc root it is given", () => {
  const started: number[] = [];
  afterEach(() => {
    for (const pid of started.splice(0)) {
      if (alive(pid)) process.kill(pid, "SIGKILL");
    }
  });
  const sleeps = (count: number) =>
    Array.from({ length: count }, () => {
      const { pid } = Bun.spawn(["sleep", "300"], { stdout: "ignore", stderr: "ignore" });
      started.push(pid);
      return pid;
    });
  const initArgv = ["legion", "launcher", "role-init", "--role", "planner"];

  test("two worker-shims of the role-init are refused, nothing signalled", () => {
    const root = fakeProc("kill-two", [
      { pid: 7, ppid: 5, argv: ["legion", "worker-shim"] },
      { pid: 17, ppid: 5, argv: ["legion", "worker-shim"] },
    ]);
    const run = runSnippet('sh -c "$role_kill_sh" role-kill 5', root);
    // The shell's glob lists 17 before 7.
    expect(run).toEqual({ out: "", err: "role-init 5 runs two worker-shims: 17 and 7", code: 1 });
  });

  test("a shim in a process group of its own is refused, nothing signalled", () => {
    // The helper the agent detached stays in the role-init's group, so a kill that went on past
    // the refusal would end it.
    const [init, shim, agent, helper] = sleeps(4);
    const root = fakeProc("kill-own-group", [
      { pid: init, ppid: 1, argv: initArgv },
      { pid: shim, ppid: init, argv: ["legion", "worker-shim"] },
      { pid: agent, ppid: shim, pgrp: shim, argv: ["omp"] },
      { pid: helper, ppid: init, pgrp: init, argv: ["sleep", "300"] },
    ]);
    const run = runSnippet(`sh -c "$role_kill_sh" role-kill ${init}`, root);
    expect(run).toEqual({
      out: "",
      err: `the shim ${shim} of role-init ${init} is in process group ${shim}, not in group ${init}`,
      code: 1,
    });
    expect([init, shim, agent, helper].filter((pid) => !running(pid))).toEqual([]);
  });

  test("the role-init's group of the init, the shim and its child: each but the init signalled", async () => {
    const [init, shim, agent] = sleeps(3);
    const root = fakeProc("kill-members", [
      { pid: init, ppid: 1, argv: initArgv },
      { pid: shim, ppid: init, pgrp: init, argv: ["legion", "worker-shim"] },
      { pid: agent, ppid: shim, pgrp: init, argv: ["omp"] },
    ]);
    const run = runSnippet(`sh -c "$role_kill_sh" role-kill ${init}`, root);
    expect(run).toEqual({ out: "", err: "", code: 0 });
    await untilGone(shim, "the shim role_kill_sh signals", waits.end());
    await untilGone(agent, "the shim's child role_kill_sh signals", waits.end());
    expect(running(init)).toBe(true);
  });
});
