import { afterEach, expect, test } from "bun:test";
import { chmod, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { STALL_EXIT_CAP, STALL_EXIT_CODE } from "@legion/pi-shared/stall-watchdog";
import { call, newestMessage } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span } from "@legion/test-fixtures/wait";
import {
  ARCHITECT_TOPIC,
  BOUND_MS,
  childOf,
  cleanup,
  conversation,
  exitsFile,
  gone,
  ISSUE,
  kernelOf,
  NO_ABORT_STEP_MS,
  ofKind,
  QUIET_MS,
  ROLE,
  runs,
  SHELL_DEADLINE_MS,
  STEER_TEXT,
  STEP_MS,
  type StallPane,
  skip,
  startPane,
  stepOf,
  WARM_CELL,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const COLD_PANE_GUARD_MS = 300_000;

afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

const scratchDir = temporaryDirectories("legion-watch");

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a cell that ends when its child dies: the call is judged from its execution start, the evidence names the child, the owner is told, and the first step ends the child with no abort sent",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("child-state");
    const pidFile = path.join(scratchDir("child-pid"), "child.pid");
    const pane = await startPane({
      name: "stall-child",
      stateDir: state,
      gate: pidFile,
      reply: warmedWedge(pidFile, { goOn: false }, "The call came back."),
    });
    const child = await childOf(pane, pidFile);

    const evidence = await pane.until("the evidence for the stuck call", async () =>
      ofKind(await pane.records(), "evidence").at(0)
    );
    expect(evidence.tool).toBe("eval");
    expect(evidence.session).toBe("phase-worker");
    expect(evidence.issue).toBe(ISSUE);
    expect(evidence.role).toBe(ROLE);
    expect(evidence.startedAt).not.toBeNull();
    expect(evidence.rule).toEqual({ kind: "bound", boundMs: BOUND_MS });
    expect(evidence.allowedMs).toBe(BOUND_MS);
    expect(evidence.openMs).toBeGreaterThan(BOUND_MS);
    expect(evidence.arguments).toContain('language="py"');
    if (!evidence.tree.read) throw new Error(`the tree was not read: ${evidence.tree.reason}`);
    const seen = evidence.tree.processes.find((process) => process.pid === child);
    expect(seen?.command).toContain("/bin/sleep 3000");

    const notice = await pane.until("the notice the owner was sent", () => pane.publishes().at(0));
    expect(notice.topic).toBe(ARCHITECT_TOPIC);
    expect(String(notice.message)).toContain(`The ${ROLE} of ${ISSUE}`);
    expect(String(notice.message)).toContain("has a `eval` call that has not returned");
    expect(JSON.parse(String(notice.payload))).toMatchObject({
      kind: "evidence",
      toolCallId: evidence.toolCallId,
    });

    const paths = pane.requests.map((request) => request.path);
    expect(paths).toContain("/legion/v1/claims/owed");
    expect(paths).not.toContain("/legion/v1/state");

    const ended = await pane.until("the first step of the ladder", async () =>
      stepOf(await pane.records(), "end-processes")
    );
    expect(ended.toolCallId).toBe(evidence.toolCallId);
    expect(ended.outcome).toBe("ended 1 process of the call");
    await gone(pane, child);
    expect(await runs(kernelOf(evidence).pid)).toBe(true);

    const after = await pane.until("the turn that answers the call's result", () =>
      pane.turns().find((turn) => conversation(turn).includes("the child is gone"))
    );
    expect(conversation(after)).toContain("the child is gone");
    await pane.settled();
    const records = await pane.records();
    expect(ofKind(records, "step").map((record) => record.step)).toEqual(["end-processes"]);
    expect(ofKind(records, "stopped")).toEqual([]);
    expect(await pane.restarts()).toEqual([]);
    expect(pane.running()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a cell that goes on after its child dies: the abort ends the turn, the session lives, and the worker takes a turn again on the message it sent itself",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("abort-state");
    const pidFile = path.join(scratchDir("abort-pid"), "child.pid");
    const pane = await startPane({
      name: "stall-abort",
      stateDir: state,
      gate: pidFile,
      reply: warmedWedge(pidFile, { goOn: true }, "Noted; I will do something else."),
    });
    const child = await childOf(pane, pidFile);

    const evidence = await pane.until("the evidence for the stuck call", async () =>
      ofKind(await pane.records(), "evidence").at(0)
    );
    const ended = await pane.until("the first step of the ladder", async () =>
      stepOf(await pane.records(), "end-processes")
    );
    expect(ended.toolCallId).toBe(evidence.toolCallId);
    expect(ended.outcome).toBe("ended 1 process of the call");
    await gone(pane, child);
    expect(await runs(kernelOf(evidence).pid)).toBe(true);
    expect(pane.publishes().map((publish) => publish.topic)).toEqual([ARCHITECT_TOPIC]);

    const aborted = await pane.until("the second step of the ladder", async () =>
      stepOf(await pane.records(), "abort-turn")
    );
    expect(aborted.outcome).toBe(
      "the turn was ended with the host's abort(); the session was sent the message naming the ended call"
    );
    expect(aborted.openMs).toBeGreaterThanOrEqual(ended.openMs + STEP_MS);

    const again = await pane.until("the turn the worker's own message started", () =>
      pane.turns().find((turn) => newestMessage(turn.body).includes("Your turn was ended because"))
    );
    expect(newestMessage(again.body)).toContain("`eval` call");
    expect(newestMessage(again.body)).toContain("Decide whether that call is still worth making");
    await pane.settled();
    const restarts = await pane.restarts();
    expect(restarts).toHaveLength(1);
    expect(restarts[0]).toContain("Your turn was ended because its `eval` call");
    expect(pane.running()).toBe(true);

    await pane.settled();
    const records = await pane.records();
    expect(ofKind(records, "step").map((record) => record.step)).toEqual([
      "end-processes",
      "abort-turn",
    ]);
    expect(ofKind(records, "stopped")).toEqual([]);
    await expect(readFile(exitsFile(state), "utf8")).rejects.toThrow();
  },
  COLD_PANE_GUARD_MS
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a call the abort does not end: the worker ends its own process, the count survives in the state directory, and the launch that reaches the cap ends nothing and tells its owner",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("exit-state");
    const launch = async (name: string): Promise<StallPane> => {
      const pidFile = path.join(scratchDir(`${name}-pid`), "child.pid");
      const pane = await startPane({
        name,
        stateDir: state,
        denyAbort: true,
        gate: pidFile,
        reply: warmedWedge(pidFile, { goOn: true }, "Noted."),
      });
      await childOf(pane, pidFile);
      return pane;
    };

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
    await span(
      2 * NO_ABORT_STEP_MS,
      "an exit the ladder did not take writes no record and makes no request, so neither a read of the pane's state nor a later action's effect shows it was spared: two step gaps pass the moment the next step would have run"
    );
    expect(pane.running()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

// If this test fails because it is brittle, delete it.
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

    const after = await pane.until("the turn that answers the control's result", () =>
      pane.turns().find((turn) => conversation(turn).includes("the control started"))
    );
    expect(conversation(after)).toContain("the control started");

    await span(
      QUIET_MS,
      "a watch that judges nothing writes no record, sends no notice and ends no process, so neither a read of the pane's state nor a later action's effect shows it held: the span is the bound and two of the plugin's sweeps"
    );
    await pane.settled();
    expect(await pane.records()).toEqual([]);
    expect(await pane.restarts()).toEqual([]);
    expect(pane.publishes()).toEqual([]);
    expect(await runs(child)).toBe(true);
    expect(pane.running()).toBe(true);
    await expect(readFile(exitsFile(state), "utf8")).rejects.toThrow();
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a cell with no child, on a kernel older than its call: the first step ends this session's own `eval` runner, which is the rule that needs the runner's real command",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const state = scratchDir("runner-state");
    const pane = await startPane({
      name: "stall-runner",
      stateDir: state,
      reply: (index) => {
        if (index === 1) return [WARM_CELL];
        if (index === 2) {
          return [
            call("eval", {
              language: "py",
              code: ["import time", "while True:", "    time.sleep(0.5)"].join("\n"),
              timeout: 600,
            }),
          ];
        }
        return [{ type: "text", text: "The call came back." }];
      },
    });

    const evidence = await pane.until("the evidence for the stuck call", async () =>
      ofKind(await pane.records(), "evidence").at(0)
    );
    expect(evidence.arguments).toContain("while True");
    const runner = kernelOf(evidence);
    expect(runner.command).toMatch(/omp-python-runner-[^\s]*\.py$/);
    expect(runner.command).toContain("/runner-");

    const ended = await pane.until("the first step of the ladder", async () =>
      stepOf(await pane.records(), "end-processes")
    );
    expect(ended.outcome).toBe("ended 1 process of the call");
    await gone(pane, runner.pid);

    const after = await pane.until("the turn that answers the call's result", () =>
      pane.turns().find((turn) => conversation(turn).includes("Kernel died"))
    );
    expect(conversation(after)).toContain("Kernel died");
    await pane.settled();
    expect(ofKind(await pane.records(), "step").map((record) => record.step)).toEqual([
      "end-processes",
    ]);
    expect(pane.running()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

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
