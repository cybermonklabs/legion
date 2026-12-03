import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { procRootOf } from "./proc-root";
import { rowWaits, untilGone, untilTrue } from "./row-waits";
import { scriptAssignments, scriptFunctions } from "./script-functions";

// Stage 4b's `kill` end of one role: role_kill_sh signals the worker-shim of one role-init, and
// role_generation_ended watches the kill land on that role alone. role_kill_sh runs here on real
// processes this test starts: a stand-in role-init that leads a process group of its own, as the
// launcher starts role-init, whose children are a stand-in shim (argv `legion worker-shim`) and a
// helper the agent detached, both in the role-init's group, as runRoleShim runs the shim and the
// orphans it reaps. role_generation_ended runs as the script defines it, with the cluster reads
// stubbed.
const lib = join(import.meta.dir, "role-namespaces.sh");
const stage4b = join(import.meta.dir, "..", "stage4b-sandbox-tree.sh");
const fn = scriptFunctions(stage4b);
const snippet = scriptAssignments(stage4b);
const dir = temporaryDirectory("stage4b-role-kill-test");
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

// role_kill_sh reads every process of `${proc_root:-/proc}`: each row gives it a proc root of the
// row's own processes (lib/proc-root.ts), so its time is the row's and not the host's process
// count, which on a box of thousands of processes kept the scan past the row's bound. The waits
// below are on real processes (an exec, a SIGKILL's delivery) that no fake clock drives: each ends
// on its event, 20 s before the row's bound at the latest (lib/row-waits.ts).
const waits = rowWaits(120_000);
describe("role_kill_sh", () => {
  test("kills the shim alone and leaves its role-init and a helper in their group running", async () => {
    // setsid makes the stand-in role-init the leader of a session and a process group of its own,
    // and its children, started with no job control, stay in its group. It prints its own pid: a
    // setsid that forked would leave Bun's child a pid other than the role-init's.
    const init = Bun.spawn(
      [
        "setsid",
        "bash",
        "-c",
        `cd ${JSON.stringify(dir)} && mkfifo worker-shim
echo "init $$"
bash -c 'exec -a legion cat worker-shim' & echo "shim $!"
sleep 300 & echo "helper $!"
wait`,
      ],
      { stdout: "pipe" }
    );
    const reader = init.stdout.getReader();
    let out = "";
    while (!/helper \d+\n/.test(out)) {
      const { value, done } = await reader.read();
      if (done) throw new Error(`the stand-in role-init ended early: ${out}`);
      out += new TextDecoder().decode(value);
    }
    const roleInit = Number(/init (\d+)/.exec(out)?.[1]);
    const shim = Number(/shim (\d+)/.exec(out)?.[1]);
    const helper = Number(/helper (\d+)/.exec(out)?.[1]);
    // The process group a pid is in, field 5 of its /proc/<pid>/stat, read past the last `) `.
    const group = (pid: number) =>
      Number(
        readFileSync(`/proc/${pid}/stat`, "utf8")
          .replace(/^[\s\S]*\) /, "")
          .split(" ")[2]
      );
    try {
      // The shim's argv is in place once bash has exec'd.
      await untilTrue("the stand-in shim's argv to name worker-shim", waits.end(), () => {
        const argv = readFileSync(`/proc/${shim}/cmdline`, "utf8").split("\0");
        return argv[1] === "worker-shim" || `its argv is ${JSON.stringify(argv)}`;
      });
      // As in a pod: the role-init leads its group, and the shim and the helper are in it.
      expect([group(roleInit), group(shim), group(helper)]).toEqual([roleInit, roleInit, roleInit]);
      const lines = `. ${JSON.stringify(lib)}\nsh -c "$role_kill_sh" role-kill ${roleInit}`;
      const kill = Bun.spawnSync(["bash", "-c", lines], {
        env: { ...process.env, proc_root: procRootOf(dir, [roleInit, shim, helper]) },
      });
      expect(kill.stderr.toString()).toBe("");
      expect(kill.exitCode).toBe(0);
      await untilGone(shim, "the stand-in shim role_kill_sh signals", waits.end());
      expect({ roleInit: alive(roleInit), helper: alive(helper) }).toEqual({
        roleInit: true,
        helper: true,
      });
    } finally {
      // Only the processes this test started, by the pids it recorded.
      for (const pid of [helper, shim, roleInit, init.pid]) {
        if (pid > 0 && alive(pid)) process.kill(pid, "SIGKILL");
      }
      await init.exited;
    }
  });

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

describe("role_generation_ended", () => {
  let runs = 0;
  // BEFORE is the pod's role generations at the kill, AFTER what a poll reads; OP is the pod uid
  // the poll's `op get pod` prints, `fails` for a read that exits 1 with nothing printed, or the
  // empty string for the pod the API server answers for and does not have (`--ignore-not-found`).
  // The op stub records its arguments, so the read's own `--ignore-not-found` is proved too.
  function poll(before: string, after: string, op = "uid-a") {
    const evidence = join(dir, `evidence-${++runs}`);
    const args = join(dir, `op-args-${runs}.txt`);
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -euo pipefail
mkdir -p ${JSON.stringify(evidence)}
evidence=${JSON.stringify(evidence)}
ended_pod=pod-a ended_pod_uid=uid-a ended_role=implementer ended_generation=2 ended_identity=container-1
ended_peers=$(awk '$1 != "implementer"' <<<"$BEFORE")
op() { echo "$*" >>${JSON.stringify(args)}; [ "$OP" != fails ] || return 1; echo "$OP"; }
roles_container_identity() { echo container-1; }
role_inits() { printf '%s' "$AFTER"; }
${fn("role_generation_ended")}
if role_generation_ended; then echo ended; else echo waiting; fi`,
      ],
      { env: { PATH: process.env.PATH ?? "", HOME: home, BEFORE: before, AFTER: after, OP: op } }
    );
    expect(result.stderr.toString()).toBe("");
    const violation = join(evidence, "pane-endpoint-violation.txt");
    return {
      out: result.stdout.toString(),
      violation: existsSync(violation) ? readFileSync(violation, "utf8") : "",
      op: existsSync(args) ? readFileSync(args, "utf8") : "",
    };
  }
  const before = "architect 1 10\nimplementer 2 20\nplanner 1 30\n";
  // Every poll reads the pod with --ignore-not-found, so a pod the kill deleted reads empty
  // rather than failing.
  const read = "get pod pod-a -o jsonpath={.metadata.uid} --ignore-not-found\n";

  test("the killed generation still running is a wait", () => {
    expect(poll(before, before)).toEqual({ out: "waiting\n", violation: "", op: read });
  });

  test("the killed generation gone, every peer as it was, is the end", () => {
    expect(poll(before, "architect 1 10\nplanner 1 30\n")).toEqual({
      out: "ended\n",
      violation: "",
      op: read,
    });
  });

  test("a sibling's first launch meanwhile is no violation", () => {
    expect(poll(before, "architect 1 10\nplanner 1 30\ntester 1 40\n")).toEqual({
      out: "ended\n",
      violation: "",
      op: read,
    });
  });

  test("a pod read that fails is a wait, no violation", () => {
    expect(poll(before, "architect 1 10\nplanner 1 30\n", "fails")).toEqual({
      out: "waiting\n",
      violation: "",
      op: read,
    });
  });

  // A kill that took the whole pod is the loudest violation of all, and the one a wait would hide
  // behind its own timeout: the pod is gone, so no later poll can ever say more.
  test("a pod the kill deleted is a violation naming it, never a wait for the pod to come back", () => {
    const result = poll(before, "", "");
    expect(result.out).toBe("waiting\n");
    expect(result.violation).toBe(
      "the kill of implementer generation 2 deleted pod pod-a (uid uid-a)\n"
    );
  });

  test("a pod of another uid is a violation", () => {
    const result = poll(before, before, "uid-b");
    expect(result.out).toBe("waiting\n");
    expect(result.violation).toContain("replaced pod uid-a");
  });

  test("a peer gone or replaced is a violation naming it", () => {
    const result = poll(before, "architect 2 11\nplanner 1 30\n");
    expect(result.out).toBe("waiting\n");
    expect(result.violation).toContain(
      "ended another role's generation in pod pod-a: gone architect 1 10;"
    );
  });
});

// The teardown removes full-agent-negative's workspace file with the planner killed: the removal
// must not go through the planner's namespaces, which a killed planner no longer has.
describe("remove_negative_config", () => {
  function teardown(pod: string) {
    const result = Bun.spawnSync([
      "bash",
      "-c",
      `set -euo pipefail
negative_config_pod=${JSON.stringify(pod)} negative_config_workspace=/legion/workspaces/o/r/legsmoke-3
pod_exec() { echo "no role-init of $2 runs in this container" >&2; return 1; }
roles_exec() { echo "roles_exec $*"; }
${fn("remove_negative_config")}
remove_negative_config && echo removed`,
    ]);
    return { out: result.stdout.toString(), code: result.exitCode };
  }

  test("removes the file in the roles container, no planner needed", () => {
    expect(teardown("pod-3")).toEqual({
      out: "roles_exec pod-3 rm -f /legion/workspaces/o/r/legsmoke-3/.omp/config.yml\nremoved\n",
      code: 0,
    });
  });

  test("no file written is nothing to remove", () => {
    expect(teardown("")).toEqual({ out: "removed\n", code: 0 });
  });
});

// The pod-side /proc readers run here against a fake /proc tree (proc_root), never the host's: a
// Legion role running on the host has a real `legion worker-shim` with an `omp` child, which a scan
// of the host's /proc would find.
interface FakeProc {
  pid: number;
  ppid: number;
  argv: string[];
}
function fakeProc(name: string, procs: FakeProc[]): string {
  const root = join(dir, `proc-${name}`);
  for (const p of procs) {
    const d = join(root, String(p.pid));
    mkdirSync(d, { recursive: true });
    writeFileSync(join(d, "cmdline"), `${p.argv.join("\0")}\0`);
    writeFileSync(join(d, "status"), `Name:\t${p.argv[0]}\nPid:\t${p.pid}\nPPid:\t${p.ppid}\n`);
  }
  return root;
}
function runSnippet(definition: string, call: string, root: string) {
  const r = Bun.spawnSync(["bash", "-c", `${definition}\n${call}`], {
    env: { PATH: process.env.PATH ?? "", HOME: home, proc_root: root },
  });
  return { out: r.stdout.toString().trim(), err: r.stderr.toString().trim(), code: r.exitCode };
}

// agent_pid_sh finds a role's Oh My Pi by the same rule: the process whose argv[0] is omp under a
// parent whose argv[1] is worker-shim.
describe("agent_pid_sh", () => {
  const def = snippet("agent_pid_sh");
  const probe = (root: string) =>
    runSnippet(def, `sh -c "$agent_pid_sh"'\n    echo "$pid $proc"'`, root);

  test("finds the one Oh My Pi whose parent's argv[1] is worker-shim, in the proc root it is given", () => {
    const root = fakeProc("agent-one", [
      { pid: 1, ppid: 0, argv: ["legion", "launcher", "role-init", "--role", "planner"] },
      { pid: 7, ppid: 1, argv: ["/opt/legion/bin/legion", "worker-shim", "--", "omp"] },
      { pid: 9, ppid: 7, argv: ["omp", "--mode", "rpc"] },
      { pid: 12, ppid: 9, argv: ["bash", "-c", "omp"] },
    ]);
    expect(probe(root)).toEqual({ out: `9 ${root}`, err: "", code: 0 });
  });

  test("a parent naming worker-shim in a later argv word holds no agent", () => {
    const root = fakeProc("agent-later", [
      { pid: 1, ppid: 0, argv: ["legion", "launcher", "--role", "worker-shim"] },
      { pid: 9, ppid: 1, argv: ["omp"] },
    ]);
    const run = probe(root);
    expect(run.err).toBe("no Oh My Pi under a legion worker-shim");
    expect(run.code).toBe(1);
  });

  test("two Oh My Pi processes under worker-shims are refused, both named", () => {
    const root = fakeProc("agent-two", [
      { pid: 7, ppid: 1, argv: ["legion", "worker-shim"] },
      { pid: 9, ppid: 7, argv: ["/usr/bin/omp"] },
      { pid: 17, ppid: 1, argv: ["legion", "worker-shim"] },
      { pid: 19, ppid: 17, argv: ["omp"] },
    ]);
    const run = probe(root);
    expect(run.err).toMatch(
      /^more than one Oh My Pi under a legion worker-shim: pids (9 and 19|19 and 9)$/
    );
    expect(run.code).toBe(1);
  });
});

describe("role_shims_sh", () => {
  test("lists every argv[1] worker-shim of the proc root it is given, and no later-word one", () => {
    const root = fakeProc("shims", [
      { pid: 7, ppid: 1, argv: ["legion", "worker-shim"] },
      { pid: 8, ppid: 1, argv: ["bash", "-c", "x", "worker-shim"] },
      { pid: 17, ppid: 1, argv: ["legion", "worker-shim"] },
    ]);
    const run = runSnippet(snippet("role_shims_sh"), 'sh -c "$role_shims_sh"', root);
    expect(run.out.split("\n").sort()).toEqual(["17", "7"]);
    expect(run.code).toBe(0);
  });
});

describe("role_inits_sh", () => {
  test("prints ROLE GENERATION PID for each role-init of the proc root it is given", () => {
    const root = fakeProc("inits", [
      { pid: 1, ppid: 0, argv: ["legion", "launcher", "--roles-dir", "/r", "--role", "planner"] },
      {
        pid: 20,
        ppid: 1,
        argv: [
          "legion",
          "launcher",
          "role-init",
          "--role",
          "planner",
          "--generation",
          "3",
          "--",
          "x",
        ],
      },
      {
        pid: 30,
        ppid: 1,
        argv: ["legion", "launcher", "role-init", "--generation", "1", "--", "--role", "tester"],
      },
    ]);
    const run = runSnippet(snippet("role_inits_sh"), 'sh -c "$role_inits_sh"', root);
    expect(run).toEqual({ out: "planner 3 20", err: "", code: 0 });
  });
});

// role_enter_sh's refusals before its first nsenter, read from a fake tree; both hops run end to
// end, with a stand-in nsenter, in the tests further down.
describe("role_enter_sh finds the role-init in the proc root it is given", () => {
  const def = `. ${JSON.stringify(lib)}`;
  test("none of the role is refused, a --role after the shim's -- not counted", () => {
    const root = fakeProc("enter-none", [
      {
        pid: 20,
        ppid: 1,
        argv: ["legion", "launcher", "role-init", "--role", "tester", "--", "--role", "planner"],
      },
    ]);
    const run = runSnippet(def, 'sh -c "$role_enter_sh" role-enter planner true', root);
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
    const run = runSnippet(def, 'sh -c "$role_enter_sh" role-enter planner true', root);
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
function runEntered(definition: string, call: string, root: string, bin: string) {
  const r = Bun.spawnSync(["bash", "-c", `${definition}\n${call}`], {
    env: { PATH: `${bin}:${process.env.PATH}`, HOME: home, proc_root: root },
  });
  return { out: r.stdout.toString().trim(), err: r.stderr.toString().trim(), code: r.exitCode };
}
const enterTree = (name: string, shims: FakeProc[]) =>
  fakeProc(name, [
    { pid: 1, ppid: 0, argv: ["legion", "launcher", "role-init", "--role", "planner"] },
    ...shims,
  ]);

describe("role_shim_sh", () => {
  const def = `. ${JSON.stringify(lib)}`;
  test("enters the child of PID 1 whose argv[1] is worker-shim, not a later-word one", () => {
    const root = enterTree("shim-one", [
      { pid: 6, ppid: 1, argv: ["bash", "-c", "x", "worker-shim"] },
      { pid: 7, ppid: 1, argv: ["/opt/legion/bin/legion", "worker-shim", "--", "omp"] },
      { pid: 8, ppid: 7, argv: ["legion", "worker-shim"] },
    ]);
    const { bin, log } = fakeNsenter("shim-one");
    const run = runEntered(def, 'sh -c "$role_shim_sh" role-shim planner echo in', root, bin);
    expect(run).toEqual({ out: "in", err: "", code: 0 });
    expect(readFileSync(log, "utf8")).toBe("7\n");
  });

  test("no shim is refused", () => {
    const root = enterTree("shim-none", [
      { pid: 6, ppid: 1, argv: ["bash", "-c", "x", "worker-shim"] },
    ]);
    const { bin } = fakeNsenter("shim-none");
    const run = runEntered(def, 'sh -c "$role_shim_sh" role-shim planner echo in', root, bin);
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
    const run = runEntered(def, 'sh -c "$role_shim_sh" role-shim planner echo in', root, bin);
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
    const run = runEntered(
      `. ${JSON.stringify(lib)}`,
      'sh -c "$role_enter_sh" role-enter planner sh -c \'echo "$0 $1"\' a "b c"',
      root,
      bin
    );
    expect(run).toEqual({ out: "a b c", err: "", code: 0 });
    expect(readFileSync(log, "utf8")).toBe("1\n7\n");
  });
});

// multi-repo-acceptance.sh's as_role_probe enters its role through role_enter_sh: run with kubectl
// exec stubbed to run its command here, with the fake tree as the pod's /proc (kubectl exec passes
// the caller's environment on to nothing, so as_role_probe's own proc_root never reaches the pod),
// it reaches the role's worker-shim and hands python3 the probe on stdin with its arguments.
describe("as_role_probe", () => {
  const multi = join(import.meta.dir, "..", "multi-repo-acceptance.sh");
  test("runs the probe in the role's worker-shim", () => {
    const root = enterTree("probe", [{ pid: 7, ppid: 1, argv: ["legion", "worker-shim"] }]);
    const { bin, log } = fakeNsenter("probe");
    writeFileSync(
      join(bin, "kubectl"),
      `#!/bin/sh\nwhile [ "$1" != -- ]; do shift; done\nshift\nproc_root=${root} exec "$@"\n`,
      { mode: 0o755 }
    );
    writeFileSync(join(bin, "python3"), '#!/bin/sh\necho "$*"\ncat\n', { mode: 0o755 });
    const probeScript = join(dir, "as-role.py");
    writeFileSync(probeScript, "PROBE\n");
    const run = runEntered(
      `. ${JSON.stringify(lib)}
as_role_script=${JSON.stringify(probeScript)} LEGION_E2E_REPO_T=t/r LEGION_E2E_REPO_O=o/r o_owner=o
${scriptFunctions(multi)("as_role_probe")}`,
      "as_role_probe pod-x planner /proc https://github.com/o/r /trusted",
      root,
      bin
    );
    expect(run).toEqual({
      out: "-I - /proc t/r o/r o https://github.com/o/r /trusted\nPROBE",
      err: "",
      code: 0,
    });
    expect(readFileSync(log, "utf8")).toBe("1\n7\n");
  });
});

describe("role_kill_sh reads the proc root it is given", () => {
  const def = `. ${JSON.stringify(lib)}`;
  test("two worker-shims of the role-init are refused, nothing signalled", () => {
    const root = fakeProc("kill-two", [
      { pid: 7, ppid: 5, argv: ["legion", "worker-shim"] },
      { pid: 17, ppid: 5, argv: ["legion", "worker-shim"] },
    ]);
    const run = runSnippet(def, 'sh -c "$role_kill_sh" role-kill 5', root);
    // The shell's glob lists 17 before 7.
    expect(run).toEqual({ out: "", err: "role-init 5 runs two worker-shims: 17 and 7", code: 1 });
  });
});
