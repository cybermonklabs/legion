import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { call, newestMessage, type Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import type {
  StallEvidenceProcess,
  StallEvidenceRecord,
  StallStepTranscript,
  StallWatchRecord,
} from "../src/stall-evidence";
import {
  ARCHITECT_TOPIC,
  asPromise,
  BOUND_MS,
  COLD_PANE_GUARD_MS,
  conversation,
  exitsFile,
  gone,
  ISSUE,
  kernelOf,
  ofKind,
  type PaneRead,
  paneRead,
  ROLE,
  readValue,
  runs,
  STEP_MS,
  skip,
  stepOf,
  useWatchdogPane,
  WARM_CELL,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const { childOf, scratchDir, startPane } = useWatchdogPane();

const THIS_FILE = "packages/pi-legion/extensions/legion-stall-watchdog-omp.test.ts";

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
