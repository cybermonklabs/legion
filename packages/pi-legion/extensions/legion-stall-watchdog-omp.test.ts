import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { call, newestMessage } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  ARCHITECT_TOPIC,
  BOUND_MS,
  COLD_PANE_GUARD_MS,
  conversation,
  exitsFile,
  gone,
  ISSUE,
  kernelOf,
  ofKind,
  ROLE,
  runs,
  STEP_MS,
  skip,
  stepOf,
  useWatchdogPane,
  WARM_CELL,
  warmedWedge,
} from "../test/stall-watchdog-pane";

const { childOf, scratchDir, startPane } = useWatchdogPane();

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
