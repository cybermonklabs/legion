import { expect, test } from "bun:test";
import * as path from "node:path";
import { call, type Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import type {
  StallEvidenceRecord,
  StallStepTranscript,
  StallWatchRecord,
} from "../src/stall-evidence";
import {
  type AgentEndSeen,
  BOUND_MS,
  COLD_PANE_GUARD_MS,
  conversation,
  gone,
  ofKind,
  type PaneRead,
  paneRead,
  QUIET_MS,
  readValue,
  runs,
  SHELL_DEADLINE_MS,
  STEER_TEXT,
  skip,
  stepOf,
  useWatchdogPane,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const { childOf, scratchDir, startPane } = useWatchdogPane();

const THIS_FILE = "packages/pi-legion/extensions/legion-stall-watchdog-steering-omp.test.ts";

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
