import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import { conversation, runs, skip, useWatchdogPane } from "../test/stall-watchdog-pane";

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
      stepMs: 1_000,
      extensionSource: heldTool(pidFile, releaseFile),
      reply: (index) =>
        index === 1 ? [call(FOREGROUND_TOOL, {})] : [{ type: "text", text: "Ready." }],
    });
    const child = await childOf(pane, pidFile);
    expect(await runs(child)).toBe(true);
    const started = await pane.until("the unmanaged call's execution start", () =>
      pane
        .frames()
        .find(
          (frame) => frame.type === "tool_execution_start" && frame.toolName === FOREGROUND_TOOL
        )
    );
    expect(started.toolCallId).toEqual(expect.any(String));
    await span(7_000, "pass the former tool limit and recovery steps");
    expect(await runs(child)).toBe(true);
    expect(pane.running()).toBe(true);
    expect(pane.turns()).toHaveLength(1);
    expect(pane.frames().filter((frame) => frame.type === "tool_execution_end")).toEqual([]);

    await writeFile(releaseFile, "");
    const next = await pane.until(
      "the first response to the foreground result",
      () => pane.turns()[1]
    );
    expect(conversation(next)).toContain("Foreground tool returned 0");
    const end = await pane.until("the original foreground call to end after release", () =>
      pane
        .frames()
        .find(
          (frame) => frame.type === "tool_execution_end" && frame.toolCallId === started.toolCallId
        )
    );
    expect(end.isError).toBe(false);
    await pane.settled();
    expect(pane.running()).toBe(true);
    console.error(
      `Foreground call ${String(started.toolCallId)} and child ${child} survived the old ladder.`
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
      pane
        .frames()
        .find((frame) => frame.type === "tool_execution_start" && frame.toolName === "bash")
    );
    expect(started.toolCallId).toEqual(expect.any(String));
    const end = await pane.until("the native Bash timeout", () =>
      pane
        .frames()
        .find(
          (frame) => frame.type === "tool_execution_end" && frame.toolCallId === started.toolCallId
        )
    );
    await pane.until("the native timeout to end the child", async () =>
      (await runs(child)) ? undefined : true
    );
    await pane.settled();
    expect(pane.running()).toBe(true);
    console.error(`The native Bash call ended on its own timeout: ${JSON.stringify(end.result)}`);
  },
  GUARD_MS
);
