import { expect, test } from "bun:test";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import {
  BOUND_MS,
  COLD_PANE_GUARD_MS,
  conversation,
  gone,
  ofKind,
  QUIET_MS,
  runs,
  SHELL_DEADLINE_MS,
  STEER_TEXT,
  skip,
  stepOf,
  useWatchdogPane,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const { childOf, scratchDir, startPane } = useWatchdogPane();

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a steering delivery into the turn a wedged cell holds open takes nothing out of the watch's book, and the entry closes the run's calls at an end an extension could have told apart",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("steer-state");
    const pidFile = path.join(scratchDir("steer-pid"), "child.pid");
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
    expect(evidence.tool).toBe("eval");
    expect(evidence.rule).toEqual({ kind: "bound", boundMs: BOUND_MS });
    const ended = await pane.until("the first step of the ladder", async () =>
      stepOf(await pane.records(), "end-processes")
    );
    expect(ended.toolCallId).toBe(evidence.toolCallId);
    await gone(pane, child);

    const steered = await pane.until("the turn the steering delivery started", () =>
      pane.turns().find((turn) => conversation(turn).includes(STEER_TEXT))
    );
    expect(conversation(steered)).toContain(STEER_TEXT);
    expect(
      pane
        .frames()
        .filter((frame) => frame.type === "agent_end")
        .map((frame) => frame.isTerminal)
    ).toContain(false);

    const ends = await pane.until("the two run ends this session reported", async () => {
      const seen = await pane.agentEnds();
      return seen.length >= 2 ? seen : undefined;
    });
    expect(ends.map((end) => end.pendingMessages)).toEqual([true, false]);
    expect(pane.running()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a shell call the host backgrounds leaves the watch's book with the host's own end, past the moment its own deadline would have had it judged, while the process it started runs on",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("background-state");
    const pidFile = path.join(scratchDir("background-pid"), "child.pid");
    const hold = path.join(path.dirname(pidFile), "hold");
    const made = Bun.spawnSync(["mkfifo", hold]);
    if (made.exitCode !== 0) throw new Error(`mkfifo ${hold}: ${made.stderr.toString()}`);
    const pane = await startPane({
      name: "stall-background",
      stateDir: state,
      steer: { text: STEER_TEXT, when: "legion-watch-background-pid" },
      boundMs: 600_000,
      reply: (index) =>
        index === 1
          ? [
              call("bash", {
                command: `echo $$ > ${JSON.stringify(pidFile)}; IFS= read -r _ <> ${JSON.stringify(hold)}`,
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
    expect(end.isError).toBe(false);
    expect(end.result).toMatchObject({ details: { async: { state: "running" } } });
    expect(await runs(shell)).toBe(true);

    await span(
      SHELL_DEADLINE_MS + QUIET_MS,
      "a closed record is judged by no sweep and so writes nothing, which neither a read of the pane's state nor a later action's effect can show: the span is the call's own deadline, the grace and several sweeps"
    );
    await pane.settled();
    expect(await pane.records()).toEqual([]);
    expect(pane.publishes()).toEqual([]);
    expect(pane.running()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);
