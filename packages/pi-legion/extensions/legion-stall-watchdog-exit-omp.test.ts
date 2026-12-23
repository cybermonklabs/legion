import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { STALL_EXIT_CAP, STALL_EXIT_CODE } from "@legion/pi-shared/stall-watchdog";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import type { StallStepTranscript, StallWatchRecord } from "../src/stall-evidence";
import {
  COLD_PANE_GUARD_MS,
  exitsFile,
  ISSUE,
  type PaneRead,
  paneRead,
  ROLE,
  readValue,
  skip,
  stepOf,
  useWatchdogPane,
} from "../test/stall-watchdog-pane";

const { scratchDir, startWedgedExitPane } = useWatchdogPane();

const THIS_FILE = "packages/pi-legion/extensions/legion-stall-watchdog-exit-omp.test.ts";

interface WorkerExits {
  readonly firstExit: StallStepTranscript;
  readonly firstRecords: PaneRead<readonly StallWatchRecord[]>;
  readonly firstStatus: number;
  readonly firstCount: PaneRead<string>;
  readonly secondExit: StallStepTranscript;
  readonly secondStatus: number;
  readonly secondCount: PaneRead<string>;
}

async function observeWorkerExits(
  state: string,
  pidFiles: readonly [string, string]
): Promise<WorkerExits> {
  const [firstPid, secondPid] = pidFiles;

  const first = await startWedgedExitPane("stall-exit-1", state, firstPid);
  const firstExit = await first.until("the last step of the ladder", async () =>
    stepOf(await first.records(), "exit-process")
  );
  const firstRecords = await paneRead(() => first.records());
  const firstStatus = await first.exited;
  const firstCount = await paneRead(() => readFile(exitsFile(state), "utf8"));

  const second = await startWedgedExitPane("stall-exit-2", state, secondPid);
  const secondExit = await second.until("the last step of the second launch", async () =>
    stepOf(await second.records(), "exit-process")
  );
  const secondStatus = await second.exited;
  const secondCount = await paneRead(() => readFile(exitsFile(state), "utf8"));
  return {
    firstExit,
    firstRecords,
    firstStatus,
    firstCount,
    secondExit,
    secondStatus,
    secondCount,
  };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a worker whose abort fails exits and its replacement reads the count before exiting again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("exit-state");
    const pidFiles = [
      path.join(scratchDir("stall-exit-1-pid"), "child.pid"),
      path.join(scratchDir("stall-exit-2-pid"), "child.pid"),
    ] as const;
    const {
      firstExit,
      firstRecords,
      firstStatus,
      firstCount,
      secondExit,
      secondStatus,
      secondCount,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "a worker whose abort fails exits and its replacement reads the count before exiting again",
      },
      () => observeWorkerExits(state, pidFiles)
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
  },
  COLD_PANE_GUARD_MS
);
