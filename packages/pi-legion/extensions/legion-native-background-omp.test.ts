import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import { conversation, runs, skip, useWatchdogPane } from "../test/stall-watchdog-pane";

const { childOf, scratchDir, startPane } = useWatchdogPane();
const GUARD_MS = 55_000;
const NATIVE_THRESHOLD_MS = 12_000;

const holdShell = `printf '%s' "$$" > "$1"
while [ ! -f "$2" ]; do sleep 0.05; done
printf '%s%s:%s\\n' BACKGROUND_ COMPLETED "$$"`;

test.skipIf(skip)(
  "a worker's held shell backgrounds on the native timer and completes the same job",
  async () => {
    useRowGuard(GUARD_MS);
    const state = scratchDir("native-background");
    const pidFile = path.join(state, "child.pid");
    const release = path.join(state, "release");
    const command = `/bin/sh -c ${shellQuote(holdShell)} held-shell ${shellQuote(pidFile)} ${shellQuote(release)}`;
    const pane = await startPane({
      name: "native-background",
      stateDir: state,
      boundMs: 1_500,
      stepMs: 1_000,
      config: [
        "bash:",
        "  autoBackground:",
        "    enabled: true",
        `    thresholdMs: ${NATIVE_THRESHOLD_MS}`,
      ],
      reply: (index) =>
        index === 1 ? [call("bash", { command, timeout: 0 })] : [{ type: "text", text: "Ready." }],
    });
    const worker = pane.pid;
    const child = await childOf(pane, pidFile);
    expect(await runs(worker)).toBe(true);
    expect(await runs(child)).toBe(true);
    const start = await pane.until("the held shell's original foreground call", () =>
      pane
        .frames()
        .find((frame) => frame.type === "tool_execution_start" && frame.toolName === "bash")
    );
    const foregroundEnds = () =>
      pane
        .frames()
        .filter(
          (frame) => frame.type === "tool_execution_end" && frame.toolCallId === start.toolCallId
        );

    await span(7_000, "pass the former tool limit and recovery steps before the native timer");
    expect(await runs(worker)).toBe(true);
    expect(await runs(child)).toBe(true);
    expect(foregroundEnds()).toEqual([]);

    const end = await pane.until(
      "the native timer to return the background job ID",
      () => foregroundEnds()[0]
    );
    expect(end.isError).toBe(false);
    expect(end.result).toMatchObject({ details: { async: { state: "running", type: "bash" } } });
    const result = end.result as { details: { async: { jobId: string } }; content: unknown };
    const { jobId } = result.details.async;
    expect(jobId).toMatch(/\S/);
    expect(JSON.stringify(result.content)).toContain(jobId);
    expect(await runs(worker)).toBe(true);
    expect(await runs(child)).toBe(true);

    const output = `BACKGROUND_COMPLETED:${child}`;
    await writeFile(release, "");
    const completion = await pane.until(
      "the original shell's output in the native job notice",
      async () =>
        (await pane.entries("async-result")).find((entry) =>
          JSON.stringify(entry.content)?.includes(output)
        )
    );
    expect(completion.details).toMatchObject({
      jobs: [{ jobId, type: "bash", status: "completed" }],
    });
    await pane.until("the native completion notice to reach the worker", () =>
      pane.turns().find((turn) => conversation(turn).includes(output))
    );
    expect(foregroundEnds()).toEqual([end]);
    expect(await runs(worker)).toBe(true);
  },
  GUARD_MS
);
