import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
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
const RECOVERY_GUARD_MS = 25_000;

test.skipIf(skip)(
  "TestControllerStuckCallIsCancelledAndSessionResumes",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let claimed: string | undefined;
    const ready = newHold();
    const session = await startDaemonController(
      {
        ready,
        onRoleClaim: (id) => {
          claimed = id;
        },
      },
      { environment: async () => ({ LEGION_STALL_CALL_BOUND_MS: String(CALL_BOUND_MS) }) }
    );
    await session.until("controller ready", () => (ready.reached() ? true : undefined));
    const before = (await session.state()).sessionId;
    expect(typeof before).toBe("string");
    expect(before).toBe(claimed);

    restartRowGuard(RECOVERY_GUARD_MS);
    ready.release();
    session.deliver(START_MESSAGE);
    const first = await session.nextTurn("controller start prompt");
    first.replyBlocks([
      { type: "tool_use", name: "bash", input: { command: "sleep infinity", timeout: 0 } },
    ]);

    const next = await session.nextTurn("model request after the stuck bash call");
    expect(conversation(next.request)).toContain(
      `did not finish within its deadline of ${CALL_BOUND_MS} ms`
    );
    next.reply("The call ended. I can continue the board review.");
    await session.until("the controller to finish the resumed turn", async () => {
      const state = await session.state();
      return state.isSettled ? state : undefined;
    });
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
  },
  COLD_PANE_GUARD_MS
);
