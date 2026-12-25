import { expect, test } from "bun:test";
import { call } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { conversation, skip, useWatchdogPane } from "../test/stall-watchdog-pane";

const { scratchDir, startPane } = useWatchdogPane();
const GUARD_MS = 55_000;

test.skipIf(skip)(
  "a worker call that returns within its deadline produces only its normal result",
  async () => {
    useRowGuard(GUARD_MS);
    const pane = await startPane({
      name: "stall-control",
      stateDir: scratchDir("control-state"),
      boundMs: 1_500,
      config: ["bash:", "  autoBackground:", "    enabled: true", "    thresholdMs: 3000"],
      // Leave room for the native foreground wait and its one-second deadline buffer.
      reply: (index) =>
        index === 1
          ? [call("bash", { command: "printf '%s%s' CALL_ RETURNED", timeout: 10 })]
          : [{ type: "text", text: "The control is done." }],
    });
    const end = await pane.until("the control call's normal tool result", () =>
      pane.frames().find((frame) => frame.type === "tool_execution_end")
    );
    expect(end.isError).toBe(false);
    expect(JSON.stringify(end.result)).toContain("CALL_RETURNED");
    const next = await pane.until(
      "the model to receive the ordinary shell result",
      () => pane.turns()[1]
    );
    expect(conversation(next)).toContain("CALL_RETURNED");
    await pane.settled();
    expect(pane.frames().filter((frame) => frame.type === "tool_execution_end")).toEqual([end]);
    expect(await pane.entries("async-result")).toEqual([]);
    expect(pane.publishes()).toEqual([]);
    expect(pane.running()).toBe(true);
  },
  GUARD_MS
);
