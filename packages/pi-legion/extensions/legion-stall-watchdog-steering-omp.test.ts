import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
import {
  conversation,
  runs,
  STEER_TEXT,
  SWEEP_MS,
  skip,
  useWatchdogPane,
} from "../test/stall-watchdog-pane";

const { childOf, scratchDir, startPane } = useWatchdogPane();
const GUARD_MS = 55_000;
const nativePromotion = process.env.LEGION_TEST_EXPECT_TOOL_PROMOTION === "1";

test.skipIf(skip)(
  "a worker's backgrounded shell returns one foreground job result and later completes",
  async () => {
    useRowGuard(GUARD_MS);
    const state = scratchDir("legion-watch-background");
    const pidFile = path.join(state, "child.pid");
    const release = path.join(state, "release");
    const pane = await startPane({
      name: "stall-background",
      stateDir: state,
      ...(nativePromotion ? {} : { steer: { text: STEER_TEXT, when: "legion-watch-background" } }),
      boundMs: 1_500,
      config: [
        "bash:",
        "  autoBackground:",
        "    enabled: true",
        `    thresholdMs: ${nativePromotion ? 60_000 : 300}`,
      ],
      reply: (index) =>
        index === 1
          ? [
              call("bash", {
                command: `echo $$ > ${JSON.stringify(pidFile)}; while [ ! -f ${JSON.stringify(release)} ]; do sleep 0.05; done; printf '%s%s' BACKGROUND_ COMPLETED`,
                timeout: 0,
              }),
            ]
          : [{ type: "text", text: "Ready." }],
    });
    const child = await childOf(pane, pidFile);
    const start = await pane.until("the original shell call to start", () =>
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
    const end = await pane.until(
      "the host to return the job ID before the shell finishes",
      async () => {
        if (
          nativePromotion &&
          (await pane.records()).some((record) => record.toolCallId === start.toolCallId)
        ) {
          throw new Error(
            `Oh My Pi left ${String(start.toolCallId)} in the foreground at the worker's bound`
          );
        }
        return foregroundEnds()[0];
      }
    );
    expect(end.isError).toBe(false);
    expect(end.result).toMatchObject({ details: { async: { state: "running", type: "bash" } } });
    const result = end.result as { details: { async: { jobId: string } }; content: unknown };
    const { jobId } = result.details.async;
    expect(jobId).toMatch(/\S/);
    expect(JSON.stringify(result.content)).toContain(jobId);
    expect(await runs(child)).toBe(true);
    if (!nativePromotion) {
      await pane.until("the steering message to reach the model", () =>
        pane.turns().find((turn) => conversation(turn).includes(STEER_TEXT))
      );
    }
    await span(3 * SWEEP_MS, "the foreground call would have passed its bound if still open");
    expect(foregroundEnds()).toEqual([end]);
    expect(await pane.records()).toEqual([]);
    expect(await pane.foregroundNotices()).toEqual([]);
    expect(await runs(child)).toBe(true);

    await writeFile(release, "");
    await pane.until("the native job's completion notice to reach the model", () =>
      pane.turns().find((turn) => {
        const messages = conversation(turn);
        return messages.includes("BACKGROUND_COMPLETED") && messages.includes(jobId);
      })
    );
    await pane.settled();
    expect(foregroundEnds()).toEqual([end]);
    expect(pane.running()).toBe(true);
    console.error(
      `Shell call ${String(start.toolCallId)} returned ${jobId} as its one foreground result. The job later delivered BACKGROUND_COMPLETED.`
    );
  },
  GUARD_MS
);
