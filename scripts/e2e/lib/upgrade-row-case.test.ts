import { afterEach, expect } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { abortedCase, readAbort, readSettled, unstagedByAbort } from "./upgrade-row-case";

const { test } = hostGate({ programs: ["bash", "jq", "sleep"] });
const lib = join(import.meta.dir, "upgrade-row-case.sh");
const tree = join(import.meta.dir, "process-tree.sh");
const scratch = temporaryDirectories("upgrade-row-case-test");
const ISSUE = "UPG-2";
const SESSION = "a18d9b6e-25ac-4d01-bc7b-115faacaaee9";

/** Runs `script` in bash with the process tree's and this case library's functions. */
function bash(script: string, ...args: string[]): string {
  const run = Bun.spawnSync(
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

type Start = { pid: number; start: string; ppid: number; program: string; session?: string };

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

/** The record the rig picked before: the last start of ISSUE whose argv names a session. */
const lastStart = (file: string) =>
  bash(
    `jq -R -s -r --arg i "$2" '[split("\\n")[] | fromjson? | select(.kind == "start" and .issue == $i and .session != null)] | last | .pid' "$1"`,
    file,
    ISSUE
  );

/** A pane at its second generation: the bridge, its Claude Code alive, and a child of that Claude
 *  Code which named the same session and exited at once, as the tester's upgrade-aw run recorded. */
function paneWithExitedChild() {
  const bridge = exitedProcess();
  const claude = aliveProcess();
  const child = exitedProcess();
  const file = processes([
    { ...bridge, ppid: 1, program: "legion" },
    { ...claude, ppid: bridge.pid, program: "claude", session: SESSION },
    { ...child, ppid: claude.pid, program: "claude", session: SESSION },
  ]);
  return { file, claude, child };
}

test("the pane's Claude Code is the live one the bridge started, not its child that named the same session and exited", () => {
  const { file, claude } = paneWithExitedChild();
  expect(picked(file)).toBe(String(claude.pid));
});

test("control: the last start of the issue whose argv names its session is that exited child", () => {
  const { file, child } = paneWithExitedChild();
  expect(lastStart(file)).toBe(String(child.pid));
});

test("after a relaunch the pane's Claude Code is the new generation's, the earlier one gone", () => {
  const first = exitedProcess();
  const second = aliveProcess();
  const file = processes([
    { ...first, ppid: 1, program: "claude", session: SESSION },
    { ...second, ppid: 1, program: "claude", session: SESSION },
  ]);
  expect(picked(file)).toBe(String(second.pid));
});

test("with every Claude Code of the pane gone there is none to pick", () => {
  const gone = exitedProcess();
  const file = processes([{ ...gone, ppid: 1, program: "claude", session: SESSION }]);
  expect(picked(file)).toBe("null");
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
