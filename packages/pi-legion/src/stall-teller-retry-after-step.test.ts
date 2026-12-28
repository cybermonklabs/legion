import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { claimOf, evidenceOf, SECOND, START } from "../test/stall-fixtures";
import { createStallPublisher, createStallTeller } from "./stall-teller";

const TOPIC = "notifications.role.legion-legion-acme-1274-architect";
const KEY = "legion-stall:toolu_stuck";

interface Wait {
  readonly ms: number;
  readonly end: () => void;
}

function storedAnswer(): Response {
  return Response.json({
    event_id: "event-stored",
    source: "agent",
    source_event_id: "agent.ses_worker.event-stored",
    source_session: "ses_worker",
    topic: TOPIC,
    dedupe_key: "agent.ses_worker.event-stored",
    issued_at: 1,
    payload_summary: "a tool call of this session has not returned",
    trace_id: "trace-stored",
    holder: "ses_architect",
  });
}

test("a 429's re-send waits the later of its Retry-After and the teller's ladder step", async () => {
  for (const row of [
    { retryAfter: "1", wantSecondWaitMs: 2 * SECOND },
    { retryAfter: "3", wantSecondWaitMs: 3 * SECOND },
  ]) {
    let clock = START;
    const waits: Wait[] = [];
    const keys: string[] = [];
    const teller = createStallTeller({
      now: () => clock,
      session: () => ({
        kind: "phase-worker",
        role: "implementer",
        tree: "ACME-1000",
        issue: "ACME-1274",
      }),
      claim: () => claimOf(),
      project: "legion",
      readOwed: async () => ({
        owes: true,
        work: "the implementing phase of ACME-1274",
        architect: "legion-legion-acme-1274-architect",
      }),
      publisher: createStallPublisher({
        loadSettings: async () => ({ enabled: true, url: "http://listener.test" }),
        fetch: async (_input, init) => {
          keys.push(JSON.parse(String(init?.body)).idempotency_key);
          if (keys.length === 1) {
            return Response.json(
              { error: "the secrets broker cannot be reached; try again in a minute" },
              { status: 503 }
            );
          }
          if (keys.length === 2) {
            return Response.json(
              { error: "too many access tokens checked from this address" },
              { status: 429, headers: { "Retry-After": row.retryAfter } }
            );
          }
          return storedAnswer();
        },
      }),
      reportStopped: async () => {
        throw new Error("an overdue notice is never reported on the daemon's route");
      },
      appendEntry: () => {},
      openCalls: () => [evidenceOf().call],
      log: { debug: () => {}, info: () => {}, warn: () => {} },
      owedBoundMs: 200,
      sleep: (ms) => {
        const { promise, resolve } = Promise.withResolvers<void>();
        waits.push({ ms, end: resolve });
        return promise;
      },
    });

    expect(await teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await until("the wait after the 503", () => waits.length === 1);
    expect(waits.map((wait) => wait.ms)).toEqual([1 * SECOND]);

    clock += 1 * SECOND;
    waits[0]?.end();
    await until("the wait after the 429", () => waits.length === 2);
    expect(keys).toHaveLength(2);
    expect(
      waits.map((wait) => wait.ms),
      `Retry-After: ${row.retryAfter}`
    ).toEqual([1 * SECOND, row.wantSecondWaitMs]);

    clock += row.wantSecondWaitMs;
    waits[1]?.end();
    await until(
      "the owner told on the third send",
      async () => (await teller.tellOverdue(evidenceOf())).ownerTold
    );
    expect(keys).toEqual([KEY, KEY, KEY]);
    expect(waits).toHaveLength(2);
  }
});
