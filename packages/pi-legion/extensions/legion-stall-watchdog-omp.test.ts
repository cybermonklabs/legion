import { afterEach, expect, test } from "bun:test";
import { chmod, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { STALL_EXIT_CAP, STALL_EXIT_CODE } from "@legion/pi-shared/stall-watchdog";
import { call, newestMessage, type Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span } from "@legion/test-fixtures/wait";
import type {
  StallEvidenceProcess,
  StallEvidenceRecord,
  StallStepTranscript,
  StallStoppedTranscript,
  StallWatchRecord,
} from "../src/stall-evidence";
import {
  type AgentEndSeen,
  ARCHITECT_TOPIC,
  BOUND_MS,
  childOf,
  cleanup,
  conversation,
  exitsFile,
  gone,
  ISSUE,
  kernelOf,
  NO_ABORT_STEP_MS,
  ofKind,
  QUIET_MS,
  ROLE,
  runs,
  SHELL_DEADLINE_MS,
  STEER_TEXT,
  STEP_MS,
  type StallPane,
  skip,
  startPane,
  stepOf,
  WARM_CELL,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const COLD_PANE_GUARD_MS = 300_000;

afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

const scratchDir = temporaryDirectories("legion-watch");

const THIS_FILE = "packages/pi-legion/extensions/legion-stall-watchdog-omp.test.ts";

type PaneRead<T> = { readonly value: T } | { readonly error: unknown };

async function paneRead<T>(read: () => Promise<T>): Promise<PaneRead<T>> {
  try {
    return { value: await read() };
  } catch (error) {
    return { error };
  }
}

function readValue<T>(read: PaneRead<T>): T {
  if ("error" in read) throw read.error;
  return read.value;
}

function asPromise<T>(read: PaneRead<T>): Promise<T> {
  return "error" in read ? Promise.reject(read.error) : Promise.resolve(read.value);
}

interface ChildEnds {
  readonly child: number;
  readonly evidence: StallEvidenceRecord;
  readonly notice: Record<string, unknown>;
  readonly paths: readonly string[];
  readonly ended: StallStepTranscript;
  readonly kernelRuns: PaneRead<boolean>;
  readonly after: Request;
  readonly records: PaneRead<readonly StallWatchRecord[]>;
  readonly restarts: PaneRead<readonly string[]>;
  readonly running: boolean;
}

async function observeChildEnds(state: string, pidFile: string): Promise<ChildEnds> {
  const pane = await startPane({
    name: "stall-child",
    stateDir: state,
    gate: pidFile,
    reply: warmedWedge(pidFile, { goOn: false }, "The call came back."),
  });
  const child = await childOf(pane, pidFile);
  const evidence = await pane.until("the evidence for the stuck call", async () =>
    ofKind(await pane.records(), "evidence").at(0)
  );
  const notice = await pane.until("the notice the owner was sent", () => pane.publishes().at(0));
  const paths = pane.requests.map((request) => request.path);
  const ended = await pane.until("the first step of the ladder", async () =>
    stepOf(await pane.records(), "end-processes")
  );
  await gone(pane, child);
  const kernelRuns = await paneRead(() => runs(kernelOf(evidence).pid));
  const after = await pane.until("the turn that answers the call's result", () =>
    pane.turns().find((turn) => conversation(turn).includes("the child is gone"))
  );
  await pane.settled();
  const records = await paneRead(() => pane.records());
  const restarts = await paneRead(() => pane.restarts());
  return {
    child,
    evidence,
    notice,
    paths,
    ended,
    kernelRuns,
    after,
    records,
    restarts,
    running: pane.running(),
  };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a cell that ends when its child dies: the call is judged from its execution start, the evidence names the child, the owner is told, and the first step ends the child with no abort sent",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("child-state");
    const pidFile = path.join(scratchDir("child-pid"), "child.pid");
    const {
      child,
      evidence,
      notice,
      paths,
      ended,
      kernelRuns,
      after,
      records: recordsRead,
      restarts,
      running,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "a cell that ends when its child dies: the call is judged from its execution start, the evidence names the child, the owner is told, and the first step ends the child with no abort sent",
      },
      () => observeChildEnds(state, pidFile)
    );

    expect(evidence.tool).toBe("eval");
    expect(evidence.session).toBe("phase-worker");
    expect(evidence.issue).toBe(ISSUE);
    expect(evidence.role).toBe(ROLE);
    expect(evidence.startedAt).not.toBeNull();
    expect(evidence.rule).toEqual({ kind: "bound", boundMs: BOUND_MS });
    expect(evidence.allowedMs).toBe(BOUND_MS);
    expect(evidence.openMs).toBeGreaterThan(BOUND_MS);
    expect(evidence.arguments).toContain('language="py"');
    if (!evidence.tree.read) throw new Error(`the tree was not read: ${evidence.tree.reason}`);
    const seen = evidence.tree.processes.find((process) => process.pid === child);
    expect(seen?.command).toContain("/bin/sleep 3000");

    expect(notice.topic).toBe(ARCHITECT_TOPIC);
    expect(String(notice.message)).toContain(`The ${ROLE} of ${ISSUE}`);
    expect(String(notice.message)).toContain("has a `eval` call that has not returned");
    expect(JSON.parse(String(notice.payload))).toMatchObject({
      kind: "evidence",
      toolCallId: evidence.toolCallId,
    });

    expect(paths).toContain("/legion/v1/claims/owed");
    expect(paths).not.toContain("/legion/v1/state");

    expect(ended.toolCallId).toBe(evidence.toolCallId);
    expect(ended.outcome).toBe("ended 1 process of the call");
    expect(readValue(kernelRuns)).toBe(true);

    expect(conversation(after)).toContain("the child is gone");
    const records = readValue(recordsRead);
    expect(ofKind(records, "step").map((record) => record.step)).toEqual(["end-processes"]);
    expect(ofKind(records, "stopped")).toEqual([]);
    expect(readValue(restarts)).toEqual([]);
    expect(running).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

interface AbortTurn {
  readonly evidence: StallEvidenceRecord;
  readonly ended: StallStepTranscript;
  readonly kernelRuns: PaneRead<boolean>;
  readonly publishes: readonly Record<string, unknown>[];
  readonly aborted: StallStepTranscript;
  readonly again: Request;
  readonly restarts: PaneRead<readonly string[]>;
  readonly running: boolean;
  readonly records: PaneRead<readonly StallWatchRecord[]>;
  readonly exits: PaneRead<string>;
}

async function observeAbortTurn(state: string, pidFile: string): Promise<AbortTurn> {
  const pane = await startPane({
    name: "stall-abort",
    stateDir: state,
    gate: pidFile,
    reply: warmedWedge(pidFile, { goOn: true }, "Noted; I will do something else."),
  });
  const child = await childOf(pane, pidFile);
  const evidence = await pane.until("the evidence for the stuck call", async () =>
    ofKind(await pane.records(), "evidence").at(0)
  );
  const ended = await pane.until("the first step of the ladder", async () =>
    stepOf(await pane.records(), "end-processes")
  );
  await gone(pane, child);
  const kernelRuns = await paneRead(() => runs(kernelOf(evidence).pid));
  const publishes = pane.publishes();
  const aborted = await pane.until("the second step of the ladder", async () =>
    stepOf(await pane.records(), "abort-turn")
  );
  const again = await pane.until("the turn the worker's own message started", () =>
    pane.turns().find((turn) => newestMessage(turn.body).includes("Your turn was ended because"))
  );
  await pane.settled();
  const restarts = await paneRead(() => pane.restarts());
  const running = pane.running();
  await pane.settled();
  const records = await paneRead(() => pane.records());
  const exits = await paneRead(() => readFile(exitsFile(state), "utf8"));
  return {
    evidence,
    ended,
    kernelRuns,
    publishes,
    aborted,
    again,
    restarts,
    running,
    records,
    exits,
  };
}

test.skipIf(skip)(
  "a cell that goes on after its child dies: the abort ends the turn, the session lives, and the worker takes a turn again on the message it sent itself",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("abort-state");
    const pidFile = path.join(scratchDir("abort-pid"), "child.pid");
    const {
      evidence,
      ended,
      kernelRuns,
      publishes,
      aborted,
      again,
      restarts: restartsRead,
      running,
      records: recordsRead,
      exits,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "a cell that goes on after its child dies: the abort ends the turn, the session lives, and the worker takes a turn again on the message it sent itself",
      },
      () => observeAbortTurn(state, pidFile)
    );

    expect(ended.toolCallId).toBe(evidence.toolCallId);
    expect(ended.outcome).toBe("ended 1 process of the call");
    expect(readValue(kernelRuns)).toBe(true);
    expect(publishes.map((publish) => publish.topic)).toEqual([ARCHITECT_TOPIC]);

    expect(aborted.outcome).toBe(
      "the turn was ended with the host's abort(); the session was sent the message naming the ended call"
    );
    expect(aborted.openMs).toBeGreaterThanOrEqual(ended.openMs + STEP_MS);

    expect(newestMessage(again.body)).toContain("`eval` call");
    expect(newestMessage(again.body)).toContain("Decide whether that call is still worth making");
    const restarts = readValue(restartsRead);
    expect(restarts).toHaveLength(1);
    expect(restarts[0]).toContain("Your turn was ended because its `eval` call");
    expect(running).toBe(true);

    const records = readValue(recordsRead);
    expect(ofKind(records, "step").map((record) => record.step)).toEqual([
      "end-processes",
      "abort-turn",
    ]);
    expect(ofKind(records, "stopped")).toEqual([]);
    await expect(asPromise(exits)).rejects.toThrow();
  },
  COLD_PANE_GUARD_MS
);

interface ExitCap {
  readonly firstExit: StallStepTranscript;
  readonly firstRecords: PaneRead<readonly StallWatchRecord[]>;
  readonly firstStatus: number;
  readonly firstCount: PaneRead<string>;
  readonly secondExit: StallStepTranscript;
  readonly secondStatus: number;
  readonly secondCount: PaneRead<string>;
  readonly stopped: StallStoppedTranscript;
  readonly told: Record<string, unknown>;
  readonly thirdRunning: boolean;
  readonly thirdCount: PaneRead<string>;
}

async function observeExitCap(
  state: string,
  pidFiles: readonly [string, string, string]
): Promise<ExitCap> {
  const launch = async (name: string, pidFile: string): Promise<StallPane> => {
    const pane = await startPane({
      name,
      stateDir: state,
      denyAbort: true,
      gate: pidFile,
      reply: warmedWedge(pidFile, { goOn: true }, "Noted."),
    });
    await childOf(pane, pidFile);
    return pane;
  };
  const [firstPid, secondPid, thirdPid] = pidFiles;

  const first = await launch("stall-exit-1", firstPid);
  const firstExit = await first.until("the last step of the ladder", async () =>
    stepOf(await first.records(), "exit-process")
  );
  const firstRecords = await paneRead(() => first.records());
  const firstStatus = await first.exited;
  const firstCount = await paneRead(() => readFile(exitsFile(state), "utf8"));

  const second = await launch("stall-exit-2", secondPid);
  const secondExit = await second.until("the last step of the second launch", async () =>
    stepOf(await second.records(), "exit-process")
  );
  const secondStatus = await second.exited;
  const secondCount = await paneRead(() => readFile(exitsFile(state), "utf8"));

  const third = await launch("stall-exit-3", thirdPid);
  const stopped = await third.until("the ladder stopping short", async () =>
    ofKind(await third.records(), "stopped").at(0)
  );
  const told = await third.until("the notice that the ladder stopped short", () =>
    third.publishes().find((publish) => String(publish.message).includes("cannot recover"))
  );
  await span(
    2 * NO_ABORT_STEP_MS,
    "an exit the ladder did not take writes no record and makes no request, so neither a read of the pane's state nor a later action's effect shows it was spared: two step gaps pass the moment the next step would have run"
  );
  const thirdRunning = third.running();
  const thirdCount = await paneRead(() => readFile(exitsFile(state), "utf8"));
  return {
    firstExit,
    firstRecords,
    firstStatus,
    firstCount,
    secondExit,
    secondStatus,
    secondCount,
    stopped,
    told,
    thirdRunning,
    thirdCount,
  };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a call the abort does not end: the worker ends its own process, the count survives in the state directory, and the launch that reaches the cap ends nothing and tells its owner",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("exit-state");
    const pidFiles = [
      path.join(scratchDir("stall-exit-1-pid"), "child.pid"),
      path.join(scratchDir("stall-exit-2-pid"), "child.pid"),
      path.join(scratchDir("stall-exit-3-pid"), "child.pid"),
    ] as const;
    const {
      firstExit,
      firstRecords,
      firstStatus,
      firstCount,
      secondExit,
      secondStatus,
      secondCount,
      stopped,
      told,
      thirdRunning,
      thirdCount,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "a call the abort does not end: the worker ends its own process, the count survives in the state directory, and the launch that reaches the cap ends nothing and tells its owner",
      },
      () => observeExitCap(state, pidFiles)
    );

    expect(stepOf(readValue(firstRecords), "abort-turn")?.outcome).toContain(
      "the host's abort() failed: this host has no ctx.abort()"
    );
    expect(firstExit.outcome).toBe(`ending this process, stall exit 1 of ${STALL_EXIT_CAP}`);
    expect(firstStatus).toBe(STALL_EXIT_CODE);
    expect(JSON.parse(readValue(firstCount))).toMatchObject({
      exits: 1,
      who: `${ISSUE.toLowerCase()}-${ROLE}`,
    });

    expect(secondExit.outcome).toBe(
      `ending this process, stall exit ${STALL_EXIT_CAP} of ${STALL_EXIT_CAP}`
    );
    expect(secondStatus).toBe(STALL_EXIT_CODE);
    expect(JSON.parse(readValue(secondCount))).toMatchObject({
      exits: STALL_EXIT_CAP,
    });

    expect(stopped.reason).toContain(
      `this worker has already ended itself ${STALL_EXIT_CAP} times for a stuck call`
    );
    expect(stopped.reason).toContain(`cap of ${STALL_EXIT_CAP}`);
    expect(told.topic).toBe(ARCHITECT_TOPIC);
    expect(String(told.message)).toContain("it cannot recover from on its own");
    expect(String(told.message)).toContain(`cap of ${STALL_EXIT_CAP}`);
    expect(thirdRunning).toBe(true);
    expect(JSON.parse(readValue(thirdCount))).toMatchObject({
      exits: STALL_EXIT_CAP,
    });
  },
  COLD_PANE_GUARD_MS
);

interface UnreadableCounter {
  readonly stopped: StallStoppedTranscript;
  readonly told: Record<string, unknown>;
  readonly running: boolean;
}

async function observeUnreadableCounter(
  state: string,
  pidFile: string
): Promise<UnreadableCounter> {
  const pane = await startPane({
    name: "stall-unreadable",
    stateDir: state,
    denyAbort: true,
    gate: pidFile,
    reply: warmedWedge(pidFile, { goOn: true }, "Noted."),
  });
  await childOf(pane, pidFile);

  const stopped = await pane.until("the ladder stopping short", async () =>
    ofKind(await pane.records(), "stopped").at(0)
  );
  const told = await pane.until("the notice that the ladder stopped short", () =>
    pane.publishes().find((publish) => String(publish.message).includes("cannot recover"))
  );
  await span(
    2 * NO_ABORT_STEP_MS,
    "an exit the ladder did not take writes no record and makes no request, so neither a read of the pane's state nor a later action's effect shows it was spared: two step gaps pass the moment the next step would have run"
  );
  return { stopped, told, running: pane.running() };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a counter file the worker cannot read ends no process: the ladder stops at its last step and tells its owner instead",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("unreadable-state");
    const file = exitsFile(state);
    await writeFile(
      file,
      `${JSON.stringify({ exits: 0, at: "2026-11-07T00:00:00Z", who: "x" })}\n`
    );
    await chmod(file, 0o000);
    const pidFile = path.join(scratchDir("unreadable-pid"), "child.pid");
    const { stopped, told, running } = await observeAction(
      {
        file: THIS_FILE,
        name: "a counter file the worker cannot read ends no process: the ladder stops at its last step and tells its owner instead",
      },
      () => observeUnreadableCounter(state, pidFile)
    );

    expect(stopped.reason).toBe(
      "the stall exit count could not be read, so the process was not ended"
    );
    expect(String(told.message)).toContain("could not be read");
    expect(running).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

interface QuietControl {
  readonly after: Request;
  readonly records: PaneRead<readonly StallWatchRecord[]>;
  readonly restarts: PaneRead<readonly string[]>;
  readonly publishes: readonly Record<string, unknown>[];
  readonly childRuns: boolean;
  readonly running: boolean;
  readonly exits: PaneRead<string>;
}

async function observeQuietControl(state: string, pidFile: string): Promise<QuietControl> {
  const pane = await startPane({
    name: "stall-control",
    stateDir: state,
    reply: (index) =>
      index === 1
        ? [
            call("eval", {
              language: "py",
              code: [
                "import pathlib, subprocess",
                'p = subprocess.Popen(["/bin/sleep", "300"], start_new_session=True)',
                `pathlib.Path(${JSON.stringify(pidFile)}).write_text(str(p.pid))`,
                "print('the control started', p.pid)",
              ].join("\n"),
              timeout: 600,
            }),
          ]
        : [{ type: "text", text: "The control is done." }],
  });
  const child = await childOf(pane, pidFile);

  const after = await pane.until("the turn that answers the control's result", () =>
    pane.turns().find((turn) => conversation(turn).includes("the control started"))
  );

  await span(
    QUIET_MS,
    "a watch that judges nothing writes no record, sends no notice and ends no process, so neither a read of the pane's state nor a later action's effect shows it held: the span is the bound and two of the plugin's sweeps"
  );
  await pane.settled();
  const records = await paneRead(() => pane.records());
  const restarts = await paneRead(() => pane.restarts());
  const publishes = pane.publishes();
  const childRuns = await runs(child);
  const running = pane.running();
  const exits = await paneRead(() => readFile(exitsFile(state), "utf8"));
  return { after, records, restarts, publishes, childRuns, running, exits };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a cell that finishes inside its bound is left alone: no record, no notice, no process ended, and its result comes back as usual",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("control-state");
    const pidFile = path.join(scratchDir("control-pid"), "child.pid");
    const { after, records, restarts, publishes, childRuns, running, exits } = await observeAction(
      {
        file: THIS_FILE,
        name: "a cell that finishes inside its bound is left alone: no record, no notice, no process ended, and its result comes back as usual",
      },
      () => observeQuietControl(state, pidFile)
    );

    expect(conversation(after)).toContain("the control started");
    expect(readValue(records)).toEqual([]);
    expect(readValue(restarts)).toEqual([]);
    expect(publishes).toEqual([]);
    expect(childRuns).toBe(true);
    expect(running).toBe(true);
    await expect(asPromise(exits)).rejects.toThrow();
  },
  COLD_PANE_GUARD_MS
);

type RunnerEnds = {
  readonly evidence: StallEvidenceRecord;
} & (
  | {
      readonly runnerMissing: unknown;
    }
  | {
      readonly runner: StallEvidenceProcess;
      readonly ended: StallStepTranscript;
      readonly after: Request;
      readonly records: PaneRead<readonly StallWatchRecord[]>;
      readonly running: boolean;
    }
);

async function observeRunnerEnds(state: string): Promise<RunnerEnds> {
  const pane = await startPane({
    name: "stall-runner",
    stateDir: state,
    reply: (index) => {
      if (index === 1) return [WARM_CELL];
      if (index === 2) {
        return [
          call("eval", {
            language: "py",
            code: ["import time", "while True:", "    time.sleep(0.5)"].join("\n"),
            timeout: 600,
          }),
        ];
      }
      return [{ type: "text", text: "The call came back." }];
    },
  });

  const evidence = await pane.until("the evidence for the stuck call", async () =>
    ofKind(await pane.records(), "evidence").at(0)
  );
  let runner: StallEvidenceProcess;
  try {
    runner = kernelOf(evidence);
  } catch (error) {
    return { evidence, runnerMissing: error };
  }

  const ended = await pane.until("the first step of the ladder", async () =>
    stepOf(await pane.records(), "end-processes")
  );
  await gone(pane, runner.pid);

  const after = await pane.until("the turn that answers the call's result", () =>
    pane.turns().find((turn) => conversation(turn).includes("Kernel died"))
  );
  await pane.settled();
  const records = await paneRead(() => pane.records());
  return { evidence, runner, ended, after, records, running: pane.running() };
}

test.skipIf(skip)(
  "a cell with no child, on a kernel older than its call: the first step ends this session's own `eval` runner, which is the rule that needs the runner's real command",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("runner-state");
    const observed = await observeAction(
      {
        file: THIS_FILE,
        name: "a cell with no child, on a kernel older than its call: the first step ends this session's own `eval` runner, which is the rule that needs the runner's real command",
      },
      () => observeRunnerEnds(state)
    );

    expect(observed.evidence.arguments).toContain("while True");
    if ("runnerMissing" in observed) throw observed.runnerMissing;
    const { runner, ended, after, records, running } = observed;
    expect(runner.command).toMatch(/omp-python-runner-[^\s]*\.py$/);
    expect(runner.command).toContain("/runner-");

    expect(ended.outcome).toBe("ended 1 process of the call");

    expect(conversation(after)).toContain("Kernel died");
    expect(ofKind(readValue(records), "step").map((record) => record.step)).toEqual([
      "end-processes",
    ]);
    expect(running).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

interface SteerKeepsBook {
  readonly evidence: StallEvidenceRecord;
  readonly ended: StallStepTranscript;
  readonly steered: Request;
  readonly frames: readonly Record<string, unknown>[];
  readonly ends: readonly AgentEndSeen[];
  readonly running: boolean;
}

async function observeSteerKeepsBook(state: string, pidFile: string): Promise<SteerKeepsBook> {
  const pane = await startPane({
    name: "stall-steer",
    stateDir: state,
    steer: { text: STEER_TEXT, when: "legion-watch-steer-pid" },
    gate: pidFile,
    reply: warmedWedge(pidFile, { goOn: true }, "Noted."),
  });
  const child = await childOf(pane, pidFile);

  const evidence = await pane.until("the evidence for the stuck call", async () =>
    ofKind(await pane.records(), "evidence").at(0)
  );
  const ended = await pane.until("the first step of the ladder", async () =>
    stepOf(await pane.records(), "end-processes")
  );
  await gone(pane, child);

  const steered = await pane.until("the turn the steering delivery started", () =>
    pane.turns().find((turn) => conversation(turn).includes(STEER_TEXT))
  );
  const frames = [...pane.frames()];

  const ends = await pane.until("the two run ends this session reported", async () => {
    const seen = await pane.agentEnds();
    return seen.length >= 2 ? seen : undefined;
  });
  return { evidence, ended, steered, frames, ends, running: pane.running() };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a steering delivery into the turn a wedged cell holds open takes nothing out of the watch's book, and the entry closes the run's calls at an end an extension could have told apart",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("steer-state");
    const pidFile = path.join(scratchDir("steer-pid"), "child.pid");
    const { evidence, ended, steered, frames, ends, running } = await observeAction(
      {
        file: THIS_FILE,
        name: "a steering delivery into the turn a wedged cell holds open takes nothing out of the watch's book, and the entry closes the run's calls at an end an extension could have told apart",
      },
      () => observeSteerKeepsBook(state, pidFile)
    );

    expect(evidence.tool).toBe("eval");
    expect(evidence.rule).toEqual({ kind: "bound", boundMs: BOUND_MS });
    expect(ended.toolCallId).toBe(evidence.toolCallId);

    expect(conversation(steered)).toContain(STEER_TEXT);
    expect(
      frames.filter((frame) => frame.type === "agent_end").map((frame) => frame.isTerminal)
    ).toContain(false);

    expect(ends.map((end) => end.pendingMessages)).toEqual([true, false]);
    expect(running).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

interface BackgroundedShell {
  readonly end: Record<string, unknown>;
  readonly shellRuns: boolean;
  readonly records: PaneRead<readonly StallWatchRecord[]>;
  readonly publishes: readonly Record<string, unknown>[];
  readonly running: boolean;
}

async function observeBackgroundedShell(
  state: string,
  pidFile: string
): Promise<BackgroundedShell> {
  const pane = await startPane({
    name: "stall-background",
    stateDir: state,
    steer: { text: STEER_TEXT, when: "legion-watch-background-pid" },
    boundMs: 600_000,
    reply: (index) =>
      index === 1
        ? [
            call("bash", {
              command: `echo $$ > ${JSON.stringify(pidFile)}; while true; do sleep 0.5; done`,
              timeout: SHELL_DEADLINE_MS / 1_000,
            }),
          ]
        : [
            call("eval", {
              language: "py",
              code: ["import time", "while True:", "    time.sleep(0.5)"].join("\n"),
              timeout: 600,
            }),
          ],
  });
  const shell = await childOf(pane, pidFile);

  const end = await pane.until("the host's own end of the call", () =>
    pane.frames().find((frame) => frame.type === "tool_execution_end")
  );
  const shellRuns = await runs(shell);

  await span(
    SHELL_DEADLINE_MS + QUIET_MS,
    "a closed record is judged by no sweep and so writes nothing, which neither a read of the pane's state nor a later action's effect can show: the span is the call's own deadline, the grace and several sweeps"
  );
  await pane.settled();
  const records = await paneRead(() => pane.records());
  return { end, shellRuns, records, publishes: pane.publishes(), running: pane.running() };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a shell call the host backgrounds leaves the watch's book with the host's own end, past the moment its own deadline would have had it judged, while the process it started runs on",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("background-state");
    const pidFile = path.join(scratchDir("background-pid"), "child.pid");
    const { end, shellRuns, records, publishes, running } = await observeAction(
      {
        file: THIS_FILE,
        name: "a shell call the host backgrounds leaves the watch's book with the host's own end, past the moment its own deadline would have had it judged, while the process it started runs on",
      },
      () => observeBackgroundedShell(state, pidFile)
    );

    expect(end.isError).toBe(false);
    expect(end.result).toMatchObject({ details: { async: { state: "running" } } });
    expect(shellRuns).toBe(true);

    expect(readValue(records)).toEqual([]);
    expect(publishes).toEqual([]);
    expect(running).toBe(true);
  },
  COLD_PANE_GUARD_MS
);
