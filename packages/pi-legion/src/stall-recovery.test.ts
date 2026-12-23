import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import type { StallCall, StallWatchdogLog } from "@legion/pi-shared/stall-watchdog";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { until } from "@legion/test-fixtures/wait";
import {
  boundedText,
  readStallProcesses,
  STALL_DIGEST_LIMIT,
  type StallProcessScan,
  type StallScannedProcess,
} from "./stall-evidence";
import { createStallProcesses, STALL_TOOL_RUNNERS, stallCallProcesses } from "./stall-recovery";

const SESSION_FILE = "/legion/scratch/tmp/stall-recovery-session.jsonl";
const OTHER_SESSION_FILE = "/legion/scratch/tmp/stall-recovery-subagent.jsonl";

const started: number[] = [];
const scratch = mkdtempSync(path.join(process.env.TMPDIR ?? tmpdir(), "stall-recovery-"));

afterAll(() => {
  for (const pid of started) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  }
  rmSync(scratch, { recursive: true, force: true });
});

const log: StallWatchdogLog = { debug: () => {}, warn: () => {} };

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

// If this test fails because it is brittle, delete it.
test("the first step ends the stuck call's own processes, and only those", async () => {
  const ownRunner = path.join(scratch, "omp-python-runner-own.py");
  const subRunner = path.join(scratch, "omp-python-runner-subagent.py");
  for (const file of [ownRunner, subRunner]) {
    writeFileSync(file, "import time\ntime.sleep(300)\n");
  }

  const clean = {
    PATH: process.env.PATH ?? "/usr/bin:/bin",
    TMPDIR: process.env.TMPDIR ?? tmpdir(),
  };
  const agent = Bun.spawn(
    [
      "sh",
      "-c",
      [
        `PI_SESSION_FILE='${SESSION_FILE}' /usr/bin/python3 -u ${shellQuote(ownRunner)} & echo own-runner $!`,
        `PI_SESSION_FILE='${OTHER_SESSION_FILE}' /usr/bin/python3 -u ${shellQuote(subRunner)} & echo sub-runner $!`,
        "sleep 300 & echo before $!",
        "PI_TOOL_CALL_ID=toolu_stuck sleep 300 & echo stuck $!",
        "PI_TOOL_CALL_ID=toolu_other sleep 300 & echo other $!",
        "PI_TOOL_CALL_ID=toolu_ended sleep 300 & echo ended $!",
        "sleep 300 & echo plain $!",
        "echo ready",
        "read _end",
      ].join("\n"),
    ],
    { env: clean, stdin: "pipe", stdout: "pipe", stderr: "ignore" }
  );
  started.push(agent.pid);

  const outsider = Bun.spawn(["sh", "-c", "exec sleep 300"], {
    env: { ...clean, PI_TOOL_CALL_ID: "toolu_stuck" },
    stdio: ["ignore", "ignore", "ignore"],
  });
  started.push(outsider.pid);

  const pids = new Map<string, number>();
  let printed = "";
  for await (const chunk of agent.stdout as ReadableStream<Uint8Array>) {
    printed += new TextDecoder().decode(chunk);
    if (printed.includes("ready")) break;
  }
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

  const procRoot = path.join(scratch, "proc");
  mkdirSync(procRoot);
  symlinkSync("/proc/stat", path.join(procRoot, "stat"));
  const older = new Set([pidOf("own-runner"), pidOf("sub-runner"), pidOf("before")]);
  for (const pid of [agent.pid, ...pids.values(), outsider.pid]) {
    const from = `/proc/${pid}`;
    const to = path.join(procRoot, String(pid));
    if (!older.has(pid)) {
      symlinkSync(from, to);
      continue;
    }
    mkdirSync(to);
    for (const name of ["cmdline", "environ"])
      symlinkSync(path.join(from, name), path.join(to, name));
    const stat = readFileSync(path.join(from, "stat"), "utf8");
    const endOfCommand = stat.lastIndexOf(")") + 2;
    const fields = stat.slice(endOfCommand).split(" ");
    // /proc rounds births to clock ticks. Keep the processes real, but give the old controls
    // their own earlier tick even when both batches fork in the same tick.
    fields[19] = String(Number(fields[19]) - 1);
    writeFileSync(path.join(to, "stat"), stat.slice(0, endOfCommand) + fields.join(" "));
  }
  const timed = await readStallProcesses({ agentPid: agent.pid, procRoot });
  if (!timed.read) throw new Error(timed.reason);
  const fixtureStart = (name: string): number =>
    timed.processes.find((process) => process.pid === pidOf(name))?.startedAt as number;
  const execution = Math.min(fixtureStart("stuck"), fixtureStart("other"), fixtureStart("plain"));
  expect(
    Math.max(fixtureStart("own-runner"), fixtureStart("sub-runner"), fixtureStart("before"))
  ).toBeLessThan(execution);

  const commandOf = (name: string): string =>
    timed.processes.find((process) => process.pid === pidOf(name))?.command as string;
  expect(commandOf("sub-runner").replace("subagent", "own")).toBe(commandOf("own-runner"));
  expect(STALL_TOOL_RUNNERS.eval?.test(commandOf("sub-runner"))).toBe(true);

  let backgroundJobs: { readonly type: string }[] = [];
  let openCalls: StallCall[] = [];
  const processes = createStallProcesses({
    agentPid: agent.pid,
    procRoot,
    sessionFile: () => SESSION_FILE,
    openCalls: () => openCalls,
    backgroundJobs: () => backgroundJobs,
    log,
  });

  const stuck = callOf({ startedAt: execution });
  const other = callOf({ toolCallId: "toolu_other", toolName: "bash", startedAt: execution });
  openCalls = [stuck, other];

  expect(await processes.endCall(stuck)).toBe(1);
  await until("the stuck call's child to be gone", async () => !(await alive(pidOf("stuck"))));
  expect(await alive(pidOf("plain"))).toBe(true);

  const nameless = callOf({ toolCallId: "toolu_nameless", startedAt: execution });
  openCalls = [nameless, other];
  expect(await processes.endCall(nameless)).toBe(1);
  await until(
    "the descendant started inside the call to be gone",
    async () => !(await alive(pidOf("plain")))
  );

  backgroundJobs = [{ type: "eval" }];
  expect(await processes.endCall(nameless)).toBe(0);
  expect(await alive(pidOf("own-runner"))).toBe(true);

  backgroundJobs = [];
  openCalls = [nameless, callOf({ toolCallId: "toolu_second" })];
  expect(await processes.endCall(nameless)).toBe(0);
  expect(await alive(pidOf("own-runner"))).toBe(true);

  openCalls = [nameless, other];
  expect(await processes.endCall(nameless)).toBe(1);
  await until(
    "this session's own runner to be gone",
    async () => !(await alive(pidOf("own-runner")))
  );

  for (const name of ["other", "ended", "sub-runner", "before"]) {
    expect([name, await alive(pidOf(name))]).toEqual([name, true]);
  }
  expect(await alive(outsider.pid)).toBe(true);
  expect(await alive(agent.pid)).toBe(true);
});

function cmdlineOf(command: string): string {
  return `${command.split(" ").join("\0")}\0`;
}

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
      processOf({ pid: 102, ppid: 101 }),
      processOf({ pid: 103, ppid: 101, environment: { PI_TOOL_CALL_ID: "toolu_other" } }),
    ]),
  });
  expect(found).toEqual({ rule: "named-call", pids: [101, 102] });
});

test("a copy of the agent that has not yet exec'd its program is left alone by the clock rule", () => {
  const call = callOf({ toolCallId: "toolu_nameless", startedAt: 1_793_000_000_000 });
  const scan = scanOf([
    AGENT,
    processOf({ pid: 101, command: AGENT_COMMAND, startedAt: 1_793_000_000_500 }),
    processOf({ pid: 102, startedAt: 1_793_000_000_500 }),
    processOf({ pid: 103, ppid: 102, command: AGENT_COMMAND, startedAt: 1_793_000_000_600 }),
  ]);
  expect(stallCallProcesses({ ...base, call, openCalls: [call], scan })).toEqual({
    rule: "started-after",
    pids: [102, 103],
  });
});

test("a child with the agent's command line that names this call is the call's, and goes", () => {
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
  const call = callOf({ startedAt: 1_793_000_000_001 });

  expect(
    stallCallProcesses({
      ...base,
      call,
      openCalls: [call, callOf({ toolCallId: "toolu_second" })],
      scan: runner,
    })
  ).toEqual({ rule: "none", why: "2 calls of `eval` are open, so no runner is this call's" });

  expect(
    stallCallProcesses({
      ...base,
      call,
      openCalls: [call, callOf({ toolCallId: "toolu_bash", toolName: "bash" })],
      scan: runner,
    })
  ).toEqual({ rule: "tool-runner", pids: [101] });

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
