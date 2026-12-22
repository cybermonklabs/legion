import { expect, test } from "bun:test";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import {
  BOUND_MS,
  childOf,
  COLD_PANE_GUARD_MS,
  conversation,
  gone,
  ofKind,
  QUIET_MS,
  runs,
  SHELL_DEADLINE_MS,
  skip,
  startPane,
  STEER_TEXT,
  stepOf,
  useWatchdogCleanup,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const scratchDir = useWatchdogCleanup();

test.skipIf(skip)(
  "a steering delivery into the turn a wedged cell holds open takes nothing out of the watch's book, and the entry closes the run's calls at an end an extension could have told apart",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("steer-state");
    const pidFile = path.join(scratchDir("steer-pid"), "child.pid");
    const pane = await startPane({
      name: "stall-steer",
      stateDir: state,
      // The delivery lands as the wedging cell begins, which is where a message from this
      // worker's architect lands while its turn is parked in a call (steerExtension).
      steer: { text: STEER_TEXT, when: "legion-watch-steer-pid" },
      gate: pidFile,
      reply: warmedWedge(pidFile, { goOn: true }, "Noted."),
    });
    const child = await childOf(pane, pidFile);

    // The steer does not free the agent from the call: the host neither backgrounds the cell nor
    // ends the turn for it, so the call is still the turn's and still the watch's to judge. The
    // evidence is the proposition — a watch that had lost the call would write nothing at all,
    // and every delivery a worker gets would be a hole in this change.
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

    // Then the turn the abort ended settles, and the host has the steered message to go on with:
    // the run's own end says so — `isTerminal` false on the RPC frame — and the host starts
    // another turn for that message at once, which the worker answers.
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

    // **And the close at that end is a choice.** An extension is told which end it is: the host
    // answers `ctx.hasPendingMessages()` true at the non-terminal end and false at the terminal
    // one that follows, which is what this pane's own steering extension records. The stall
    // watch reads none of it and closes the run's calls at either end, because the host writes
    // every call's `tool_execution_end` before a run's `turn_end` and `agent_end` — so no call of
    // the run is open at that point — and because the turn after it is a turn of its own, which a
    // ladder judging the ended run's calls would abort (the stall watch's `agent_end` handler in
    // `legion.ts`, and the case in `legion.test.ts` that drives `willContinue`).
    const ends = await pane.until("the two run ends this session reported", async () => {
      const seen = await pane.agentEnds();
      return seen.length >= 2 ? seen : undefined;
    });
    expect(ends.map((end) => end.pendingMessages)).toEqual([true, false]);
    expect(pane.running()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a shell call the host backgrounds leaves the watch's book with the host's own end, past the moment its own deadline would have had it judged, while the process it started runs on",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("background-state");
    const pidFile = path.join(scratchDir("background-pid"), "child.pid");
    const pane = await startPane({
      name: "stall-background",
      stateDir: state,
      // Three things make this case able to fail, and each is here for that alone. **The
      // steer**, because a plain shell call is backgrounded on its own only after about a
      // minute, and the watch judges such a call by the deadline its arguments declare plus the
      // grace: a case long enough to hold the host's minute must declare a deadline longer than
      // itself, and then no sweep could judge the call whether the watch had closed it or not.
      // Steered, the host backgrounds it at once and the short deadline below falls inside the
      // case. **A raised bound**, so the only rule in play is that deadline and the cell below
      // is judged by nothing. **And a cell that never returns**, because no sweep judges
      // anything while the host reports the session idle (`src/stall-watchdog.ts`), which a
      // worker that has answered and stopped is: without it this case would be empty whatever
      // the watch held.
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

    // What the host does with a shell command that does not return: it backgrounds the command
    // and ends the call itself, with no error and the job still running (measurement 1 and
    // measurement 5 in `@legion/pi-shared/stall-watchdog`'s header).
    const end = await pane.until("the host's own end of the call", () =>
      pane.frames().find((frame) => frame.type === "tool_execution_end")
    );
    expect(end.isError).toBe(false);
    expect(end.result).toMatchObject({ details: { async: { state: "running" } } });
    // The command the call started is running at that end, which is the whole of what makes
    // the closed record worth a case; the host kills the job itself at the deadline below, so
    // this is read here rather than at the end of the case.
    expect(await runs(shell)).toBe(true);

    // So a backgrounded call is a closed call in this watch's book, and the process it started
    // lives on outside it. That is the right record and not a gap: the agent is no longer parked
    // in that call — the host freed its turn and handed it the job — and the ladder's steps would
    // end the processes of a call nobody is waiting on and abort a turn that is working. What the
    // agent does next is a call of its own with a clock of its own, and a session that then goes
    // quiet altogether is the daemon's backstop to end, not this watch's.
    //
    // The wait is what makes the emptiness mean something: the call declared its own deadline,
    // so a record still open would be overdue a grace later and written up by the next sweep
    // (`SWEEP_MS`). This waits past that moment and several sweeps beyond it, by `main`'s span:
    // the deadline and `QUIET_MS`, 9.5 s past the moment the record would come due. Driven:
    // with every close of the entry cut — `executionEnded`, `resultDelivered` and the `turnEnded`
    // of both `turn_end` and `agent_end` — this case is red, the sweep writing the evidence
    // and the ladder's steps for the backgrounded `bash` call. Cutting the two closing by id
    // alone leaves it green, and that is the system rather than the case: the host ends the
    // turn immediately after it backgrounds the call, so the turn's own close takes the record
    // either way. No live case can hold one of these four alone.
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
