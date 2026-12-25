import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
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
const HELD_CALL_BOUND_MS = 1_500;
const STUCK_TOOL = "recovery_stuck_tool";
const testDirectory = temporaryDirectories("controller-recovery");

const heldToolExtension = `
export default function (pi) {
  const gate = process.env.TEST_TOOL_GATE;
  const settlesOnAbort = process.env.TEST_TOOL_SETTLES_ON_ABORT === "true";
  pi.registerTool({
    name: ${JSON.stringify(STUCK_TOOL)}, label: "Held tool", description: "Waits for a fixture gate",
    parameters: { type: "object", properties: {} },
    execute: async (id, _input, signal) => {
      const aborted = Promise.withResolvers();
      signal.addEventListener("abort", () => {
        void fetch(new URL("/abort", gate), {
          method: "POST",
          body: JSON.stringify({
            id, name: signal.reason?.name, deadlineMs: signal.reason?.deadlineMs,
          }),
        }).catch(() => undefined);
        if (settlesOnAbort) aborted.reject(signal.reason);
      }, { once: true });
      await Promise.race([fetch(new URL("/hold", gate), { method: "POST", body: id }), aborted.promise]);
      return { content: [{ type: "text", text: "The held tool returned." }], details: {} };
    },
  });
}
`;

test.skipIf(skip).each([
  ["held", false],
  ["abort-responsive", true],
] as const)(
  "a controller tool that is %s records one local stall diagnostic after its native deadline",
  async (_kind, settlesOnAbort) => {
    useRowGuard(HELD_CALL_GUARD_MS);
    let claimed: string | undefined;
    const ready = newHold();
    const releaseTool = newHold();
    let toolCallId: string | undefined;
    const aborts: unknown[] = [];
    const gate = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: async (request) => {
        switch (new URL(request.url).pathname) {
          case "/hold":
            toolCallId = await request.text();
            await releaseTool.wait();
            break;
          case "/abort":
            aborts.push(await request.json());
            break;
          default:
            return new Response(null, { status: 404 });
        }
        return new Response(null, { status: 204 });
      },
    });
    cleanup.push(async () => {
      releaseTool.release();
      await gate.stop(true);
    });
    const writes: string[] = [];
    const dispatch = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        if (request.method !== "GET" && request.method !== "HEAD") {
          writes.push(`${request.method} ${new URL(request.url).pathname}`);
        }
        return new Response(null, { status: 404 });
      },
    });
    cleanup.push(() => dispatch.stop(true));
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
          DISPATCH_URL: dispatch.url.href,
          DISPATCH_TOKEN: "fixture-token",
          LEGION_STALL_CALL_BOUND_MS: String(HELD_CALL_BOUND_MS),
          TEST_TOOL_GATE: gate.url.href,
          TEST_TOOL_SETTLES_ON_ABORT: String(settlesOnAbort),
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
    const next = await session.nextTurn("the native deadline result while the tool is still held");
    expect(conversation(next.request)).toContain(
      `did not finish within its deadline of ${HELD_CALL_BOUND_MS} ms`
    );
    expect(conversation(next.request)).not.toContain("The held tool returned.");
    await session.until("the held tool to report its signal abortion", () => aborts[0]);
    expect(toolCallId).toEqual(expect.any(String));
    expect(aborts).toEqual([
      { id: toolCallId, name: "ToolDeadlineExceededError", deadlineMs: HELD_CALL_BOUND_MS },
    ]);
    expect((await session.state()).sessionId).toBe(before);
    releaseTool.release();
    next.reply("I can continue the board review.");
    await session.until("the resumed turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect((await session.state()).sessionId).toBe(before);
    expect(writes).toEqual([]);
    const diagnostics = (await session.transcriptLines())
      .map((line) => JSON.parse(line))
      .filter((entry) => entry.type === "custom" && entry.customType === STALL_WATCH_ENTRY);
    expect(diagnostics).toEqual([
      expect.objectContaining({
        data: expect.objectContaining({
          kind: "evidence",
          session: "controller",
          toolCallId,
          tool: STUCK_TOOL,
          allowedMs: HELD_CALL_BOUND_MS,
        }),
      }),
    ]);
  },
  HELD_CALL_GUARD_MS
);

test.skipIf(skip)(
  "an ordinary controller tool error with the deadline wording records no stall",
  async () => {
    useRowGuard(HELD_CALL_GUARD_MS);
    const errorText =
      `Tool call did not finish within its deadline of ${HELD_CALL_BOUND_MS} ms. It was aborted, and any output it ` +
      "produces later is discarded. It may have done part of its work: check its effects before you run it again.";
    const extension = path.join(testDirectory("extensions"), "ordinary-error.ts");
    await writeFile(
      extension,
      `export default function (pi) {
        pi.registerTool({
          name: ${JSON.stringify(STUCK_TOOL)}, label: "Ordinary error", description: "Throws immediately",
          parameters: { type: "object", properties: {} },
          execute: async () => { throw new Error(${JSON.stringify(errorText)}); },
        });
      }`
    );
    const ready = newHold();
    const session = await startDaemonController(
      { ready },
      {
        extensions: [extension],
        environment: async () => ({ LEGION_STALL_CALL_BOUND_MS: String(HELD_CALL_BOUND_MS) }),
      }
    );
    await session.until("controller ready", () => (ready.reached() ? true : undefined));
    restartRowGuard(RECOVERY_GUARD_MS);
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const first = await session.nextTurn("controller start prompt");
    first.replyBlocks([{ type: "tool_use", name: STUCK_TOOL, input: {} }]);
    const next = await session.nextTurn("the ordinary tool error");
    expect(conversation(next.request)).toContain(errorText);
    next.reply("I can continue the board review.");
    await session.until("the turn to settle after the ordinary error", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    const diagnostics = (await session.transcriptLines())
      .map((line) => JSON.parse(line))
      .filter((entry) => entry.type === "custom" && entry.customType === STALL_WATCH_ENTRY);
    expect(diagnostics).toEqual([]);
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
