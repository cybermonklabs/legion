import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import {
  ARCHITECT_TOPIC,
  conversation,
  runs,
  STEP_MS,
  SWEEP_MS,
  skip,
  useWatchdogPane,
} from "../test/stall-watchdog-pane";

const { childOf, scratchDir, startPane } = useWatchdogPane();
const GUARD_MS = 55_000;
const FOREGROUND_TOOL = "hold_foreground";

function heldTool(pidFile: string, releaseFile: string): string {
  return `import {writeFileSync} from "node:fs";
export default function (pi) {
  pi.registerTool({
    name: ${JSON.stringify(FOREGROUND_TOOL)}, label: "Held call", description: "Waits for a gate",
    parameters: { type: "object", properties: {} },
    execute: async () => {
      const child = Bun.spawn(["/bin/sh", "-c", 'while [ ! -e "$1" ]; do sleep 0.05; done',
        "release", ${JSON.stringify(releaseFile)}]);
      writeFileSync(${JSON.stringify(pidFile)}, String(child.pid));
      const code = await child.exited;
      return { content: [{ type: "text", text: "Foreground tool returned " + code }], details: {} };
    },
  });
}`;
}

test.skipIf(skip)(
  "an unmanaged worker call and its child survive past the former kill, abort and exit times",
  async () => {
    useRowGuard(GUARD_MS);
    const state = scratchDir("foreground-state");
    const pidFile = path.join(state, "child.pid");
    const releaseFile = path.join(state, "release");
    const pane = await startPane({
      name: "stall-foreground",
      stateDir: state,
      boundMs: 1_500,
      extensionSource: heldTool(pidFile, releaseFile),
      reply: (index) =>
        index === 1 ? [call(FOREGROUND_TOOL, {})] : [{ type: "text", text: "Ready." }],
    });
    const child = await childOf(pane, pidFile);
    expect(await runs(child)).toBe(true);
    const started = await pane.until("the unmanaged call's execution start", () =>
      pane
        .frames()
        .find((frame) => frame.type === "tool_execution_start" && frame.toolName === FOREGROUND_TOOL)
    );
    expect(started.toolCallId).toEqual(expect.any(String));
    const evidence = await pane.until("the held call's stall evidence", async () =>
      (await pane.records()).find((record) => record.tool === FOREGROUND_TOOL)
    );
    expect(evidence).toMatchObject({
      tool: FOREGROUND_TOOL,
      toolCallId: started.toolCallId,
      rule: { kind: "bound", boundMs: 1_500 },
    });
    if (!evidence.tree.read) throw new Error(evidence.tree.reason);
    expect(evidence.tree.processes.some(({ pid }) => pid === child)).toBe(true);
    const owner = await pane.until("the worker's architect notice", () => pane.publishes().at(0));
    expect(owner.topic).toBe(ARCHITECT_TOPIC);
    expect(owner.payload).toEqual(expect.any(String));
    expect(JSON.parse(String(owner.payload))).toEqual(evidence);

    await span(2 * STEP_MS + 2 * SWEEP_MS, "pass the former abort and process-exit times");
    expect(await runs(child)).toBe(true);
    expect(pane.running()).toBe(true);
    expect(pane.turns()).toHaveLength(1);
    expect(pane.frames().filter((frame) => frame.type === "tool_execution_end")).toEqual([]);
    expect(await pane.records()).toEqual([evidence]);
    expect(pane.publishes()).toEqual([owner]);

    await writeFile(releaseFile, "");
    const next = await pane.until(
      "the first response to the foreground result",
      () => pane.turns()[1]
    );
    expect(conversation(next)).toContain("Foreground tool returned 0");
    const notice = await pane.until("the worker's queued foreground notice", async () =>
      (await pane.foregroundNotices()).at(0)
    );
    expect(notice).toMatchObject({
      customType: "legion-stall-foreground",
      content: expect.stringContaining(evidence.toolCallId),
    });
    await pane.settled();
    expect(await pane.foregroundNotices()).toEqual([notice]);
    expect(pane.running()).toBe(true);
    console.error(
      `Foreground call ${evidence.toolCallId} and child ${child} survived the old ladder.`
    );
  },
  GUARD_MS
);

test.skipIf(skip)(
  "a worker's Bash timeout still ends only its own command",
  async () => {
    useRowGuard(GUARD_MS);
    const state = scratchDir("timeout-state");
    const pidFile = path.join(state, "native-child.pid");
    const pane = await startPane({
      name: "native-shell-timeout",
      stateDir: state,
      config: ["bash:", "  autoBackground:", "    enabled: false"],
      reply: (index) =>
        index === 1
          ? [
              call("bash", {
                command: `/bin/sh -c 'echo $$ > "$1"; exec /bin/sleep 120' timeout-fixture ${JSON.stringify(pidFile)}`,
                timeout: 3,
              }),
            ]
          : [{ type: "text", text: "Ready." }],
    });
    const child = await childOf(pane, pidFile);
    expect(await runs(child)).toBe(true);
    const started = await pane.until("the shell call's execution start", () =>
      pane.frames().find((frame) => frame.type === "tool_execution_start" && frame.toolName === "bash")
    );
    expect(started.toolCallId).toEqual(expect.any(String));
    const end = await pane.until("the native Bash timeout", () =>
      pane.frames().find(
        (frame) => frame.type === "tool_execution_end" && frame.toolCallId === started.toolCallId
      )
    );
    await pane.until("the native timeout to end the child", async () =>
      (await runs(child)) ? undefined : true
    );
    await pane.settled();
    expect(await pane.records()).toEqual([]);
    expect(await pane.foregroundNotices()).toEqual([]);
    expect(pane.running()).toBe(true);
    console.error(`The native Bash call ended on its own timeout: ${JSON.stringify(end.result)}`);
  },
  GUARD_MS
);
