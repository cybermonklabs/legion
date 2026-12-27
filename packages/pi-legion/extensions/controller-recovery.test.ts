import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { stallSweepMs } from "@legion/pi-shared/stall-limits";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { STALL_RESTART_MESSAGE } from "../src/stall-abort";
import { STALL_WATCH_ENTRY } from "../src/stall-evidence";
import {
  COLD_PANE_GUARD_MS,
  conversation,
  createControllerFixture,
  newHold,
} from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup, startDaemonController } = createControllerFixture();
afterEach(async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
}, COLD_PANE_GUARD_MS);

const CALL_BOUND_MS = 500;
const RECOVERY_GUARD_MS = 40_000;
const STUCK_CALL_BOUND_MS = 60_000;
const STEP_MS = 1_000;
const STUCK_TOOL = "recovery_stuck_tool";
const testDirectory = temporaryDirectories("controller-recovery");

const stalledAbortExtension = `
export default function (pi) {
  const now = Date.now;
  let offset = 0;
  Date.now = () => now() + offset;
  const tool = Promise.withResolvers();
  pi.registerTool({
    name: ${JSON.stringify(STUCK_TOOL)}, label: "Stuck tool", description: "Does not settle on cancellation",
    parameters: { type: "object", properties: {} },
    execute: () => tool.promise,
  });
  pi.on("tool_execution_start", (event) => {
    if (event.toolName === ${JSON.stringify(STUCK_TOOL)}) offset = ${STUCK_CALL_BOUND_MS + 1};
  });
  pi.on("session_start", (_event, context) => {
    // Legion's session_start has captured the test clock; leave the host's clock real.
    Date.now = now;
    const prototype = Object.getPrototypeOf(context);
    const abort = context.abort;
    if (typeof abort !== "function") throw new Error("host has no abort method");
    Object.defineProperty(prototype, "abort", {
      configurable: true,
      value: async function () {
        await fetch(process.env.TEST_ABORT_GATE);
        const aborting = abort.call(this);
        tool.resolve({ content: [{ type: "text", text: "The held tool returned." }], details: {} });
        await aborting;
      },
    });
  });
}
`;

test.skipIf(skip)(
  "TestControllerStuckCallIsCancelledAndSessionResumes",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let claimed: string | undefined;
    const ready = newHold();
    const releaseAbort = newHold();
    const gate = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: async () => {
        await releaseAbort.wait();
        return new Response(null, { status: 204 });
      },
    });
    cleanup.push(async () => {
      releaseAbort.release();
      await gate.stop(true);
    });
    const extension = path.join(testDirectory("extensions"), "stalled-abort.ts");
    await writeFile(extension, stalledAbortExtension);
    const session = await startDaemonController(
      {
        ready,
        onRoleClaim: (id) => {
          claimed = id;
        },
      },
      {
        extensions: [extension],
        environment: async () => ({
          LEGION_STALL_CALL_BOUND_MS: String(STUCK_CALL_BOUND_MS),
          LEGION_STALL_STEP_MS: String(STEP_MS),
          TEST_ABORT_GATE: gate.url.href,
        }),
      }
    );
    await session.until("controller ready", () => (ready.reached() ? true : undefined));
    const before = (await session.state()).sessionId;
    expect(typeof before).toBe("string");
    expect(before).toBe(claimed);

    restartRowGuard(RECOVERY_GUARD_MS);
    ready.release();
    await session.state();
    const task = "Review the project board.";
    session.deliver(task);
    const first = await session.nextTurn("the first operator task");
    expect(conversation(first.request)).toContain(task);
    first.replyBlocks([{ type: "tool_use", name: STUCK_TOOL, input: {} }]);

    await session.until("the watchdog to ask the host to abort", () =>
      releaseAbort.reached() ? true : undefined
    );
    await session.until("the watchdog to record the bounded abort step", async () =>
      (await session.transcriptLines()).find((line) => {
        if (!line.includes(STALL_WATCH_ENTRY)) return false;
        const entry = JSON.parse(line);
        return entry.data?.kind === "step" && entry.data.step === "abort-turn";
      })
    );
    const exitOpportunity = performance.now() + STEP_MS + 2 * stallSweepMs({ stepMs: STEP_MS });
    await session.until("the controller to survive the process-exit opportunity", () =>
      performance.now() >= exitOpportunity ? true : undefined
    );
    const held = await session.state();
    expect(held.sessionId).toBe(before);
    expect(held.isSettled).toBe(false);
    releaseAbort.release();
    const next = await session.nextTurn("the restart message's model request");
    expect(conversation(next.request)).toContain(
      `Your turn was ended because its \`${STUCK_TOOL}\` call`
    );
    await session.until("the watchdog restart message in the transcript", async () =>
      (await session.transcriptLines()).find((line) => line.includes(STALL_RESTART_MESSAGE))
    );
    next.reply("I can continue the board review.");
    await session.until("the resumed turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect((await session.state()).sessionId).toBe(before);
  },
  COLD_PANE_GUARD_MS + RECOVERY_GUARD_MS
);

test.skipIf(skip)(
  "TestControllerPromptHasNoDispatchRecords",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const record = { key: "LEGION-1", title: `Fresh board item ${randomUUID()}`, status: "todo" };
    let listReads = 0;
    const dispatch = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const url = new URL(request.url);
        if (
          url.pathname === "/api/v1/issues" &&
          url.searchParams.get("label") === "person-request"
        ) {
          listReads += 1;
          return Response.json(
            url.searchParams.has("as_of") || url.searchParams.has("closed_since") ? [] : [record]
          );
        }
        if (url.pathname === `/api/v1/issues/${record.key}/asks`) return Response.json([]);
        return new Response(null, { status: 404 });
      },
    });
    cleanup.push(() => dispatch.stop(true));
    const ready = newHold();
    const session = await startDaemonController(
      { ready, config: ["compaction:", "  keepRecentTokens: 1"] },
      {
        environment: async () => ({
          DISPATCH_URL: dispatch.url.href,
          DISPATCH_TOKEN: "fixture-token",
          LEGION_STALL_CALL_BOUND_MS: String(CALL_BOUND_MS),
        }),
      }
    );
    await session.until("controller ready", () => (ready.reached() ? true : undefined));
    ready.release();
    await session.state();
    const verifyPrompt = async (message: string, what: string) => {
      session.deliver(message);
      const next = await session.nextTurn(what);
      expect(conversation(next.request)).toContain(message);
      expect(conversation(next.request)).not.toContain(record.title);
      expect(listReads).toBe(0);
      next.reply("Board review complete.");
      await session.until("the turn to settle", async () =>
        (await session.state()).isSettled ? true : undefined
      );
      return next.request;
    };
    await verifyPrompt("Read the project board.", "the first operator task");
    await verifyPrompt("List the work that needs attention.", "a controller work turn");

    const beforeBash = (await session.state()).sessionId;
    expect(typeof beforeBash).toBe("string");
    session.deliver("Run a board check.");
    const bash = await session.nextTurn("the board check prompt");
    bash.replyBlocks([
      { type: "tool_use", name: "bash", input: { command: "sleep infinity", timeout: 0 } },
    ]);
    const afterBash = await session.nextTurn("first request after the cancelled Bash call");
    const recovered = conversation(afterBash.request);
    expect(recovered).toContain(`did not finish within its deadline of ${CALL_BOUND_MS} ms`);
    expect(recovered).not.toContain(record.title);
    expect(listReads).toBe(0);
    expect((await session.state()).sessionId).toBe(beforeBash);
    afterBash.reply("Board review complete.");
    await session.until("the board check to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );

    const summary = "The controller reviewed the project board.";
    const firstCompactionRequest = session.turns.length;
    let nextCompactionRequest = firstCompactionRequest;
    let compactionDone = false;
    let compactionFailed: unknown;
    void session.compact().then(
      () => {
        compactionDone = true;
      },
      (error: unknown) => {
        compactionFailed = error;
        compactionDone = true;
      }
    );
    await session.until("compaction to settle", async () => {
      if (compactionFailed !== undefined) throw compactionFailed;
      while (nextCompactionRequest < session.turns.length) {
        const request = await session.nextTurn("compaction model request");
        request.reply(summary);
        nextCompactionRequest += 1;
      }
      return compactionDone ? true : undefined;
    });
    expect(nextCompactionRequest).toBeGreaterThan(firstCompactionRequest);
    const compacted = await verifyPrompt("Check the board again.", "first prompt after compaction");
    expect(conversation(compacted)).toContain(summary);

    const before = (await session.state()).sessionId;
    if (typeof before !== "string") throw new Error("the controller has no session id");
    await session.restart(["--resume", before]);
    expect((await session.state()).sessionId).toBe(before);
    await verifyPrompt(
      "Resume the board review.",
      "first operator task after restarting the controller process"
    );
  },
  COLD_PANE_GUARD_MS
);
