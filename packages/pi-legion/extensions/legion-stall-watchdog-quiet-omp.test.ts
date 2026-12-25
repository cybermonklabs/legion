import { expect, test } from "bun:test";
import { chmod, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { call, type Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import type { StallStoppedTranscript, StallWatchRecord } from "../src/stall-evidence";
import {
  asPromise,
  COLD_PANE_GUARD_MS,
  conversation,
  exitsFile,
  NO_ABORT_STEP_MS,
  ofKind,
  type PaneRead,
  paneRead,
  QUIET_MS,
  readValue,
  runs,
  skip,
  useWatchdogPane,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const { childOf, scratchDir, startPane } = useWatchdogPane();

const THIS_FILE = "packages/pi-legion/extensions/legion-stall-watchdog-quiet-omp.test.ts";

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
