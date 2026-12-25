import { expect, test } from "bun:test";
import { call } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import { SWEEP_MS, skip, useWatchdogPane } from "../test/stall-watchdog-pane";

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
      config: ["bash:", "  autoBackground:", "    enabled: false"],
      reply: (index) =>
        index === 1
          ? [call("bash", { command: "printf '%s%s' CALL_ RETURNED", timeout: 1 })]
          : [{ type: "text", text: "The control is done." }],
    });
    const end = await pane.until("the control call's normal tool result", () =>
      pane.frames().find((frame) => frame.type === "tool_execution_end")
    );
    expect(end.isError).toBe(false);
    expect(JSON.stringify(end.result)).toContain("CALL_RETURNED");
    await span(3 * SWEEP_MS, "pass the call's deadline, grace and the next sweep");
    await pane.settled();
    expect(await pane.records()).toEqual([]);
    expect(await pane.foregroundNotices()).toEqual([]);
    expect(pane.publishes()).toEqual([]);
    expect(pane.running()).toBe(true);
  },
  GUARD_MS
);
