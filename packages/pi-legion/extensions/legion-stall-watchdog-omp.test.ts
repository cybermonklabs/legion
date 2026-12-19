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

// The stall watch's ladder on the real Oh My Pi (INFRA-1274's `k6`): a worker whose tool call
// stops, carried through the three steps of `@legion/pi-shared/stall-watchdog` by this package's
// four collaborators, against the binary that ships. Only the real binary can say any of this: the
// clock the watch judges a call by starts at the host's own `tool_execution_start`, the processes
// the first step ends are the ones this host really started, the second step is the host's
// `ctx.abort()` and the turn it does or does not end, and the last step is this process exiting
// with the status the daemon reads as a death.
//
// LEGION_TEST_OMP names the binary and LEGION_TEST_NATS_URL the server the pane's Envoy
// registration opens its relay subject on, as in legion-phase-stall-omp.test.ts: a run without
// both skips, except on GitHub Actions, where a skip would hide the only run of the check on the
// host that ships it (GITHUB_ACTIONS, not CI: agent harnesses on the devbox export CI=true).
//
// **What was measured here on 2026-11-07, against `/opt/omp/bin/omp` (`omp/18.16.0`) in
// `--mode rpc`**, and what each case below is built on:
//
//  1. **An `eval` cell with an explicit long deadline holds the turn open and writes no end
//     frame**: no `tool_execution_end`, no `turn_end`, no `agent_end`, until something ends it.
//     Its deadline is one the host may pause (`STALL_PAUSED_DEADLINE_TOOLS`), so the watch judges
//     it by the role's bound alone, which is the number these cases set low.
//  2. **`tool_execution_start` reaches the plugin about a second after the cell has begun.** The
//     kernel, and a child the cell starts at once, are already running when the watch starts the
//     call's clock, so the "started after the call" rule (`src/stall-recovery.ts`, rule 2) cannot
//     see them. Each case that wants that rule has its cell wait before it forks; the case that
//     wants the runner rule (the last one here) runs a cell with no child at all.
//
//     **On a session whose `eval` kernel does not exist yet, that second is a race, and the
//     kernel is what it is played for.** The first cell of a session starts the kernel too, so
//     the kernel's own start and the call's recorded start are that second of host plumbing
//     apart, in no fixed order: measured here the kernel is the older by 0.95 s and the step ends
//     the child alone, but the margin is that second less the interpreter's own startup, so a
//     host slower to get `python3` onto `/proc` puts the kernel at or after the call's start,
//     where rule 2 takes it along with the child. Measured by delaying the interpreter — a
//     `python3` on the pane's PATH that sleeps two seconds before running the real one — the
//     first step's outcome became "ended 3 processes of the call" (the shim, the interpreter and
//     the child), the host answered the cell with "Kernel died", and the ladder took no further
//     step, because a call that ends closes its own record. That is what CI reported as "ended 2
//     processes of the call" on a machine of its own speed. Every case whose kernel must outlive
//     the call it wedges therefore warms the kernel with a cell of its own first (`warmedWedge`):
//     a kernel started by a turn that has already ended is older than the call being judged by
//     the whole of that turn — 1.4 s here — and the slower the host, the older it is.
//  3. **`ctx.abort()` ends every wedged call this file could build, and resolves only once that
//     call has ended.** Five shapes were tried against the pin: an `eval` cell looping in
//     `time.sleep`; one ignoring SIGINT; one ignoring SIGINT, SIGTERM and SIGHUP, which the host
//     answered by shutting the kernel down; one blocked in a host `wait()` on a subagent whose
//     model request never answered; and a `pty: true` shell command trapping every signal. Each
//     came back within about five seconds of the abort, with the turn ended — and a turn that
//     ends closes the call's record, so the ladder's last step, which runs *only* where the abort
//     did not end the turn, has no tool call on this binary that can reach it. The two cases that
//     prove that last step therefore take `abort` off the session context the host hands its
//     extensions, with a one-handler extension written into the case's own scratch root: that is
//     exactly the host `src/stall-abort.ts` documents ("A host with no `abort()` … throws from
//     here"). Nothing of the plugin is replaced, and everything else in those cases is the real
//     thing — the real worker exits, the real counter file is written and read back by the
//     relaunch, and the real notice reaches the listener.

// Every row of this file starts a cold Oh My Pi pane (a pinned binary spawning and registering over
// NATS, which reads 5-6 s before the row's own work begins) and then drives the ladder's steps, so it
// needs more than Bun's 5000 ms default in every mode: `bun run test`'s workers declare 300000 ms
// (`test-timeout-preload.ts`), but a run of this file alone takes no worker and keeps 5000 ms. Each
// row therefore takes a guard of its own, as the cold-pane row of
// `legion-background-subagent-omp.test.ts` does: the row body calls `useRowGuard` for the shared
// wait's deadline and passes the same value as `test`'s third argument for Bun's row kill, so a pane
// wait that never answers gives up by name before Bun ends the row. The afterEach passes it as its
// own hook timeout, because its cleanup is raw awaits: each pane's steps kill a real Oh My Pi and
// wait for it to be reaped, close the stand-in server and the socket that refuses NATS, and remove a
// scratch root holding that pane's home, its sessions and its `eval` kernel's temporary files. On a
// loaded pod that is seconds of real work: one run of three at `c9f2ddf3c71f`, under Bun's 5 s
// default for a hook, came back 6 pass, 2 fail with 68 `expect()` calls against a clean run's 83,
// two cases cut short at the hook rather than at an assertion. See packages/pi-legion/package.json's
// "//" note for the readings and their runs.
const COLD_PANE_GUARD_MS = 300_000;

afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** A directory of one case's own: the claim's state directory, or where a cell writes the pid of
 * the child it started. The maker is made here rather than in `stall-watchdog-pane.ts`, because
 * it registers its own `afterEach` where it is called and Bun evaluates an imported module once
 * per process (`packages/test-fixtures/src/temporary-directories.ts`). */
const scratchDir = temporaryDirectories("legion-watch");

/** This file as a timing driver names its rows, from the repository's root. Each case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/legion-stall-watchdog-omp.test.ts";

/**
 * One read a case takes of its live pane or of what the pane left (its transcript, its counter
 * file, a process of its tree), where the case reads it: what it gave, or the error it threw. The
 * case names that error where it asserts on the read, after what it asserts before it, so the
 * error is part of what the pane left rather than an end of the action, as
 * `legion-phase-stall-omp.test.ts` reads its pane.
 */
type PaneRead<T> = { readonly value: T } | { readonly error: unknown };

/** Runs `read` to its outcome, its value or the error it threw, and throws nothing itself. */
async function paneRead<T>(read: () => Promise<T>): Promise<PaneRead<T>> {
  try {
    return { value: await read() };
  } catch (error) {
    return { error };
  }
}

/** What `read` gave; the error it threw is thrown here, where the case reads it. */
function readValue<T>(read: PaneRead<T>): T {
  if ("error" in read) throw read.error;
  return read.value;
}

/** `read` as the promise it settled as, its value resolved or its error rejected: a case that
 * asserts a read rejects asserts it on this, as it asserted it on the read itself. */
function asPromise<T>(read: PaneRead<T>): Promise<T> {
  return "error" in read ? Promise.reject(read.error) : Promise.resolve(read.value);
}

/** What the case's pane showed, each part read where the case reads it: what the case asserts
 * on, and all it asserts on. */
interface ChildEnds {
  /** The pid of the child the cell started. */
  readonly child: number;
  /** The evidence the watch wrote for the stuck call. */
  readonly evidence: StallEvidenceRecord;
  /** The owner's notice: the pane's first publish. */
  readonly notice: Record<string, unknown>;
  /** Every route the pane had asked the stand-in for once that notice had come. */
  readonly paths: readonly string[];
  /** The ladder's first step. */
  readonly ended: StallStepTranscript;
  /** Whether the session's `eval` kernel ran once the child was gone, or the error that read
   * threw. */
  readonly kernelRuns: PaneRead<boolean>;
  /** The turn that answers the call's result. */
  readonly after: Request;
  /** The launch's stall-watch records, read once the transcript ended on a finished line. */
  readonly records: PaneRead<readonly StallWatchRecord[]>;
  /** The messages the worker sent its own session, read right after. */
  readonly restarts: PaneRead<readonly string[]>;
  /** Whether omp still ran, read right after. */
  readonly running: boolean;
}

/**
 * The whole action of the case below: starts the pane, whose cell wedges on a child it then
 * waits for, takes the child's pid, waits for the evidence, the owner's notice and the first
 * step, reads the routes asked, waits for the child to be gone, reads whether the kernel runs,
 * waits for the turn that answers the call and for the transcript to settle, and reads the
 * records, the restarts and whether omp runs. It asserts nothing.
 */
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
  // An absence read taken while the pane is mid-write would be the absence of a line still
  // being written, not of the record: `records()` withholds an unfinished last line while the
  // pane runs (test/transcript-entries.ts, dispatch://INFRA-2188), so this waits for the
  // transcript to end on a newline before it reads one.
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

    // The evidence, written before any step ran: the call's own clock, the rule that judged it —
    // the role's bound, since the host may pause an `eval` deadline — and the child in the tree
    // the reader took from `/proc`.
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

    // The owner's notice: one publish to the tree's architect, the sentence that names the call,
    // and the whole record as its payload.
    expect(notice.topic).toBe(ARCHITECT_TOPIC);
    expect(String(notice.message)).toContain(`The ${ROLE} of ${ISSUE}`);
    expect(String(notice.message)).toContain("has a `eval` call that has not returned");
    expect(JSON.parse(String(notice.payload))).toMatchObject({
      kind: "evidence",
      toolCallId: evidence.toolCallId,
    });

    // The notice asks the daemon what this claim owes for the architect that owns it, and never
    // reads the whole project body (dispatch://INFRA-2694): the stall evidence takes that reader
    // from the plugin's wiring.
    expect(paths).toContain("/legion/v1/claims/owed");
    expect(paths).not.toContain("/legion/v1/state");

    // The first step: the child, and only the child — the cell's own child gone, this session's
    // kernel untouched, and exactly one process ended. The count is pinned again because the
    // warming cell is what made it deterministic: the kernel was started by a turn that had
    // already ended, so it is older than the judged call by the whole of that turn and rule 2
    // can never take it along with the child, on this host or a slower one (measurement 2).
    // Unwarmed, the kernel's start and the call's are a second of host plumbing apart in no
    // fixed order, which is what made the count 2 on CI's lane and 3 with a delayed
    // interpreter; warmed, the only process started inside the call is the cell's own child. A
    // step that took the kernel too would end the call instead of letting it come back.
    expect(ended.toolCallId).toBe(evidence.toolCallId);
    expect(ended.outcome).toBe("ended 1 process of the call");
    expect(readValue(kernelRuns)).toBe(true);

    // The cell was waiting on that child, so the call came back on its own: the next turn carries
    // its result, and the ladder never took a second step.
    expect(conversation(after)).toContain("the child is gone");
    const records = readValue(recordsRead);
    expect(ofKind(records, "step").map((record) => record.step)).toEqual(["end-processes"]);
    expect(ofKind(records, "stopped")).toEqual([]);
    expect(readValue(restarts)).toEqual([]);
    expect(running).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

/** What the case's pane showed, each part read where the case reads it: what the case asserts
 * on, and all it asserts on. */
interface AbortTurn {
  /** The evidence the watch wrote for the stuck call. */
  readonly evidence: StallEvidenceRecord;
  /** The ladder's first step. */
  readonly ended: StallStepTranscript;
  /** Whether the session's `eval` kernel ran once the child was gone, or the error that read
   * threw. */
  readonly kernelRuns: PaneRead<boolean>;
  /** Every publish the pane had made, read right after. */
  readonly publishes: readonly Record<string, unknown>[];
  /** The ladder's second step. */
  readonly aborted: StallStepTranscript;
  /** The turn the worker's own message started. */
  readonly again: Request;
  /** The messages the worker sent its own session, read once the transcript ended on a
   * finished line. */
  readonly restarts: PaneRead<readonly string[]>;
  /** Whether omp still ran, read right after. */
  readonly running: boolean;
  /** The launch's stall-watch records, read once the transcript ended on a finished line again. */
  readonly records: PaneRead<readonly StallWatchRecord[]>;
  /** The claim's counter file, read right after. */
  readonly exits: PaneRead<string>;
}

/**
 * The whole action of the case below: starts the pane, whose cell goes on after its child dies,
 * takes the child's pid, waits for the evidence and the first step, waits for the child to be
 * gone, reads whether the kernel runs and the publishes, waits for the second step and the turn
 * the worker's own message starts, and, each after the transcript settles, reads the restarts
 * and whether omp runs, then the records and the counter file. It asserts nothing.
 */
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

    // The same first step as the case above, with the same pinned count and for the same reason:
    // the evidence, the owner's one notice, the cell's own child ended and nothing else, and the
    // kernel the warming cell started a turn earlier still running. The warm-up is what makes
    // the count deterministic — a kernel older than the judged call by a whole turn is one rule
    // 2 can never take (measurement 2) — and here a step that took the kernel would end the
    // call, leaving no turn for the second step to abort.
    expect(ended.toolCallId).toBe(evidence.toolCallId);
    expect(ended.outcome).toBe("ended 1 process of the call");
    expect(readValue(kernelRuns)).toBe(true);
    expect(publishes.map((publish) => publish.topic)).toEqual([ARCHITECT_TOPIC]);

    // The cell went on without its child, so the second step ran: the host's own abort ended the
    // turn, and the worker put one message in front of its own session.
    expect(aborted.outcome).toBe(
      "the turn was ended with the host's abort(); the session was sent the message naming the ended call"
    );
    expect(aborted.openMs).toBeGreaterThanOrEqual(ended.openMs + STEP_MS);

    // The session is the same session, and it took a turn on the message it sent itself: the
    // newest of the turn's own messages, past the date/cwd reminder the host sends after it when
    // the local date has changed since the wedging turn's request, as it does for a case that
    // runs across midnight (`ownMessages` in the harness).
    expect(newestMessage(again.body)).toContain("`eval` call");
    expect(newestMessage(again.body)).toContain("Decide whether that call is still worth making");
    const restarts = readValue(restartsRead);
    expect(restarts).toHaveLength(1);
    expect(restarts[0]).toContain("Your turn was ended because its `eval` call");
    expect(running).toBe(true);

    // The ladder stopped at the abort: the turn it ended closed the call's record, so the step
    // that ends this process never ran, nothing was told that the ladder had stopped, and no
    // exit was counted.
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

/** What the case's three launches showed, each part read where the case reads it: what the case
 * asserts on, and all it asserts on. */
interface ExitCap {
  /** The first launch's last step. */
  readonly firstExit: StallStepTranscript;
  /** The first launch's records, read once that step was there. */
  readonly firstRecords: PaneRead<readonly StallWatchRecord[]>;
  /** The status the first launch's omp exited with. */
  readonly firstStatus: number;
  /** The claim's counter file, read once the first launch had exited, before the second
   * started. */
  readonly firstCount: PaneRead<string>;
  /** The second launch's last step. */
  readonly secondExit: StallStepTranscript;
  /** The status the second launch's omp exited with. */
  readonly secondStatus: number;
  /** The counter file, read once the second launch had exited, before the third started. */
  readonly secondCount: PaneRead<string>;
  /** The third launch's record of the ladder stopping short. */
  readonly stopped: StallStoppedTranscript;
  /** The third launch's notice that the ladder stopped short. */
  readonly told: Record<string, unknown>;
  /** Whether the third launch's omp still ran once two step gaps had passed. */
  readonly thirdRunning: boolean;
  /** The counter file, read right after. */
  readonly thirdCount: PaneRead<string>;
}

/**
 * The whole action of the case below: three launches of the same claim on `state`, each with no
 * host `abort()` and its cell's pid in its own file of `pidFiles`. The first and the second each
 * wait for the last step, the first's records read, for the exit, and the counter file read; the
 * third waits for the ladder stopping short and its notice, holds two step gaps, and reads whether
 * omp runs and the counter file. It asserts nothing.
 */
async function observeExitCap(
  state: string,
  pidFiles: readonly [string, string, string]
): Promise<ExitCap> {
  /** One launch of the same claim on that state directory, whose host has no `abort()` and so
   * steps on that host's own gap (`NO_ABORT_STEP_MS`). */
  const launch = async (name: string, pidFile: string): Promise<StallPane> => {
    const pane = await startPane({
      name,
      stateDir: state,
      denyAbort: true,
      gate: pidFile,
      // Warmed, as every case whose cell must outlive the first step is: a kernel this call
      // started itself would go with the child, and a call that ends takes the ladder's
      // remaining steps with it (measurement 2).
      reply: warmedWedge(pidFile, { goOn: true }, "Noted."),
    });
    await childOf(pane, pidFile);
    return pane;
  };
  const [firstPid, secondPid, thirdPid] = pidFiles;

  // The first launch: the abort fails for the host's own reason, so the ladder takes its last
  // step and this worker ends itself with the status the daemon reads as a death.
  const first = await launch("stall-exit-1", firstPid);
  const firstExit = await first.until("the last step of the ladder", async () =>
    stepOf(await first.records(), "exit-process")
  );
  const firstRecords = await paneRead(() => first.records());
  const firstStatus = await first.exited;
  const firstCount = await paneRead(() => readFile(exitsFile(state), "utf8"));

  // The daemon relaunches the claim in the same pod, so the next worker reads that count back
  // and spends the last exit the cap allows.
  const second = await launch("stall-exit-2", secondPid);
  const secondExit = await second.until("the last step of the second launch", async () =>
    stepOf(await second.records(), "exit-process")
  );
  const secondStatus = await second.exited;
  const secondCount = await paneRead(() => readFile(exitsFile(state), "utf8"));

  // The launch after that is at the cap: it ends nothing, writes why, and hands its owner a
  // session that is stuck rather than a claim the daemon would fail.
  const third = await launch("stall-exit-3", thirdPid);
  const stopped = await third.until("the ladder stopping short", async () =>
    ofKind(await third.records(), "stopped").at(0)
  );
  const told = await third.until("the notice that the ladder stopped short", () =>
    third.publishes().find((publish) => String(publish.message).includes("cannot recover"))
  );
  // The process is what the cap protects, and an exit the ladder did not take emits no signal:
  // no record, no request, and the stopped ladder's later sweeps write nothing either. The span
  // is two of this pane's own step gaps.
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

test.skipIf(skip)(
  "a call the abort does not end: the worker ends its own process, the count survives in the state directory, and the launch that reaches the cap ends nothing and tells its owner",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("exit-state");
    /** Where each launch's cell writes its child's pid, each in a directory of its own. */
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

    // The first launch ended itself with the status the daemon reads as a death.
    expect(stepOf(readValue(firstRecords), "abort-turn")?.outcome).toContain(
      "the host's abort() failed: this host has no ctx.abort()"
    );
    expect(firstExit.outcome).toBe(`ending this process, stall exit 1 of ${STALL_EXIT_CAP}`);
    expect(firstStatus).toBe(STALL_EXIT_CODE);
    expect(JSON.parse(readValue(firstCount))).toMatchObject({
      exits: 1,
      who: `${ISSUE.toLowerCase()}-${ROLE}`,
    });

    // The relaunch read that count back and spent the last exit the cap allows.
    expect(secondExit.outcome).toBe(
      `ending this process, stall exit ${STALL_EXIT_CAP} of ${STALL_EXIT_CAP}`
    );
    expect(secondStatus).toBe(STALL_EXIT_CODE);
    expect(JSON.parse(readValue(secondCount))).toMatchObject({
      exits: STALL_EXIT_CAP,
    });

    // The launch at the cap ended nothing, wrote why, and told its owner.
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

/** What the case's pane showed, each part read where the case reads it: what the case asserts
 * on, and all it asserts on. */
interface UnreadableCounter {
  /** The record of the ladder stopping short. */
  readonly stopped: StallStoppedTranscript;
  /** The notice that it stopped short. */
  readonly told: Record<string, unknown>;
  /** Whether omp still ran once two step gaps had passed. */
  readonly running: boolean;
}

/**
 * The whole action of the case below: starts the pane with no host `abort()` over the counter
 * file the case made unreadable, takes the child's pid, waits for the ladder stopping short and
 * its notice, holds two step gaps, and reads whether omp runs. It asserts nothing.
 */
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
  // As above: the proposition is a process that is still there, for two of this pane's step
  // gaps.
  await span(
    2 * NO_ABORT_STEP_MS,
    "an exit the ladder did not take writes no record and makes no request, so neither a read of the pane's state nor a later action's effect shows it was spared: two step gaps pass the moment the next step would have run"
  );
  return { stopped, told, running: pane.running() };
}

test.skipIf(skip)(
  "a counter file the worker cannot read ends no process: the ladder stops at its last step and tells its owner instead",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("unreadable-state");
    // A counter file this worker may not read: a count it cannot trust is one it will not end its
    // own process on.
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

/** What the control's pane showed, each part read where the case reads it: what the case asserts
 * on, and all it asserts on. */
interface QuietControl {
  /** The turn that answers the control's result. */
  readonly after: Request;
  /** The launch's stall-watch records, read once the quiet span had passed and the transcript
   * ended on a finished line. */
  readonly records: PaneRead<readonly StallWatchRecord[]>;
  /** The messages the worker sent its own session, read right after. */
  readonly restarts: PaneRead<readonly string[]>;
  /** Every publish the pane had made, read right after. */
  readonly publishes: readonly Record<string, unknown>[];
  /** Whether the child the cell left running still ran, read right after. */
  readonly childRuns: boolean;
  /** Whether omp still ran, read right after. */
  readonly running: boolean;
  /** The claim's counter file, read right after. */
  readonly exits: PaneRead<string>;
}

/**
 * The whole action of the control below: starts the pane, whose cell starts a child and returns
 * at once, takes the child's pid, waits for the turn that answers the cell, holds the bound and
 * two sweeps, waits for the transcript to settle, and reads the records, the restarts, the
 * publishes, whether the child and omp run, and the counter file. It asserts nothing.
 */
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

  // The cell returned at once, so its result is the next turn's and nothing about it is overdue.
  const after = await pane.until("the turn that answers the control's result", () =>
    pane.turns().find((turn) => conversation(turn).includes("the control started"))
  );

  // Past the bound and two sweeps: the proposition is that the watch did nothing at all.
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
    // The child the cell left running is still running: the first step ends the processes of a
    // call that is overdue, and no call here was.
    expect(childRuns).toBe(true);
    expect(running).toBe(true);
    await expect(asPromise(exits)).rejects.toThrow();
  },
  COLD_PANE_GUARD_MS
);

/**
 * What the case's pane showed, each part read where the case reads it: what the case asserts on,
 * and all it asserts on. The runner is what the case waits on after the first step, so where the
 * evidence names none (`kernelOf` throws) the action ends there with that error, which the case
 * throws where it reads the runner.
 */
type RunnerEnds = {
  /** The evidence the watch wrote for the stuck call. */
  readonly evidence: StallEvidenceRecord;
} & (
  | {
      /** The error `kernelOf` threw on the evidence. */
      readonly runnerMissing: unknown;
    }
  | {
      /** This session's `eval` runner, as the evidence found it. */
      readonly runner: StallEvidenceProcess;
      /** The ladder's first step. */
      readonly ended: StallStepTranscript;
      /** The turn that answers the call's result. */
      readonly after: Request;
      /** The launch's stall-watch records, read once the transcript ended on a finished line. */
      readonly records: PaneRead<readonly StallWatchRecord[]>;
      /** Whether omp still ran, read right after. */
      readonly running: boolean;
    }
);

/**
 * The whole action of the case below: starts the pane, whose second cell forks nothing on a
 * kernel the first one started, waits for the evidence and finds the runner in it, waits for the
 * first step and for the runner to be gone, waits for the turn that answers the call and for the
 * transcript to settle, and reads the records and whether omp runs. It asserts nothing.
 */
async function observeRunnerEnds(state: string): Promise<RunnerEnds> {
  const pane = await startPane({
    name: "stall-runner",
    stateDir: state,
    // The first cell starts the kernel and returns, so the second cell's runner is older than
    // the call that wedges: the one process rule 3 of `src/stall-recovery.ts` may end, and the
    // only thing left to end when a cell forks nothing.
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

  // Ending the runner ends the call: the host hands back a dead kernel, so the ladder takes no
  // second step and this worker goes on with its work.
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

    // The evidence is the wedging cell's, not the warming cell's: a warming cell slow enough to
    // outlast the bound would be judged first, and its runner is the same kernel.
    expect(observed.evidence.arguments).toContain("while True");
    // The runner as this host really writes it: a directory named for the user, holding a file
    // named for the kernel. The pattern that identified a runner stopped at the first path
    // separator, so it matched nothing here and this step ended nothing — which is what this case
    // caught and `STALL_TOOL_RUNNERS` now spans.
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

/** What the case's pane showed, each part read where the case reads it: what the case asserts
 * on, and all it asserts on. */
interface SteerKeepsBook {
  /** The evidence the watch wrote for the stuck call. */
  readonly evidence: StallEvidenceRecord;
  /** The ladder's first step. */
  readonly ended: StallStepTranscript;
  /** The turn the steering delivery started. */
  readonly steered: Request;
  /** Every RPC frame omp had printed once that turn had come. */
  readonly frames: readonly Record<string, unknown>[];
  /** The two run ends this session reported, once it had. */
  readonly ends: readonly AgentEndSeen[];
  /** Whether omp still ran, read right after. */
  readonly running: boolean;
}

/**
 * The whole action of the case below: starts the pane with a steering delivery that lands as its
 * wedging cell begins, takes the child's pid, waits for the evidence and the first step, waits
 * for the child to be gone and for the turn the delivery started, reads the frames, waits for
 * the session's two run ends, and reads whether omp runs. It asserts nothing.
 */
async function observeSteerKeepsBook(state: string, pidFile: string): Promise<SteerKeepsBook> {
  const pane = await startPane({
    name: "stall-steer",
    stateDir: state,
    // The delivery lands as the wedging cell begins, which is where a message from this
    // worker's architect lands while its turn is parked in a call (steerExtension).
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

    // The steer does not free the agent from the call: the host neither backgrounds the cell nor
    // ends the turn for it, so the call is still the turn's and still the watch's to judge. The
    // evidence is the proposition — a watch that had lost the call would write nothing at all,
    // and every delivery a worker gets would be a hole in this change.
    expect(evidence.tool).toBe("eval");
    expect(evidence.rule).toEqual({ kind: "bound", boundMs: BOUND_MS });
    expect(ended.toolCallId).toBe(evidence.toolCallId);

    // Then the turn the abort ended settles, and the host has the steered message to go on with:
    // the run's own end says so — `isTerminal` false on the RPC frame — and the host starts
    // another turn for that message at once, which the worker answers.
    expect(conversation(steered)).toContain(STEER_TEXT);
    expect(
      frames.filter((frame) => frame.type === "agent_end").map((frame) => frame.isTerminal)
    ).toContain(false);

    // **And the close at that end is a choice.** An extension is told which end it is: the host
    // answers `ctx.hasPendingMessages()` true at the non-terminal end and false at the terminal
    // one that follows, which is what this pane's own steering extension records. The stall
    // watch reads none of it and closes the run's calls at either end, because the host writes
    // every call's `tool_execution_end` before a run's `turn_end` and `agent_end` — so no call of
    // the run is open at that point — and because the turn after it is a turn of its own, which a
    // ladder judging the ended run's calls would abort (the stall watch's `agent_end` handler in
    // `legion.ts`, and the case in `legion.test.ts` that drives `willContinue`).
    expect(ends.map((end) => end.pendingMessages)).toEqual([true, false]);
    expect(running).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

/** What the case's pane showed, each part read where the case reads it: what the case asserts
 * on, and all it asserts on. */
interface BackgroundedShell {
  /** The host's own `tool_execution_end` frame of the shell call. */
  readonly end: Record<string, unknown>;
  /** Whether the command the call started ran at that end. */
  readonly shellRuns: boolean;
  /** The launch's stall-watch records, read once the span had passed and the transcript ended
   * on a finished line. */
  readonly records: PaneRead<readonly StallWatchRecord[]>;
  /** Every publish the pane had made, read right after. */
  readonly publishes: readonly Record<string, unknown>[];
  /** Whether omp still ran, read right after. */
  readonly running: boolean;
}

/**
 * The whole action of the case below: starts the pane with a raised bound and a steering delivery
 * that lands as its shell call begins, takes the shell's pid, waits for the host's own end of the
 * call and reads whether the shell runs, holds the call's deadline, the grace and two sweeps,
 * waits for the transcript to settle, and reads the records, the publishes and whether omp runs.
 * It asserts nothing.
 */
async function observeBackgroundedShell(
  state: string,
  pidFile: string
): Promise<BackgroundedShell> {
  const pane = await startPane({
    name: "stall-background",
    stateDir: state,
    // Three things make this case able to fail, and each is here for that alone. **The
    // steer**, because a plain shell call is backgrounded on its own only after about a
    // minute, and the watch judges such a call by the deadline its arguments declare plus the
    // grace: a case long enough to hold the host's minute must declare a deadline longer than
    // itself, and then no sweep could judge the call whether the watch had closed it or not.
    // Steered, the host backgrounds it at once and the short deadline below falls inside the
    // case. **A raised bound**, so the only rule in play is that deadline and the cell below
    // is judged by nothing. **And a cell that never returns**, because no sweep judges
    // anything while the host reports the session idle (`src/stall-watchdog.ts`), which a
    // worker that has answered and stopped is: without it this case would be empty whatever
    // the watch held.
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

  // What the host does with a shell command that does not return: it backgrounds the command
  // and ends the call itself, with no error and the job still running (measurement 1 and
  // measurement 5 in `@legion/pi-shared/stall-watchdog`'s header).
  const end = await pane.until("the host's own end of the call", () =>
    pane.frames().find((frame) => frame.type === "tool_execution_end")
  );
  // The command the call started is running at that end, which is the whole of what makes
  // the closed record worth a case; the host kills the job itself at the deadline below, so
  // this is read here rather than at the end of the case.
  const shellRuns = await runs(shell);

  // So a backgrounded call is a closed call in this watch's book, and the process it started
  // lives on outside it. That is the right record and not a gap: the agent is no longer parked
  // in that call — the host freed its turn and handed it the job — and the ladder's steps would
  // end the processes of a call nobody is waiting on and abort a turn that is working. What the
  // agent does next is a call of its own with a clock of its own, and a session that then goes
  // quiet altogether is the daemon's backstop to end, not this watch's.
  //
  // The wait is what makes the emptiness mean something: the call declared its own deadline,
  // so a record still open would be overdue a grace later and written up by the next sweep
  // (`SWEEP_MS`). This waits past that moment and several sweeps beyond it, by `main`'s span:
  // the deadline and `QUIET_MS`, 9.5 s past the moment the record would come due. Driven:
  // with every close of the entry cut — `executionEnded`, `resultDelivered` and the `turnEnded`
  // of both `turn_end` and `agent_end` — this case is red, the sweep writing the evidence
  // and the ladder's steps for the backgrounded `bash` call. Cutting the two closing by id
  // alone leaves it green, and that is the system rather than the case: the host ends the
  // turn immediately after it backgrounds the call, so the turn's own close takes the record
  // either way. No live case can hold one of these four alone.
  await span(
    SHELL_DEADLINE_MS + QUIET_MS,
    "a closed record is judged by no sweep and so writes nothing, which neither a read of the pane's state nor a later action's effect can show: the span is the call's own deadline, the grace and several sweeps"
  );
  await pane.settled();
  const records = await paneRead(() => pane.records());
  return { end, shellRuns, records, publishes: pane.publishes(), running: pane.running() };
}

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

    // The host backgrounded the command and ended the call itself, with no error and the job
    // still running.
    expect(end.isError).toBe(false);
    expect(end.result).toMatchObject({ details: { async: { state: "running" } } });
    expect(shellRuns).toBe(true);

    // The closed record was judged by no sweep, past its deadline, the grace and several sweeps.
    expect(readValue(records)).toEqual([]);
    expect(publishes).toEqual([]);
    expect(running).toBe(true);
  },
  COLD_PANE_GUARD_MS
);
