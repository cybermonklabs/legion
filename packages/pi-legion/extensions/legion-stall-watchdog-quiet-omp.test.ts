import { expect, test } from "bun:test";
import { chmod, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import {
  childOf,
  COLD_PANE_GUARD_MS,
  conversation,
  exitsFile,
  NO_ABORT_STEP_MS,
  ofKind,
  QUIET_MS,
  runs,
  skip,
  startPane,
  useWatchdogCleanup,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const scratchDir = useWatchdogCleanup();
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
    expect(stopped.reason).toBe(
      "the stall exit count could not be read, so the process was not ended"
    );
    const told = await pane.until("the notice that the ladder stopped short", () =>
      pane.publishes().find((publish) => String(publish.message).includes("cannot recover"))
    );
    expect(String(told.message)).toContain("could not be read");
    // As above: the proposition is a process that is still there, for two of this pane's step
    // gaps.
    await span(
      2 * NO_ABORT_STEP_MS,
      "an exit the ladder did not take writes no record and makes no request, so neither a read of the pane's state nor a later action's effect shows it was spared: two step gaps pass the moment the next step would have run"
    );
    expect(pane.running()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a cell that finishes inside its bound is left alone: no record, no notice, no process ended, and its result comes back as usual",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("control-state");
    const pidFile = path.join(scratchDir("control-pid"), "child.pid");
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
    expect(conversation(after)).toContain("the control started");

    // Past the bound and two sweeps: the proposition is that the watch did nothing at all.
    await span(
      QUIET_MS,
      "a watch that judges nothing writes no record, sends no notice and ends no process, so neither a read of the pane's state nor a later action's effect shows it held: the span is the bound and two of the plugin's sweeps"
    );
    await pane.settled();
    expect(await pane.records()).toEqual([]);
    expect(await pane.restarts()).toEqual([]);
    expect(pane.publishes()).toEqual([]);
    // The child the cell left running is still running: the first step ends the processes of a
    // call that is overdue, and no call here was.
    expect(await runs(child)).toBe(true);
    expect(pane.running()).toBe(true);
    await expect(readFile(exitsFile(state), "utf8")).rejects.toThrow();
  },
  COLD_PANE_GUARD_MS
);
