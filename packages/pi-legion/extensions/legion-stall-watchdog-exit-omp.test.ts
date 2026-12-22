import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { STALL_EXIT_CAP, STALL_EXIT_CODE } from "@legion/pi-shared/stall-watchdog";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import {
  ARCHITECT_TOPIC,
  childOf,
  COLD_PANE_GUARD_MS,
  exitsFile,
  ISSUE,
  NO_ABORT_STEP_MS,
  ofKind,
  ROLE,
  type StallPane,
  skip,
  startPane,
  stepOf,
  useWatchdogCleanup,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const scratchDir = useWatchdogCleanup();

test.skipIf(skip)(
  "a call the abort does not end: the worker ends its own process, the count survives in the state directory, and the launch that reaches the cap ends nothing and tells its owner",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("exit-state");
    /** One launch of the same claim on that state directory, whose host has no `abort()` and so
     * steps on that host's own gap (`NO_ABORT_STEP_MS`). */
    const launch = async (name: string): Promise<StallPane> => {
      const pidFile = path.join(scratchDir(`${name}-pid`), "child.pid");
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

    // The launch after that is at the cap: it ends nothing, writes why, and hands its owner a
    // session that is stuck rather than a claim the daemon would fail.
    const third = await launch("stall-exit-3");
    const stopped = await third.until("the ladder stopping short", async () =>
      ofKind(await third.records(), "stopped").at(0)
    );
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
    // The process is what the cap protects, and an exit the ladder did not take emits no signal:
    // no record, no request, and the stopped ladder's later sweeps write nothing either. The span
    // is two of this pane's own step gaps.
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
