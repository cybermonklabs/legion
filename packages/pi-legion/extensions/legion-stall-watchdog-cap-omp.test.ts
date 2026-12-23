import { expect, test } from "bun:test";
import { readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { STALL_EXIT_CAP } from "@legion/pi-shared/stall-watchdog";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import type { StallStoppedTranscript } from "../src/stall-evidence";
import {
  ARCHITECT_TOPIC,
  COLD_PANE_GUARD_MS,
  exitsFile,
  ISSUE,
  NO_ABORT_STEP_MS,
  ofKind,
  type PaneRead,
  paneRead,
  ROLE,
  readValue,
  skip,
  useWatchdogPane,
} from "../test/stall-watchdog-pane";

const { scratchDir, startWedgedExitPane } = useWatchdogPane();

const THIS_FILE = "packages/pi-legion/extensions/legion-stall-watchdog-cap-omp.test.ts";

interface CapReached {
  readonly stopped: StallStoppedTranscript;
  readonly told: Record<string, unknown>;
  readonly running: boolean;
  readonly count: PaneRead<string>;
}

async function observeCapReached(state: string, pidFile: string): Promise<CapReached> {
  const third = await startWedgedExitPane("stall-exit-3", state, pidFile);
  const stopped = await Promise.race([
    third.until("the ladder stopping short", async () =>
      ofKind(await third.records(), "stopped").at(0)
    ),
    third.exited.then((code) => {
      throw new Error(`a worker at the exit cap ended with status ${code}`);
    }),
  ]);
  const told = await third.until("the notice that the ladder stopped short", () =>
    third.publishes().find((publish) => String(publish.message).includes("cannot recover"))
  );
  await span(
    2 * NO_ABORT_STEP_MS,
    "an exit the ladder did not take writes no record and makes no request, so neither a read of the pane's state nor a later action's effect shows it was spared: two step gaps pass the moment the next step would have run"
  );
  const running = third.running();
  const count = await paneRead(() => readFile(exitsFile(state), "utf8"));
  return { stopped, told, running, count };
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a worker already at the stall exit cap stays alive and tells its owner",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("cap-state");
    await writeFile(
      exitsFile(state),
      JSON.stringify({
        exits: STALL_EXIT_CAP,
        who: `${ISSUE.toLowerCase()}-${ROLE}`,
        at: "2026-11-07T00:00:00Z",
      }),
      { mode: 0o600 }
    );
    const pidFile = path.join(scratchDir("cap-pid"), "child.pid");
    const { stopped, told, running, count } = await observeAction(
      {
        file: THIS_FILE,
        name: "a worker already at the stall exit cap stays alive and tells its owner",
      },
      () => observeCapReached(state, pidFile)
    );

    expect(stopped.reason).toContain(
      `this worker has already ended itself ${STALL_EXIT_CAP} times for a stuck call`
    );
    expect(stopped.reason).toContain(`cap of ${STALL_EXIT_CAP}`);
    expect(told.topic).toBe(ARCHITECT_TOPIC);
    expect(String(told.message)).toContain("it cannot recover from on its own");
    expect(String(told.message)).toContain(`cap of ${STALL_EXIT_CAP}`);
    expect(running).toBe(true);
    expect(JSON.parse(readValue(count))).toMatchObject({
      exits: STALL_EXIT_CAP,
    });
  },
  COLD_PANE_GUARD_MS
);
