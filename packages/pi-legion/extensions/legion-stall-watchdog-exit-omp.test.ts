import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { STALL_EXIT_CAP, STALL_EXIT_CODE } from "@legion/pi-shared/stall-watchdog";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  COLD_PANE_GUARD_MS,
  exitsFile,
  ISSUE,
  ROLE,
  skip,
  startWedgedExitPane,
  stepOf,
  useWatchdogCleanup,
} from "../test/stall-watchdog-pane";

const scratchDir = useWatchdogCleanup();

test.skipIf(skip)(
  "a worker whose abort fails exits and its replacement reads the count before exiting again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("exit-state");
    const launch = (name: string) =>
      startWedgedExitPane(name, state, path.join(scratchDir(`${name}-pid`), "child.pid"));

    // The first launch: the abort fails for the host's own reason, so the ladder takes its last
    // step and this worker ends itself with the status the daemon reads as a death.
    const first = await launch("stall-exit-1");
    const firstExit = await first.until("the last step of the ladder", async () =>
      stepOf(await first.records(), "exit-process")
    );
    expect(stepOf(await first.records(), "abort-turn")?.outcome).toContain(
      "the host's abort() failed: this host has no ctx.abort()"
    );
    expect(firstExit.outcome).toBe(`ending this process, stall exit 1 of ${STALL_EXIT_CAP}`);
    expect(await first.exited).toBe(STALL_EXIT_CODE);
    expect(JSON.parse(await readFile(exitsFile(state), "utf8"))).toMatchObject({
      exits: 1,
      who: `${ISSUE.toLowerCase()}-${ROLE}`,
    });

    // The daemon relaunches the claim in the same pod, so the next worker reads that count back
    // and spends the last exit the cap allows.
    const second = await launch("stall-exit-2");
    const secondExit = await second.until("the last step of the second launch", async () =>
      stepOf(await second.records(), "exit-process")
    );
    expect(secondExit.outcome).toBe(
      `ending this process, stall exit ${STALL_EXIT_CAP} of ${STALL_EXIT_CAP}`
    );
    expect(await second.exited).toBe(STALL_EXIT_CODE);
    expect(JSON.parse(await readFile(exitsFile(state), "utf8"))).toMatchObject({
      exits: STALL_EXIT_CAP,
    });
  },
  COLD_PANE_GUARD_MS
);
