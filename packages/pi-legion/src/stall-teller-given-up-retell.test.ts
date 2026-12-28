import { expect, test } from "bun:test";
import type { LegionOwed } from "@legion/contracts/legion-api";
import { EnvoyApiError, type PublishInput } from "@legion/envoy-client/transport";
import type { EnvoyPublish } from "@legion/pi-shared/phase-reminder";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import { until } from "@legion/test-fixtures/wait";
import { callOf, claimOf, evidenceOf, SECOND, START } from "../test/stall-fixtures";
import { createStallTeller } from "./stall-teller";

const CAPPED = "legion: the stall notice is not sent again, because its re-sends reached their cap";

interface LogLine {
  readonly message: string;
  readonly context?: Record<string, unknown>;
}

function senderRateLimited(retryAfterSeconds: number): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://127.0.0.1:4000/v1/messages/publish",
    status: 429,
    responseBody: JSON.stringify({
      error:
        "Your sending is rate limited. This message was not sent. This listener lets one session " +
        `send 4 messages a minute and 2 at once. You can send it again after ${retryAfterSeconds} seconds.`,
      reason: "sender_rate_limited",
      retry_after_seconds: retryAfterSeconds,
      messages_per_minute: 4,
      burst: 2,
    }),
  });
}

test("a stall notice rate limited until its re-sends reach their cap is given up, and a second telling answers that its owner was not told", async () => {
  let clock = START;
  const published: PublishInput[] = [];
  const waits: number[] = [];
  const warnings: LogLine[] = [];
  const failures = [50, 70, 90, 110].map(senderRateLimited);
  const owed: LegionOwed = {
    owes: true,
    work: "the implementing phase of ACME-1274",
    architect: "legion-legion-acme-1274-architect",
  };
  const publish: EnvoyPublish = async (input) => {
    published.push(input);
    const failure = failures.shift();
    if (failure !== undefined) throw failure;
    return {};
  };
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
    readOwed: async () => owed,
    publisher: async (beforeSend) => (input) => {
      beforeSend();
      return publish(input);
    },
    reportStopped: async () => {
      throw new Error("an overdue notice is never reported on the daemon's route");
    },
    appendEntry: () => {},
    openCalls: () => [callOf()],
    log: {
      debug: () => {},
      info: () => {},
      warn: (message, context) => warnings.push({ message, ...(context ? { context } : {}) }),
    },
    owedBoundMs: 200,
    sleep: async (ms) => {
      waits.push(ms);
      clock += ms;
    },
  });

  expect(await teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await until("the re-sends' last line, that they reached their cap", () =>
    warnings.find((line) => line.message === CAPPED)
  );

  expect(published).toHaveLength(4);
  for (const input of published) expect(input).toEqual(published[0] as PublishInput);
  expect(waits).toEqual([50 * SECOND, 70 * SECOND, 90 * SECOND]);
  expect(warnings.filter((line) => line.message === CAPPED)).toEqual([
    {
      message: CAPPED,
      context: expect.objectContaining({
        key: "legion-stall:toolu_stuck",
        attempts: 4,
        sentForMs: 210 * SECOND,
        capMs: 2 * DEFAULT_STALL_LIMITS.stepMs,
      }),
    },
  ]);
  expect(warnings.at(-1)?.message).toBe(CAPPED);
  expect(await teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(published).toHaveLength(4);
});
