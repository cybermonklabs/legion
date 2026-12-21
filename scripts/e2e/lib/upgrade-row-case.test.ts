import { afterEach, expect } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  abortedCase,
  firstSight,
  notYetExeced,
  readAbort,
  readSettled,
  unstagedByAbort,
} from "./upgrade-row-case";

const { test } = hostGate({ programs: ["bash", "grep", "jq", "mkfifo", "sleep"] });
const lib = join(import.meta.dir, "upgrade-row-case.sh");
const tree = join(import.meta.dir, "process-tree.sh");
const rig = join(import.meta.dir, "..", "upgrade-row.sh");
const helper = join(import.meta.dir, "..", "upgrade-row.ts");
const scratch = temporaryDirectories("upgrade-row-case-test");
const ISSUE = "UPG-2";
const SESSION = "a18d9b6e-25ac-4d01-bc7b-115faacaaee9";

/** Runs `script` in bash with the process tree's and this case library's functions. */
function bashRun(script: string, ...args: string[]) {
  return Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail; . "$1"; . "$2"; shift 2; ${script}`,
      "_",
      tree,
      lib,
      ...args,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
}

/** As bashRun, for a script that must succeed: its stdout. */
function bash(script: string, ...args: string[]): string {
  const run = bashRun(script, ...args);
  if (run.exitCode !== 0) throw new Error(`bash exited ${run.exitCode}: ${run.stderr.toString()}`);
  return run.stdout.toString().trim();
}

const live: Bun.Subprocess[] = [];
afterEach(() => {
  for (const process of live.splice(0)) process.kill();
});

/** A process alive until the row ends, with the start the process tree reads of it. */
function aliveProcess(): { pid: number; start: string } {
  const process = Bun.spawn(["sleep", "300"]);
  live.push(process);
  return { pid: process.pid, start: bash('proc_start "$1"', String(process.pid)) };
}

/** A process that has exited, with a start it no longer has. */
function exitedProcess(): { pid: number; start: string } {
  return { pid: Bun.spawnSync(["true"]).pid, start: "1" };
}

type Start = {
  pid: number;
  start: string;
  ppid: number;
  program: string;
  subcommand?: string;
  session?: string;
};

/** The start of the pane's `legion claude-bridge`, as the monitor records it. */
const bridgeStart = (bridge: { pid: number; start: string }): Start => ({
  ...bridge,
  ppid: 1,
  program: "legion",
  subcommand: "claude-bridge --",
});

/** The monitor's processes.jsonl of the given starts, in order, each of ISSUE. */
function processes(starts: readonly Start[]): string {
  const file = join(scratch(), "processes.jsonl");
  const lines = starts.map((each, at) =>
    JSON.stringify({
      at: 1797849304000 + at,
      kind: "start",
      issue: ISSUE,
      ...each,
      ...(each.session === undefined ? {} : { resume: true }),
    })
  );
  writeFileSync(file, `${lines.join("\n")}\n`);
  return file;
}

/** The pid of the record `pane_claude_of` picks, or "null". */
const picked = (file: string) =>
  bash('pane_claude_of "$1" "$2" | jq -r ".pid // \\"null\\""', file, ISSUE);

// A second generation as the tester's upgrade-aw run recorded it: the bridge's Claude Code alive,
// and a child of it that named the same session and exited at once, the newest start that names it.
test("the pane's Claude Code is the live one the bridge started, not its child that named the same session and exited", () => {
  const bridge = exitedProcess();
  const claude = aliveProcess();
  const child = exitedProcess();
  const file = processes([
    bridgeStart(bridge),
    { ...claude, ppid: bridge.pid, program: "claude", session: SESSION },
    { ...child, ppid: claude.pid, program: "claude", session: SESSION },
  ]);
  const naming = readFileSync(file, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as Start)
    .filter((each) => each.session !== undefined);
  expect(naming.at(-1)?.pid).toBe(child.pid);
  expect(picked(file)).toBe(String(claude.pid));
});

test("the pane's Claude Code is the bridge's child while a child of its own that names the same session still runs", () => {
  const bridge = exitedProcess();
  const claude = aliveProcess();
  const child = aliveProcess();
  const file = processes([
    bridgeStart(bridge),
    { ...claude, ppid: bridge.pid, program: "claude", session: SESSION },
    { ...child, ppid: claude.pid, program: "claude", session: SESSION },
  ]);
  expect(picked(file)).toBe(String(claude.pid));
});

test("a live Claude Code that names the session under a shell the pane's Claude Code ran is not the pane's", () => {
  const bridge = exitedProcess();
  const claude = aliveProcess();
  const shell = exitedProcess();
  const below = aliveProcess();
  const file = processes([
    bridgeStart(bridge),
    { ...claude, ppid: bridge.pid, program: "claude", session: SESSION },
    { ...below, ppid: shell.pid, program: "claude", session: SESSION },
  ]);
  expect(picked(file)).toBe(String(claude.pid));
});

test("a Claude Code whose parent is a legion process other than claude-bridge is not the pane's", () => {
  const shim = exitedProcess();
  const claude = aliveProcess();
  const file = processes([
    { ...shim, ppid: 1, program: "legion", subcommand: "worker-shim --path" },
    { ...claude, ppid: shim.pid, program: "claude", session: SESSION },
  ]);
  expect(picked(file)).toBe("null");
});

test("after a relaunch the pane's Claude Code is the new generation's, the earlier one gone", () => {
  const firstBridge = exitedProcess();
  const first = exitedProcess();
  const secondBridge = exitedProcess();
  const second = aliveProcess();
  const file = processes([
    bridgeStart(firstBridge),
    { ...first, ppid: firstBridge.pid, program: "claude", session: SESSION },
    bridgeStart(secondBridge),
    { ...second, ppid: secondBridge.pid, program: "claude", session: SESSION },
  ]);
  expect(picked(file)).toBe(String(second.pid));
});

test("while the earlier generation's Claude Code still runs after a relaunch, the pane's Claude Code is the new generation's", () => {
  const firstBridge = exitedProcess();
  const first = aliveProcess();
  const secondBridge = exitedProcess();
  const second = aliveProcess();
  const file = processes([
    bridgeStart(firstBridge),
    { ...first, ppid: firstBridge.pid, program: "claude", session: SESSION },
    bridgeStart(secondBridge),
    { ...second, ppid: secondBridge.pid, program: "claude", session: SESSION },
  ]);
  expect(picked(file)).toBe(String(second.pid));
});

test("with every Claude Code of the pane gone there is none to pick", () => {
  const bridge = exitedProcess();
  const gone = exitedProcess();
  const file = processes([
    bridgeStart(bridge),
    { ...gone, ppid: bridge.pid, program: "claude", session: SESSION },
  ]);
  expect(picked(file)).toBe("null");
});

// A live process the run starts shows an empty argv only in the instant of an exec, and an empty
// environment then, until the exec sets it up, or where it was started with none, which names no
// run and so leaves no record to read; so these rows run the monitor's rules themselves. The
// monitor reads the environment first, so a pass can find it empty and the argv, read after it,
// whole.
const shim = {
  exe: "/work/bin/legion",
  argv: ["/work/bin/legion", "worker-shim", "--path", "/usr/bin"],
};
const marked = new Map([["LEGION_E2E_RUN", "/work"]]);
const bridgeArgv = ["/work/bin/legion", "claude-bridge", "--"];

test("the monitor holds a process whose argv reads empty, as one caught mid-exec, and records one that reads as what it runs", () => {
  expect(notYetExeced({ env: marked, exe: "/work/bin/legion", argv: [] }, shim)).toBe(true);
  expect(notYetExeced({ env: marked, exe: "/work/bin/legion", argv: bridgeArgv }, shim)).toBe(
    false
  );
});

test("inside its bound the monitor holds a process whose environment reads empty, as one caught mid-exec, before it looks there for the run's mark", () => {
  const own = { env: new Map(), exe: "/work/bin/legion", argv: bridgeArgv };
  expect(firstSight(own, shim, "/work", () => false).verdict).toBe("hold");
});

test("past its bound the monitor passes over a process whose environment still reads empty, as one started with none", () => {
  const own = { env: new Map(), exe: "/work/bin/legion", argv: bridgeArgv };
  expect(firstSight(own, shim, "/work", () => true).verdict).toBe("ignore");
});

test("the monitor asks whether a hold has run its bound only of a process it would hold, so the hold's clock starts at the hold, not at first sight", () => {
  let asked = 0;
  const own = { env: marked, exe: "/work/bin/legion", argv: bridgeArgv };
  const sight = firstSight(own, shim, "/work", () => {
    asked += 1;
    return false;
  });
  expect(sight).toEqual({ verdict: "read", env: marked });
  expect(asked).toBe(0);
});

// The daemon's worker-shim forks the bridge, and until that fork execs claude-bridge it reads as
// the shim, binary and argv. Here the shim is bash under the name legion, so a subshell of it reads
// as the shim until it execs claude-bridge, which runs a Claude Code (bash under the name claude)
// that names its session. The monitor is a process of its own that reads /proc every 50 ms, so the
// scripts and the row wait on its record: the shim forks once the monitor has recorded it, and the
// subshell execs once the monitor has recorded a process the subshell started, so a pass of the
// monitor read the subshell before its exec.
test("a bridge the monitor first saw before its exec is recorded as claude-bridge, so its Claude Code is the pane's", async () => {
  const dir = scratch();
  const bash = realpathSync(Bun.which("bash") ?? "bash");
  for (const name of ["legion", "claude"]) {
    copyFileSync(bash, join(dir, name));
    chmodSync(join(dir, name), 0o755);
  }
  Bun.spawnSync(["mkfifo", join(dir, "hold")]);
  writeFileSync(join(dir, "run"), "");
  writeFileSync(
    join(dir, "worker-shim"),
    `recorded() {
  until grep -q "\\"pid\\":$1," "$OUT" 2>/dev/null; do
    [ -e "$DIR/run" ] || exit 0
    sleep 0.05
  done
}
recorded "$$"
(
  "$DIR/legion" marker &
  marker=$!
  recorded "$marker"
  exec "$DIR/legion" claude-bridge --
)
`
  );
  writeFileSync(
    join(dir, "marker"),
    'exec 3<>"$DIR/hold"\nwhile [ -e "$DIR/run" ]; do read -r -t 0.2 -u 3 _; done\n'
  );
  writeFileSync(
    join(dir, "claude-bridge"),
    `"$DIR/claude" -c 'exec 3<>"$1"; echo "$$" >"$0"; while [ -e "$2" ]; do read -r -t 0.2 -u 3 _; done' "$DIR/claude.pid" "$DIR/hold" "$DIR/run" --session-id "$SESSION"
:
`
  );
  const out = join(dir, "processes.jsonl");
  live.push(
    Bun.spawn(
      [
        process.execPath,
        helper,
        "monitor",
        "--out",
        out,
        "--mark",
        dir,
        "--legion",
        join(dir, "legion"),
        "--claude",
        join(dir, "claude"),
        "--plugin-wrapper",
        "plugin-bun",
      ],
      { stdout: "ignore", stderr: "ignore" }
    ),
    Bun.spawn([join(dir, "legion"), "worker-shim", "--path", "/usr/bin"], {
      cwd: dir,
      env: {
        ...process.env,
        LEGION_E2E_RUN: dir,
        LEGION_ISSUE: ISSUE,
        OUT: out,
        DIR: dir,
        SESSION,
      },
      stdout: "ignore",
      stderr: "ignore",
    })
  );
  const claudePid = join(dir, "claude.pid");
  try {
    const claude = await until(
      "the monitor's record of the Claude Code that names its session, and its pid",
      () =>
        existsSync(claudePid) &&
        readFileSync(out, "utf8").includes(`"session":"${SESSION}"`) &&
        readFileSync(claudePid, "utf8").trim()
    );
    expect(picked(out)).toBe(claude);
  } finally {
    // No process is killed by its pid, which may be another's once it has exited: each script of
    // the row runs while the run file exists, looking at it every 0.2 s at most, the fifo reads
    // between looks included, so it ends once this removes the file or the row's directory goes;
    // the bridge and the shim end with them.
    rmSync(join(dir, "run"));
  }
});

/** A case directory with a quiet the case reached and then its stop, both written by the shell
 *  helpers, and the times of a Send posted before the quiet and one posted after it. Both helpers
 *  stamp the ms clock, so the stop is written again until its time is past the quiet's. */
function stoppedCase() {
  const dir = scratch();
  bash('mark_settled "$1"', dir);
  const [settledAt] = readSettled(dir);
  if (settledAt === undefined) throw new Error(`mark_settled wrote no time to ${dir}/settled.txt`);
  do {
    bash(
      'printf "%s\\n%s" "$2" "$3" | mark_abort "$1"',
      dir,
      "case-M",
      "the pane's Claude Code 25674 is not the process the monitor recorded"
    );
  } while (!((readAbort(dir)?.at ?? 0) > settledAt));
  return { dir, before: settledAt - 1, after: settledAt + 1 };
}

test("a stopped case's Send that no quiet settled reads UNSTAGED, not its own verdict, and the case has no result", () => {
  const { dir, before, after } = stoppedCase();
  const abort = readAbort(dir);
  expect(abort?.check).toBe("case-M");
  expect(abort?.reason).toBe(
    "the pane's Claude Code 25674 is not the process the monitor recorded"
  );
  expect(unstagedByAbort(abort, readSettled(dir), after)).toStartWith(
    "UNSTAGED: the case stopped at case-M"
  );
  expect(unstagedByAbort(abort, readSettled(dir), before)).toBeUndefined();
  expect(abort === undefined ? "no stop" : abortedCase(abort)).toStartWith(
    "UNSTAGED: the case stopped at case-M"
  );
});

test("control: a case that did not stop keeps every Send's own verdict", () => {
  const dir = scratch();
  bash('mark_settled "$1"', dir);
  const posted = Date.now() + 1000;
  expect(readAbort(dir)).toBeUndefined();
  expect(unstagedByAbort(readAbort(dir), readSettled(dir), posted)).toBeUndefined();
});

/** The text of the rig's function NAME, cut from upgrade-row.sh, whose top level runs a whole
 *  upgrade when it is sourced. */
function rigFunction(name: string): string {
  const found = new RegExp(`^${name}\\(\\) \\{\\n[\\s\\S]*?^\\}$`, "m").exec(
    readFileSync(rig, "utf8")
  );
  if (found === null) throw new Error(`upgrade-row.sh holds no ${name}() { … } at a line's start`);
  return found[0];
}

/** Runs `step` as a step of case M under the rig's own `fail` and EXIT trap (`cleanup`), with what
 *  that trap collects and stops made no-ops, since the step started nothing: the case's evidence
 *  directory and the run's exit status. */
function rigStep(step: string) {
  const dir = scratch();
  const cev = join(dir, "case-M");
  mkdirSync(cev);
  const run = bashRun(
    `eval "$1"
cev=$2 work=$3 evidence=$3 check=case-M token='' judged=''
daemons=() tmux_servers=() databases=()
declare -A keeper_pids=() daemon_pids=()
r2_collect() { :; }
stop_pid() { :; }
stop_marked_processes() { :; }
trap cleanup EXIT
${step}`,
    `${rigFunction("fail")}\n${rigFunction("cleanup")}`,
    cev,
    join(dir, "work")
  );
  return { cev, exitCode: run.exitCode };
}

test("a case a failing command stopped under set -e, not fail, reads UNSTAGED, and so does each Send no quiet settled; the run still fails", () => {
  const posted = Date.now();
  const { cev, exitCode } = rigStep(
    'test -s "$cev/claim-final.json"\necho "the case went on past the failed command"'
  );
  expect(exitCode).toBe(1);
  const abort = readAbort(cev);
  expect(abort?.check).toBe("case-M");
  expect(abort?.reason).toBe('exit 1 at: test -s "$cev/claim-final.json"');
  expect(unstagedByAbort(abort, readSettled(cev), posted)).toStartWith(
    "UNSTAGED: the case stopped at case-M"
  );
  expect(abort === undefined ? "no stop" : abortedCase(abort)).toStartWith(
    "UNSTAGED: the case stopped at case-M"
  );
});

test("a case fail stopped keeps fail's own words, which the EXIT trap does not write over", () => {
  const { cev, exitCode } = rigStep(
    `fail "the pane's Claude Code 25674 is not the process the monitor recorded"`
  );
  expect(exitCode).toBe(1);
  expect(readAbort(cev)?.reason).toBe(
    "the pane's Claude Code 25674 is not the process the monitor recorded"
  );
});
