import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { useDispatchCliDirectories } from "@legion/envoy-client/test/dispatch-cli-live";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { REQUEST_LABEL, SUMMARY_LIMIT } from "../src/controller-open-records";
import {
  createRecordsFixture,
  fileRequest,
  forwardToStack,
  recordProof,
  rereadIn,
  useControllerDispatchServer,
} from "../test/controller-start-omp-records-support";
import { COLD_PANE_GUARD_MS, createControllerFixture } from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup } = createControllerFixture();
const { startRecordsController } = createRecordsFixture({
  cleanup,
  person: "alice",
  server: () => dispatchServer(),
});
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);
const refusedReadDirectories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();
// Dispatch refuses the re-read's reads of the labelled issues from the controller's start on, and
// answers them once more from its second prompt. The start turn's request says that the open
// records could not be read, never that none is open, and the next request, which the failed read
// left due, reads them again and names the record the controller filed meanwhile.
test.skipIf(skip || !dispatchStackEnabled)(
  "a re-read that Dispatch refuses says that the records could not be read, and the next request reads them again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let refusing = true;
    let refusedReads = 0;
    const { session, live, controller, taken } = await startRecordsController(
      refusedReadDirectories,
      {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              if (
                refusing &&
                request.method === "GET" &&
                url.pathname === "/api/v1/issues" &&
                url.searchParams.get("label") === REQUEST_LABEL
              ) {
                refusedReads += 1;
                return Response.json(
                  { code: "FORBIDDEN", error: "The issue list is closed to this token" },
                  { status: 403 }
                );
              }
              return forwardToStack(upstream, request);
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      }
    );
    const start = session.turns[taken - 1];
    if (start === undefined) throw new Error("the controller made no start request");
    const failed = rereadIn(start.request).rereads.at(-1);
    await recordProof({
      when: "the start request under the refused read",
      newest: failed ?? null,
    });
    expect(refusedReads).toBeGreaterThan(0);
    expect(failed).toContain("could not be read");
    expect(failed).not.toContain("None is open");

    refusing = false;
    // Long enough that Dispatch's answer to the re-read's list is past the 1 KiB it gzips from
    // (`compressAnswers`) whatever else the row holds, so the read through the case's proxy is a
    // compressed answer every time (`forwardToStack`), and within the re-read's cut
    // (`SUMMARY_LIMIT`), which shows the words whole.
    const words = `REQUEST-AFTER-REFUSAL-${randomUUID().slice(0, 8)}: please look at the board. ${"Each open card needs its owner named and its next step written down before the review. ".repeat(4).trimEnd()}`;
    expect(words.length).toBeLessThanOrEqual(SUMMARY_LIMIT);
    const key = await fileRequest(live, controller, words);
    const prompt = `PROMPT-AFTER-REFUSAL-${randomUUID().slice(0, 8)}`;
    session.deliver(prompt);
    const next = await session.nextTurn("the model request after the refused re-read");
    const read = rereadIn(next.request).rereads.at(-1);
    await recordProof({ when: "the request after the refused read", newest: read ?? null });
    expect(read).toContain(`- dispatch://${key} · `);
    expect(read).toContain(words);
    next.reply("Prompt answered.");
    await session.until("the prompt's turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
  },
  COLD_PANE_GUARD_MS
);
