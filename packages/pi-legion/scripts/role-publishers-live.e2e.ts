import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { setTimeout as sleep } from "node:timers/promises";
import { createEnvoyClient, type PublishInput } from "@legion/envoy-client/transport";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { StallCall, StallEvidence } from "@legion/pi-shared/stall-watchdog";
import { until } from "@legion/test-fixtures/wait";
import { createStallTeller } from "../src/stall-teller";

interface LiveCase {
  readonly row: string;
  readonly variant: string;
  readonly expectedStatus: number;
  readonly expectedCode: string;
}

interface Begun {
  readonly expectedStatus: number;
  readonly expectedCode: string;
  readonly id: string;
  readonly listenerUrl: string;
  readonly topic: string;
  readonly role: string;
  readonly sourceSessionId: string;
  readonly holderSessionId: string;
  readonly nextHolderSessionId: string;
  readonly nowMs: number;
}

interface Observation {
  readonly sends: {
    readonly key: string;
    readonly topic: string;
    readonly sourceSessionId: string;
    readonly status: number;
    readonly code: string;
    readonly body: string;
    readonly atMs: number;
    readonly retryAfterSeconds: number;
  }[];
  readonly stored: { readonly eventId: string; readonly subject: string; readonly key: string }[];
  readonly kept: { readonly eventId: string; readonly subject: string; readonly key: string }[];
  readonly delivered: {
    readonly eventId: string;
    readonly sessionId: string;
    readonly key: string;
  }[];
  readonly stalledPublishes: number;
  readonly finished?: boolean;
}

interface LogLine {
  readonly level: "debug" | "info" | "warn";
  readonly message: string;
  readonly context?: Record<string, unknown>;
}

const publisher = "stall-teller";
const refusedLine = "legion: the owner was not told about this session's stuck tool call";
const storedLine = "legion: the owner was told late about this session's stuck tool call";
const keptLine = "legion: the listener kept the stall notice; no owner has taken it";
const givenUpLine =
  "legion: the listener refused the stall notice for this session's send rate; it was given up after 4 sends";

test("the real listener decides each role publisher live row", async () => {
  const row = process.env.ROLE_PUBLISH_ROW;
  const controlUrl = process.env.ROLE_PUBLISH_CONTROL_URL;
  if (row === undefined || !["a", "b", "c", "d", "e"].includes(row)) {
    throw new Error("ROLE_PUBLISH_ROW must be a, b, c, d or e");
  }
  if (!controlUrl) throw new Error("ROLE_PUBLISH_CONTROL_URL is required");
  const control = async <T>(
    path: string,
    body?: { readonly [field: string]: string }
  ): Promise<T> => {
    const response = await fetch(new URL(path, controlUrl), {
      method: body === undefined ? "GET" : "POST",
      headers: { "Content-Type": "application/json" },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const text = await response.text();
    if (!response.ok) throw new Error(`${path}: control returned ${response.status}: ${text}`);
    return JSON.parse(text) as T;
  };
  const { cases } = await control<{ readonly cases: LiveCase[] }>(
    `/cases?row=${row}&publisher=${publisher}`
  );
  expect(cases.length).toBeGreaterThan(0);
  expect(new Set(cases.map((item) => item.variant)).size).toBe(cases.length);
  if (row === "e") {
    expect(cases.map((item) => item.variant)).toEqual(
      expect.arrayContaining(["unclaimed", "holder_lapsed", "holder_unresponsive"])
    );
  }

  for (const scenario of cases) {
    const context = `row=${row} publisher=${publisher} variant=${scenario.variant}`;
    let begun: Begun | undefined;
    let finished = false;
    let failure: Error | undefined;
    const stopped = new AbortController();
    const logs: LogLine[] = [];
    const notices: { readonly atMs: number; readonly input: PublishInput }[] = [];
    const httpAttempts: { readonly atMs: number; readonly status: number }[] = [];
    const waits: { readonly atMs: number; readonly ms: number; endedAtMs?: number }[] = [];
    const sleeping: Promise<void>[] = [];
    const records: { readonly customType: string; readonly data: unknown }[] = [];
    try {
      expect(scenario.row).toBe(row);
      begun = await control<Begun>("/begin", { row, variant: scenario.variant, publisher });
      const active = begun;
      expect(active.id.length).toBeGreaterThan(0);
      expect(active.sourceSessionId.length).toBeGreaterThan(0);
      expect(active.topic).toBe(`notifications.role.${active.role}`);
      expect(active.expectedStatus).toBe(scenario.expectedStatus);
      expect(active.expectedCode).toBe(scenario.expectedCode);
      const claim: ClaimCapability = {
        sessionID: active.sourceSessionId,
        tree: "LEGION-9001",
        issue: "LEGION-9001",
        role: "implementer",
        claimToken: "legion-legion-legion-9001-implementer",
        generation: 1,
        secret: randomUUID(),
      };
      const call: StallCall = {
        toolCallId: `role-publish-${active.id}`,
        toolName: "bash",
        input: { command: "the live publisher proof keeps this call open" },
        startedAt: active.nowMs - 65 * 60_000,
        deadlineMs: undefined,
        step: 0,
        steppedAt: undefined,
        told: undefined,
      };
      const evidence: StallEvidence = {
        call,
        overdue: {
          rule: { kind: "bound", boundMs: 60 * 60_000 },
          openMs: 65 * 60_000,
          pastMs: 5 * 60_000,
        },
        tree: { read: true, processes: [] },
      };
      const client = createEnvoyClient({
        baseUrl: active.listenerUrl,
        retry: false,
        fetch: async (input, init) => {
          const atMs = Date.now();
          const response = await fetch(input, init);
          httpAttempts.push({ atMs, status: response.status });
          return response;
        },
      });
      const teller = createStallTeller({
        now: Date.now,
        session: () => ({
          kind: "phase-worker",
          role: "implementer",
          tree: "LEGION-9001",
          issue: "LEGION-9001",
        }),
        claim: () => claim,
        project: "legion",
        readOwed: async () => ({
          owes: true,
          work: "the live publisher proof",
          architect: active.role,
        }),
        publisher: async () => async (input) => {
          notices.push({ atMs: Date.now(), input });
          return client.publish(input);
        },
        appendEntry: (customType, data) => records.push({ customType, data }),
        openCalls: () => [call],
        log: {
          debug: (message, details) => logs.push({ level: "debug", message, context: details }),
          info: (message, details) => logs.push({ level: "info", message, context: details }),
          warn: (message, details) => logs.push({ level: "warn", message, context: details }),
        },
        sleep: (ms) => {
          const wait = { atMs: Date.now(), ms, endedAtMs: undefined as number | undefined };
          waits.push(wait);
          // This wall-clock delay is the behavior under test: the source's sending bucket must
          // refill before another publish, not merely receive a request for a fake sleep.
          const pending = (async () => {
            await sleep(ms, undefined, { signal: stopped.signal });
            await until(
              "the teller's full resend delay has elapsed",
              () => Date.now() >= wait.atMs + ms
            );
            wait.endedAtMs = Date.now();
          })();
          sleeping.push(pending);
          return pending;
        },
      });
      const observed = () => control<Observation>(`/observed?id=${encodeURIComponent(active.id)}`);
      const first = await teller.tellOverdue(evidence);
      expect(first).toEqual({ evidenceWritten: true, ownerTold: false });
      const initial = await observed();
      expect(initial.sends.length).toBeGreaterThan(0);
      // Row a's rule is a 5xx, and row e's a 202 kept; the case's expected status and code are
      // exact only for the refusals of b, c and d. A 202's body names its reason as kept_reason,
      // so its code (code, else reason) is empty, and the case's expected code is that reason.
      if (row === "b" || row === "c" || row === "d") {
        expect(initial.sends[0]?.status).toBe(scenario.expectedStatus);
        expect(initial.sends[0]?.code).toBe(scenario.expectedCode);
      }

      if (row === "a") {
        expect(initial.sends[0]?.status).toBeGreaterThanOrEqual(500);
        expect(initial.sends[0]?.status).toBeLessThan(600);
        expect(initial.stalledPublishes).toBeGreaterThan(0);
        expect(await control<{ released: boolean }>("/release", { id: active.id })).toEqual({
          released: true,
        });
        await until("the teller logs its successful resend", () =>
          logs.some((line) => line.message === storedLine)
        );
      } else if (row === "b" || row === "c") {
        expect(scenario.expectedStatus).toBeGreaterThanOrEqual(400);
        expect(scenario.expectedStatus).toBeLessThan(500);
        expect(scenario.expectedStatus).not.toBe(404);
        expect(scenario.expectedStatus).not.toBe(408);
        expect(
          scenario.expectedStatus === 429 && scenario.expectedCode === "sender_rate_limited"
        ).toBe(false);
        if (row === "b") {
          expect(scenario.expectedStatus).toBe(409);
          expect(scenario.expectedCode).toBe("stream_refused");
        }
        await until("the teller logs its final refusal", () =>
          logs.some((line) => line.message === refusedLine)
        );
      } else if (row === "d") {
        await until("the teller gives up after four real rate refusals", () =>
          logs.some((line) => line.message === givenUpLine)
        );
      } else {
        expect(initial.sends).toHaveLength(1);
        expect(initial.sends[0]?.status).toBe(202);
        const kept = JSON.parse(initial.sends[0]?.body ?? "{}") as {
          kept?: boolean;
          kept_reason?: string;
        };
        expect(kept.kept).toBe(true);
        expect(kept.kept_reason).toBe(scenario.expectedCode);
        expect(initial.stored).toHaveLength(0);
        expect(initial.delivered).toHaveLength(0);
        expect(initial.kept).toHaveLength(1);
        expect(logs.filter((line) => line.message === keptLine)).toHaveLength(1);
        expect(await control<{ released: boolean }>("/release", { id: active.id })).toEqual({
          released: true,
        });
      }

      if (row === "a" || row === "e") {
        const holder = row === "e" ? active.nextHolderSessionId : active.holderSessionId;
        await until("one notice reaches the holder's durable consumer", async () => {
          const view = await observed();
          return view.stored.length > 0 && view.delivered.length > 0;
        });
        expect((await teller.tellOverdue(evidence)).ownerTold).toBe(row === "a");
        const view = await observed();
        expect(view.stored).toHaveLength(1);
        expect(view.delivered).toHaveLength(1);
        expect(view.delivered[0]?.sessionId).toBe(holder);
        expect(view.stored[0]?.subject).toBe(`notifications.agent.${holder}`);
        expect(view.stored[0]?.eventId).toBe(view.delivered[0]?.eventId);
      } else {
        // A second telling cannot start a new resend run after the positive terminal log.
        expect((await teller.tellOverdue(evidence)).ownerTold).toBe(false);
      }
      const final = await observed();
      expect(final.sends.length).toBe(notices.length);
      expect(final.sends.length).toBe(httpAttempts.length);
      const key = notices[0]?.input.idempotencyKey;
      if (typeof key !== "string" || key.length === 0) {
        throw new Error("the publisher sent no nonempty idempotency key");
      }
      for (const [index, send] of final.sends.entries()) {
        expect(send.key).toBe(key);
        expect(send.topic).toBe(active.topic);
        expect(send.sourceSessionId).toBe(active.sourceSessionId);
        expect(send.status).toBe(httpAttempts[index]?.status);
        expect(notices[index]?.input).toEqual(notices[0]?.input);
      }
      // The listener keys a publish "publish.<idempotency key>" (api.go, publishHandler), and a
      // role forward of it RoleForwardDedupePrefix and that key (contracts.RoleForwardDedupeKey):
      // the kept copy carries the first, the stored and delivered forward the second.
      const publishKey = `publish.${key}`;
      for (const frame of [...final.stored, ...final.kept, ...final.delivered]) {
        expect([publishKey, `envoy.role.forward.${publishKey}`]).toContain(frame.key);
        expect(frame.eventId.length).toBeGreaterThan(0);
      }
      const refusals = logs.filter((line) => line.message === refusedLine);
      if (row === "a" || row === "e") {
        const holder = row === "e" ? active.nextHolderSessionId : active.holderSessionId;
        expect(refusals).toHaveLength(0);
        expect(final.stored).toHaveLength(1);
        expect(final.delivered).toHaveLength(1);
        expect(final.delivered[0]?.sessionId).toBe(holder);
        if (row === "a") {
          expect(final.sends.length).toBeGreaterThanOrEqual(2);
          expect(final.sends.at(-1)?.status).toBe(200);
          expect(final.kept).toHaveLength(0);
          expect(logs.filter((line) => line.message === storedLine)).toHaveLength(1);
        } else {
          expect(final.sends).toHaveLength(1);
          expect(waits).toHaveLength(0);
        }
      } else {
        expect(final.stored).toHaveLength(0);
        expect(final.kept).toHaveLength(0);
        expect(final.delivered).toHaveLength(0);
        if (row === "d") {
          expect(final.sends).toHaveLength(4);
          expect(waits).toHaveLength(3);
          expect(refusals).toHaveLength(0);
          expect(logs.filter((line) => line.message === givenUpLine)).toHaveLength(1);
          for (const [index, send] of final.sends.entries()) {
            expect(send.status).toBe(429);
            expect(send.code).toBe("sender_rate_limited");
            const body = JSON.parse(send.body) as { retry_after_seconds: number };
            expect(body.retry_after_seconds).toBe(send.retryAfterSeconds);
            expect(Number.isInteger(send.retryAfterSeconds)).toBe(true);
            expect(send.retryAfterSeconds).toBeGreaterThan(0);
            if (index === final.sends.length - 1) continue;
            const next = final.sends[index + 1];
            const nextHttp = httpAttempts[index + 1];
            const previousHttp = httpAttempts[index];
            const wait = waits[index];
            if (!next || !nextHttp || !previousHttp || !wait || wait.endedAtMs === undefined) {
              throw new Error("the rate refusal has no completed wait and following HTTP attempt");
            }
            expect(wait.ms).toBe(send.retryAfterSeconds * 1_000);
            expect(wait.endedAtMs).toBeGreaterThanOrEqual(wait.atMs + wait.ms);
            expect(next.atMs).toBeGreaterThanOrEqual(send.atMs + wait.ms);
            expect(nextHttp.atMs).toBeGreaterThanOrEqual(previousHttp.atMs + wait.ms);
            expect(nextHttp.atMs).toBeGreaterThanOrEqual(wait.endedAtMs);
          }
        } else {
          expect(final.sends).toHaveLength(1);
          expect(waits).toHaveLength(0);
          expect(refusals).toHaveLength(1);
          expect(refusals[0]?.level).toBe("warn");
          expect(refusals[0]?.context?.attempt).toBe(1);
        }
      }
      const snapshot = await control<Observation>("/finish", { id: active.id });
      finished = true;
      expect(snapshot.finished).toBe(true);
      expect(snapshot.sends).toEqual(final.sends);
      expect(snapshot.stored).toEqual(final.stored);
      expect(snapshot.delivered).toEqual(final.delivered);
      console.log(
        `PUBLISHERS evidence ${context} ${JSON.stringify({ observation: snapshot, notices, httpAttempts, waits, logs, records })}`
      );
    } catch (error) {
      failure = new Error(`${context}: ${error instanceof Error ? error.stack : String(error)}`, {
        cause: error,
      });
    } finally {
      stopped.abort();
      await Promise.allSettled(sleeping);
      if (begun !== undefined && !finished) {
        try {
          await control("/finish", { id: begun.id });
        } catch (error) {
          const cleanup = new Error(
            `${context}: could not finish the case: ${error instanceof Error ? error.message : String(error)}`,
            { cause: error }
          );
          failure =
            failure === undefined ? cleanup : new AggregateError([failure, cleanup], context);
        }
      }
    }
    if (failure !== undefined) throw failure;
    console.log(`PUBLISHERS row=${row} publisher=${publisher} variant=${scenario.variant} PASS`);
  }
});
