import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import type { StallCall, StallWatchdogLog } from "@legion/pi-shared/stall-watchdog";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  boundedText,
  readStallProcesses,
  STALL_DIGEST_LIMIT,
  type StallProcessScan,
  type StallScannedProcess,
} from "./stall-evidence";
// The import above is this file's merge-base check: on the merge base there is no
// `./stall-recovery`, so every test here fails to resolve rather than passing vacuously.
import { createStallProcesses, STALL_TOOL_RUNNERS, stallCallProcesses } from "./stall-recovery";

/**
 * The ladder's first step against a real process tree in this pod: the processes are spawned for
 * real, with the environments the measurement found on them, the step runs, and the machine is
 * read again to see which of them are alive. Nothing here fakes `/proc`.
 */

const SESSION_FILE = "/legion/scratch/tmp/stall-recovery-session.jsonl";
const OTHER_SESSION_FILE = "/legion/scratch/tmp/stall-recovery-subagent.jsonl";

/** Everything this file started, so nothing outlives it: a child of the agent survives the
 * agent's death reparented to pid 1 (measured), so each is ended by pid. */
const started: number[] = [];
const scratch = mkdtempSync(path.join(process.env.TMPDIR ?? tmpdir(), "stall-recovery-"));

afterAll(() => {
  for (const pid of started) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {
      // Already gone, which is what most of them are.
    }
  }
  rmSync(scratch, { recursive: true, force: true });
});

const log: StallWatchdogLog = { debug: () => {}, warn: () => {} };

/** Whether this pid is a process that is still running: a pid whose parent has not reaped it is
 * a `Z` in `/proc`, which is ended as far as this step is concerned. */
async function alive(pid: number): Promise<boolean> {
  const stat = await Bun.file(`/proc/${pid}/stat`)
    .text()
    .catch(() => "");
  const state = stat
    .slice(stat.lastIndexOf(")") + 1)
    .trim()
    .split(/\s+/)[0];
  return state !== undefined && state !== "" && state !== "Z";
}

function callOf(over: Partial<StallCall> = {}): StallCall {
  return {
    toolCallId: "toolu_stuck",
    toolName: "eval",
    input: { code: "while True: pass" },
    startedAt: undefined,
    deadlineMs: undefined,
    step: 0,
    steppedAt: undefined,
    told: undefined,
    ...over,
  };
}

test("the first step ends the stuck call's own processes, and only those", async () => {
  // The two runners of the measured shape: one process per session, `/usr/bin/python3 -u
  // <tmp>/omp-python-runner-<id>.py`, naming the session it serves in PI_SESSION_FILE.
  const ownRunner = path.join(scratch, "omp-python-runner-own.py");
  const subRunner = path.join(scratch, "omp-python-runner-subagent.py");
  for (const file of [ownRunner, subRunner]) {
    writeFileSync(file, "import time\ntime.sleep(300)\n");
  }

  // The agent, with no PI_* name in its own environment: this test runs inside a tool call of
  // its own, and an inherited PI_TOOL_CALL_ID would make every child look like another call's.
  const clean = {
    PATH: process.env.PATH ?? "/usr/bin:/bin",
    TMPDIR: process.env.TMPDIR ?? tmpdir(),
  };
  const agent = Bun.spawn(
    [
      "sh",
      "-c",
      [
        // Wave one: what the agent started before the call. The runners are among them,
        // because a runner is what the tool keeps between calls.
        `PI_SESSION_FILE='${SESSION_FILE}' /usr/bin/python3 -u ${shellQuote(ownRunner)} & echo own-runner $!`,
        `PI_SESSION_FILE='${OTHER_SESSION_FILE}' /usr/bin/python3 -u ${shellQuote(subRunner)} & echo sub-runner $!`,
        "sleep 300 & echo before $!",
        // The gap the call's execution is placed in.
        "sleep 1",
        // Wave two: what started inside the call.
        "PI_TOOL_CALL_ID=toolu_stuck sleep 300 & echo stuck $!",
        "PI_TOOL_CALL_ID=toolu_other sleep 300 & echo other $!",
        "PI_TOOL_CALL_ID=toolu_ended sleep 300 & echo ended $!",
        "sleep 300 & echo plain $!",
        "echo ready",
        // A builtin wait, so the agent forks nothing more of its own.
        "read _end",
      ].join("\n"),
    ],
    { env: clean, stdin: "pipe", stdout: "pipe", stderr: "ignore" }
  );
  started.push(agent.pid);

  // One that is no descendant of the agent, naming the stuck call all the same.
  const outsider = Bun.spawn(["sh", "-c", "exec sleep 300"], {
    env: { ...clean, PI_TOOL_CALL_ID: "toolu_stuck" },
    stdio: ["ignore", "ignore", "ignore"],
  });
  started.push(outsider.pid);

  // The agent prints one line per process it started, then `ready`. The chunks a pipe hands
  // over do not respect lines, so the whole answer is gathered before it is read.
  const pids = new Map<string, number>();
  let printed = "";
  await settled(
    "the agent to print ready after starting its child processes",
    (async () => {
      for await (const chunk of agent.stdout as ReadableStream<Uint8Array>) {
        printed += new TextDecoder().decode(chunk);
        if (printed.includes("ready")) break;
      }
    })()
  );
  for (const row of printed.split("\n")) {
    const [name, pid] = row.trim().split(/\s+/);
    if (name === undefined || pid === undefined) continue;
    pids.set(name, Number.parseInt(pid, 10));
    started.push(Number.parseInt(pid, 10));
  }
  const pidOf = (name: string): number => {
    const pid = pids.get(name);
    if (pid === undefined) throw new Error(`the agent never started ${name}`);
    return pid;
  };
  const everyone = ["own-runner", "sub-runner", "before", "stuck", "other", "ended", "plain"];
  expect(everyone.filter((name) => pids.has(name))).toEqual(everyone);

  // Every one of them is in the agent's tree, running the program its case names, with the
  // environment its case needs. A child the agent has forked but not yet exec'd is still a copy
  // of the agent's shell, with the shell's command line and environment, and a scan made then
  // judges it as that copy (src/stall-recovery.ts, "Four things it never ends"), not as the
  // process it is about to become, so the case waits until every child runs its own program. A
  // real tree has no clock to fake, so what is awaited is the reading itself, never a guessed delay.
  const sleepers = ["before", "stuck", "other", "ended", "plain"];
  await until(
    "every process of the agent in its tree, running its own program, with its case's environment",
    async () => {
      const scan = await readStallProcesses({ agentPid: agent.pid });
      if (!scan.read) return false;
      const found = new Map(scan.processes.map((process) => [process.pid, process]));
      return (
        everyone.every((name) => found.has(pidOf(name))) &&
        sleepers.every((name) => found.get(pidOf(name))?.command === "sleep 300") &&
        found.get(pidOf("stuck"))?.toolCallId === "toolu_stuck" &&
        found.get(pidOf("other"))?.toolCallId === "toolu_other" &&
        found.get(pidOf("ended"))?.toolCallId === "toolu_ended" &&
        found.get(pidOf("own-runner"))?.environment.PI_SESSION_FILE === SESSION_FILE &&
        found.get(pidOf("sub-runner"))?.environment.PI_SESSION_FILE === OTHER_SESSION_FILE &&
        found.get(pidOf("plain"))?.toolCallId === undefined
      );
    }
  );

  const scan = await readStallProcesses({ agentPid: agent.pid });
  if (!scan.read) throw new Error("this pod's /proc could not be read");
  const startedAt = (name: string): number =>
    scan.processes.find((process) => process.pid === pidOf(name))?.startedAt as number;
  // The call's execution is the gap between the two waves: everything of wave two started at
  // or after it, everything of wave one before it.
  const execution = Math.min(startedAt("stuck"), startedAt("other"), startedAt("plain"));
  expect(Math.max(startedAt("own-runner"), startedAt("before"))).toBeLessThan(execution);

  // The subagent's own runner has the same command, the same parent and the same working
  // directory as this session's, and a session file of its own.
  const commandOf = (name: string): string =>
    scan.processes.find((process) => process.pid === pidOf(name))?.command as string;
  expect(commandOf("sub-runner").replace("subagent", "own")).toBe(commandOf("own-runner"));
  expect(STALL_TOOL_RUNNERS.eval?.test(commandOf("sub-runner"))).toBe(true);

  let backgroundJobs: { readonly type: string }[] = [];
  let openCalls: StallCall[] = [];
  const processes = createStallProcesses({
    agentPid: agent.pid,
    sessionFile: () => SESSION_FILE,
    openCalls: () => openCalls,
    backgroundJobs: () => backgroundJobs,
    log,
  });

  const stuck = callOf({ startedAt: execution });
  const other = callOf({ toolCallId: "toolu_other", toolName: "bash", startedAt: execution });
  openCalls = [stuck, other];

  // Step one, first rule: the child whose environment names the stuck call, and nothing else.
  expect(await processes.endCall(stuck)).toBe(1);
  await until("the stuck call's child to be gone", async () => !(await alive(pidOf("stuck"))));
  expect(await alive(pidOf("plain"))).toBe(true);

  // With no such child, a descendant that started at or after the call's execution.
  const nameless = callOf({ toolCallId: "toolu_nameless", startedAt: execution });
  openCalls = [nameless, other];
  expect(await processes.endCall(nameless)).toBe(1);
  await until(
    "the descendant started inside the call to be gone",
    async () => !(await alive(pidOf("plain")))
  );

  // With none of those: the runner the tool keeps between calls — but not while the host still
  // holds a background job of that tool, which is what the runner would be serving.
  backgroundJobs = [{ type: "eval" }];
  expect(await processes.endCall(nameless)).toBe(0);
  expect(await alive(pidOf("own-runner"))).toBe(true);

  // Nor while a second call of that tool is open, since neither call owns the runner.
  backgroundJobs = [];
  openCalls = [nameless, callOf({ toolCallId: "toolu_second" })];
  expect(await processes.endCall(nameless)).toBe(0);
  expect(await alive(pidOf("own-runner"))).toBe(true);

  // One call of the tool open, and no background job: the runner of this session goes.
  openCalls = [nameless, other];
  expect(await processes.endCall(nameless)).toBe(1);
  await until(
    "this session's own runner to be gone",
    async () => !(await alive(pidOf("own-runner")))
  );

  // The negative control, at the end of every run: the other open call's child, the background
  // job of the call that ended, the subagent's own runner, the process started before the call
  // and the one that is no descendant are all alive, and so is the agent.
  for (const name of ["other", "ended", "sub-runner", "before"]) {
    expect([name, await alive(pidOf(name))]).toEqual([name, true]);
  }
  expect(await alive(outsider.pid)).toBe(true);
  expect(await alive(agent.pid)).toBe(true);
});

// ---------------------------------------------------------------------------------------------
// The rules, read apart from the machine: what the step would end, and what it never ends.
// ---------------------------------------------------------------------------------------------

/** A command line as `/proc/<pid>/cmdline` holds it: each argument ended by a NUL. */
function cmdlineOf(command: string): string {
  return `${command.split(" ").join("\0")}\0`;
}

/** One process of a scan. Its `cmdline` is its `command`'s, unless the case gives one. */
function processOf(over: Partial<StallScannedProcess> & { pid: number }): StallScannedProcess {
  const command = over.command ?? "sleep 300";
  return {
    ppid: 100,
    startedAt: 1_793_000_000_000,
    state: "S",
    cpuMs: 0,
    environment: {},
    ...over,
    command,
    cmdline: over.cmdline ?? cmdlineOf(command),
  };
}

/** The agent's own command line, which no tool process of these cases carries: Oh My Pi in RPC
 * mode. Every scan here starts with `AGENT`, so a child built from `processOf`'s defaults is never
 * a copy of the agent by accident. */
const AGENT_COMMAND = "/opt/omp/bin/omp --mode rpc";
const AGENT = processOf({ pid: 100, ppid: 1, command: AGENT_COMMAND });

function scanOf(processes: readonly StallScannedProcess[]): StallProcessScan {
  return { read: true, processes };
}

const base = {
  agentPid: 100,
  sessionFile: SESSION_FILE,
  openCalls: [callOf({ startedAt: 1_793_000_000_000 })],
  backgroundJobs: [],
};

test("the agent's own process is never ended, whatever its environment names", () => {
  // Measured: a plain `bash` command has no process of its own, and its `$$` is the agent's pid,
  // so the agent itself carries the call's own PI_TOOL_CALL_ID.
  const call = callOf({ toolName: "bash", startedAt: 1_793_000_000_000 });
  const found = stallCallProcesses({
    ...base,
    call,
    openCalls: [call],
    scan: scanOf([{ ...AGENT, environment: { PI_TOOL_CALL_ID: "toolu_stuck" } }]),
  });
  expect(found).toEqual({
    rule: "none",
    why: "no process names this call and `bash` keeps no runner",
  });
});

test("a call's grandchildren go with it, and another call's child never does", () => {
  const found = stallCallProcesses({
    ...base,
    call: callOf({ startedAt: 1_793_000_000_000 }),
    scan: scanOf([
      AGENT,
      processOf({ pid: 101, environment: { PI_TOOL_CALL_ID: "toolu_stuck" } }),
      // A grandchild that lost the stamp, and one of another call that did not.
      processOf({ pid: 102, ppid: 101 }),
      processOf({ pid: 103, ppid: 101, environment: { PI_TOOL_CALL_ID: "toolu_other" } }),
    ]),
  });
  expect(found).toEqual({ rule: "named-call", pids: [101, 102] });
});

test("a copy of the agent that has not yet exec'd its program is left alone by the clock rule", () => {
  // What a copy of the agent is: src/stall-recovery.ts, "Four things it never ends".
  const call = callOf({ toolCallId: "toolu_nameless", startedAt: 1_793_000_000_000 });
  const scan = scanOf([
    AGENT,
    processOf({ pid: 101, command: AGENT_COMMAND, startedAt: 1_793_000_000_500 }),
    processOf({ pid: 102, startedAt: 1_793_000_000_500 }),
    // The agent's command line on a grandchild, which started inside the call: the spare holds
    // only for a direct child of the agent, so the clock rule takes it.
    processOf({ pid: 103, ppid: 102, command: AGENT_COMMAND, startedAt: 1_793_000_000_600 }),
  ]);
  expect(stallCallProcesses({ ...base, call, openCalls: [call], scan })).toEqual({
    rule: "started-after",
    pids: [102, 103],
  });
});

test("a child with the agent's command line that names this call is the call's, and goes", () => {
  // A `bash` call that runs the agent's own command line: its process carries the call's name, so
  // it is no copy of the agent, whose environment names no call.
  const call = callOf({ toolCallId: "toolu_stuck", startedAt: 1_793_000_000_000 });
  const scan = scanOf([
    AGENT,
    processOf({
      pid: 101,
      command: AGENT_COMMAND,
      startedAt: 1_793_000_000_500,
      environment: { PI_TOOL_CALL_ID: "toolu_stuck" },
    }),
  ]);
  expect(stallCallProcesses({ ...base, call, openCalls: [call], scan })).toEqual({
    rule: "named-call",
    pids: [101],
  });
});

test("a child running the agent's binary with other arguments is no copy of the agent", () => {
  const call = callOf({ toolCallId: "toolu_nameless", startedAt: 1_793_000_000_000 });
  const scan = scanOf([
    AGENT,
    processOf({ pid: 101, command: "/opt/omp/bin/omp --version", startedAt: 1_793_000_000_500 }),
  ]);
  expect(stallCallProcesses({ ...base, call, openCalls: [call], scan })).toEqual({
    rule: "started-after",
    pids: [101],
  });
});

test("a command line the agent's shares only up to the evidence's cut is no copy of the agent", () => {
  // The evidence prints each command line cut to STALL_DIGEST_LIMIT characters, so two command
  // lines that differ only past the cut print the same; the copy is told by every byte.
  const call = callOf({ toolCallId: "toolu_nameless", startedAt: 1_793_000_000_000 });
  const long = `/bin/sh -c ${"x".repeat(1_100)}`;
  const printed = boundedText(long, STALL_DIGEST_LIMIT);
  const scan = scanOf([
    processOf({ pid: 100, ppid: 1, command: printed, cmdline: cmdlineOf(`${long}a`) }),
    processOf({
      pid: 101,
      command: printed,
      cmdline: cmdlineOf(`${long}b`),
      startedAt: 1_793_000_000_500,
    }),
  ]);
  expect(boundedText(`${long}b`, STALL_DIGEST_LIMIT)).toBe(
    boundedText(`${long}a`, STALL_DIGEST_LIMIT)
  );
  expect(stallCallProcesses({ ...base, call, openCalls: [call], scan })).toEqual({
    rule: "started-after",
    pids: [101],
  });
});

test("a process already ended is not ended again", () => {
  const found = stallCallProcesses({
    ...base,
    call: callOf({ startedAt: 1_793_000_000_000 }),
    scan: scanOf([
      AGENT,
      processOf({ pid: 101, state: "Z", environment: { PI_TOOL_CALL_ID: "toolu_stuck" } }),
    ]),
  });
  expect(found).toEqual({ rule: "named-call", pids: [] });
});

test("a runner that names another session, or no session, is left alone", () => {
  const runners = scanOf([
    AGENT,
    processOf({
      pid: 101,
      command: "/usr/bin/python3 -u /tmp/omp-python-runner-a.py",
      environment: { PI_SESSION_FILE: OTHER_SESSION_FILE },
    }),
    processOf({ pid: 102, command: "/usr/bin/python3 -u /tmp/omp-python-runner-b.py" }),
  ]);
  // Nothing names the call and nothing started after it, so the runner rule is the one left.
  const call = callOf({ startedAt: 1_793_000_000_001 });
  expect(stallCallProcesses({ ...base, call, openCalls: [call], scan: runners })).toEqual({
    rule: "none",
    why: "0 `eval` runners of this session were found, not one",
  });
});

test("a second open call of the tool leaves the runner alone, where one call takes it", () => {
  const runner = scanOf([
    AGENT,
    processOf({
      pid: 101,
      command: "/usr/bin/python3 -u /tmp/omp-python-runner-a.py",
      environment: { PI_SESSION_FILE: SESSION_FILE },
    }),
  ]);
  // Nothing names the call and nothing started after it, so the runner rule is the one left.
  const call = callOf({ startedAt: 1_793_000_000_001 });

  // Two calls of `eval` open, which is what one call of a subagent's recorded among the
  // worker's own would make of a session with a single stuck call of its own
  // (`extensions/legion.test.ts`, "a subagent's `tool_call` is kept out of the worker's open
  // calls"): neither call owns the runner, so the first rung ends nothing at all, and the
  // phantom call never closes, so it ends nothing for the rest of the session either.
  expect(
    stallCallProcesses({
      ...base,
      call,
      openCalls: [call, callOf({ toolCallId: "toolu_second" })],
      scan: runner,
    })
  ).toEqual({ rule: "none", why: "2 calls of `eval` are open, so no runner is this call's" });

  // A call of another tool is no second call of this one.
  expect(
    stallCallProcesses({
      ...base,
      call,
      openCalls: [call, callOf({ toolCallId: "toolu_bash", toolName: "bash" })],
      scan: runner,
    })
  ).toEqual({ rule: "tool-runner", pids: [101] });

  // And with this call alone open, the rung has the runner it ends.
  expect(stallCallProcesses({ ...base, call, openCalls: [call], scan: runner })).toEqual({
    rule: "tool-runner",
    pids: [101],
  });
});

test("a tree that could not be read ends nothing", async () => {
  const found = stallCallProcesses({
    ...base,
    call: callOf({ startedAt: 1_793_000_000_000 }),
    scan: { read: false, reason: "/proc could not be read: ENOENT" },
  });
  expect(found).toEqual({
    rule: "none",
    why: "the process tree could not be read: /proc could not be read: ENOENT",
  });

  const absent = path.join(scratch, "no-proc-here");
  const processes = createStallProcesses({
    agentPid: 1,
    procRoot: absent,
    sessionFile: () => SESSION_FILE,
    openCalls: () => [],
    backgroundJobs: () => [],
    log,
  });
  expect(await processes.endCall(callOf({ startedAt: 1_793_000_000_000 }))).toBe(0);
  expect(await processes.tree()).toEqual({
    read: false,
    reason: `${absent} could not be read: ENOENT: no such file or directory, scandir '${absent}'`,
  });
});
