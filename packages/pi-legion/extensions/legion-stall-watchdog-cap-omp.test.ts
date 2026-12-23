import { expect, test } from "bun:test";
import { readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { STALL_EXIT_CAP } from "@legion/pi-shared/stall-watchdog";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import {
  ARCHITECT_TOPIC,
  COLD_PANE_GUARD_MS,
  exitsFile,
  ISSUE,
  NO_ABORT_STEP_MS,
  ofKind,
  ROLE,
  skip,
  startWedgedExitPane,
  useWatchdogCleanup,
} from "../test/stall-watchdog-pane";

const scratchDir = useWatchdogCleanup();

test.skipIf(skip)(
  "a worker already at the stall exit cap stays alive and tells its owner",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("cap-state");
    // The restart test exercises the writer and verifies this persisted count. Starting here
    // tests the real reader and the cap without waiting for two more crashed workers.
    await writeFile(
      exitsFile(state),
      JSON.stringify({
        exits: STALL_EXIT_CAP,
        who: `${ISSUE.toLowerCase()}-${ROLE}`,
        at: "2026-11-07T00:00:00Z",
      }),
      { mode: 0o600 }
    );
    const third = await startWedgedExitPane(
      "stall-exit-3",
      state,
      path.join(scratchDir("cap-pid"), "child.pid")
    );
    const stopped = await Promise.race([
      third.until("the ladder stopping short", async () =>
        ofKind(await third.records(), "stopped").at(0)
      ),
      third.exited.then((code) => {
        throw new Error(`a worker at the exit cap ended with status ${code}`);
      }),
    ]);
    expect(stopped.reason).toContain(
      `this worker has already ended itself ${STALL_EXIT_CAP} times for a stuck call`
    );
    expect(stopped.reason).toContain(`cap of ${STALL_EXIT_CAP}`);
    const told = await third.until("the notice that the ladder stopped short", () =>
      third.publishes().find((publish) => String(publish.message).includes("cannot recover"))
    );
    expect(told.topic).toBe(ARCHITECT_TOPIC);
    expect(String(told.message)).toContain("it cannot recover from on its own");
    expect(String(told.message)).toContain(`cap of ${STALL_EXIT_CAP}`);
    await span(
      2 * NO_ABORT_STEP_MS,
      "an exit the ladder did not take writes no record and makes no request, so neither a read of the pane's state nor a later action's effect shows it was spared: two step gaps pass the moment the next step would have run"
    );
    expect(third.running()).toBe(true);
    expect(JSON.parse(await readFile(exitsFile(state), "utf8"))).toMatchObject({
      exits: STALL_EXIT_CAP,
    });
  },
  COLD_PANE_GUARD_MS
);
