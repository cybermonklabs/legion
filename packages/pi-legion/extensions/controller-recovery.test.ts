import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { stallSweepMs } from "@legion/pi-shared/stall-limits";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { STALL_WATCH_ENTRY } from "../src/stall-evidence";
import {
  COLD_PANE_GUARD_MS,
  conversation,
  createControllerFixture,
  newHold,
  START_MESSAGE,
} from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup, startDaemonController } = createControllerFixture();
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

const CALL_BOUND_MS = 500;
const HELD_CALL_GUARD_MS = 55_000;
const RECOVERY_GUARD_MS = 40_000;
const STUCK_CALL_BOUND_MS = 60_000;
const STEP_MS = 1_000;
const STUCK_TOOL = "recovery_stuck_tool";
const testDirectory = temporaryDirectories("controller-recovery");

const heldToolExtension = `
export default function (pi) {
  const now = Date.now;
  let offset = 0;
  Date.now = () => now() + offset;
  const result = { content: [{ type: "text", text: "The held tool returned." }], details: {} };
  pi.registerTool({
    name: ${JSON.stringify(STUCK_TOOL)}, label: "Stuck tool", description: "Does not settle on cancellation",
    parameters: { type: "object", properties: {} },
    execute: async () => {
      await fetch(process.env.TEST_TOOL_GATE);
      return result;
    },
  });
  pi.on("tool_execution_start", (event) => {
    if (event.toolName === ${JSON.stringify(STUCK_TOOL)}) offset = ${STUCK_CALL_BOUND_MS + 1};
  });
  pi.on("session_start", () => {
    Date.now = now;
  });
}
`;

test.skipIf(skip)(
  "a controller call past the plugin watch bound stays in its original turn",
  async () => {
    useRowGuard(HELD_CALL_GUARD_MS);
    let claimed: string | undefined;
    const ready = newHold();
    const releaseTool = newHold();
    const gate = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: async () => {
        await releaseTool.wait();
        return new Response(null, { status: 204 });
      },
    });
    cleanup.push(async () => {
      releaseTool.release();
      await gate.stop(true);
    });
    const extension = path.join(testDirectory("extensions"), "held-tool.ts");
    await writeFile(extension, heldToolExtension);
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
          TEST_TOOL_GATE: gate.url.href,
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
    session.deliver(START_MESSAGE);
    const first = await session.nextTurn("controller start prompt");
    first.replyBlocks([{ type: "tool_use", name: STUCK_TOOL, input: {} }]);

    await session.until("the foreground tool to reach its gate", () =>
      releaseTool.reached() ? true : undefined
    );
    const afterFormerLadder =
      performance.now() + 2 * STEP_MS + 2 * stallSweepMs({ stepMs: STEP_MS });
    await session.until("the controller to pass the former recovery steps", () =>
      performance.now() >= afterFormerLadder ? true : undefined
    );
    expect(
      (await session.transcriptLines()).filter((line) => line.includes(STALL_WATCH_ENTRY))
    ).toEqual([]);
    const held = await session.state();
    expect(held.sessionId).toBe(before);
    expect(held.isSettled).toBe(false);
    releaseTool.release();
    const next = await session.nextTurn("the original call's result");
    expect(conversation(next.request)).toContain("The held tool returned.");
    next.reply("I can continue the board review.");
    await session.until("the resumed turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect((await session.state()).sessionId).toBe(before);
    console.error(
      `Controller session ${String(before)} received the original held tool's result after the former watchdog steps.`
    );
  },
  HELD_CALL_GUARD_MS
);

test.skipIf(skip)(
  "TestControllerPromptHasNoDispatchRecords",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const record = { key: "LEGION-1", title: `Fresh board item ${randomUUID()}`, status: "todo" };
    let listReads = 0;
    const writes: string[] = [];
    const dispatch = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const url = new URL(request.url);
        if (request.method !== "GET" && request.method !== "HEAD") {
          writes.push(`${request.method} ${url.pathname}`);
        }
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
    await verifyPrompt(START_MESSAGE, "controller start prompt");
    await verifyPrompt("Read the project board.", "a controller work turn");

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
    expect(writes).toEqual([]);
    console.error(
      `Controller session ${String(beforeBash)} received Oh My Pi's ${CALL_BOUND_MS} ms deadline result without a Dispatch write.`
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
    await verifyPrompt(START_MESSAGE, "first prompt after restarting the controller process");
    expect(writes).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);
