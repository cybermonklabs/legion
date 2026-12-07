import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { setTimeout as sleep } from "node:timers/promises";
import { createEnvoyClient, type PublishInput } from "@legion/envoy-client/transport";
import { until } from "@legion/test-fixtures/wait";
import type { ClaimCapability } from "../src/legion-phase-ops";
import { createPhaseReminder } from "../src/phase-reminder";
import type { PhaseStallEntry } from "../src/phase-stall";
import { DEFAULT_STALL_LIMITS } from "../src/stall-limits";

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
  readonly level: "debug" | "warn" | "error";
  readonly message: string;
  readonly context?: Record<string, unknown>;
}

interface ReminderTimer {
  readonly callback: () => void | Promise<void>;
  readonly delayMs: number;
  readonly armedAtMs: number;
  startedWaitingAtMs?: number;
  firedAtMs?: number;
}

const publisher = "phase-reminder";
const refusedLine = "legion: the listener refused the architect notice; it is not published again";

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
    const logs: LogLine[] = [];
    const notices: { readonly atMs: number; readonly input: PublishInput }[] = [];
    const httpAttempts: { readonly atMs: number; readonly status: number }[] = [];
    const workerReminders: { readonly atMs: number; readonly text: string }[] = [];
    const timers: ReminderTimer[] = [];
    const entries: PhaseStallEntry[] = [];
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
      const reminder = createPhaseReminder({
        claim: () => claim,
        project: "legion",
        now: Date.now,
        readOwed: async () => ({
          owes: true,
          work: "the live publisher proof",
          architect: active.role,
        }),
        publisher: async () => async (input) => {
          notices.push({ atMs: Date.now(), input });
          return client.publish(input);
        },
        sendReminder: (text) => {
          workerReminders.push({ atMs: Date.now(), text });
          reminder.turnStarted();
        },
        armTimer: (callback, delayMs) => timers.push({ callback, delayMs, armedAtMs: Date.now() }),
        saveEntry: (entry) => entries.push(entry),
        wakeChanged: () => {},
        // reminderMs, not the watchdog's stepMs, sets the reminder's timer. The protocol's
        // one-second reminder cadence was clarified with the control service's owner.
        limits: { ...DEFAULT_STALL_LIMITS, architectAfter: 1, stepMs: 1_000, reminderMs: 1_000 },
        log: {
          debug: (message, details) => logs.push({ level: "debug", message, context: details }),
          warn: (message, details) => logs.push({ level: "warn", message, context: details }),
          error: (message, details) => logs.push({ level: "error", message, context: details }),
        },
      });
      const turn = {
        kind: "settle",
        lastAssistantText: "The live proof still owes its work.",
      } as const;
      const observed = () => control<Observation>(`/observed?id=${encodeURIComponent(active.id)}`);
      let fired = 0;
      const fireReminder = async () => {
        const timer = timers[fired];
        if (timer === undefined) throw new Error("the product armed no next reminder");
        expect(timer.firedAtMs).toBeUndefined();
        expect(timer.delayMs).toBe(1_000);
        timer.startedWaitingAtMs = Date.now();
        // The delay is part of the rule being proved, especially in row d. Use the product's
        // requested milliseconds on the real clock rather than invoking its callback early.
        await sleep(timer.delayMs);
        await until(
          "the reminder's full timer delay has elapsed",
          () => Date.now() >= (timer.startedWaitingAtMs ?? 0) + timer.delayMs
        );
        timer.firedAtMs = Date.now();
        expect(timer.firedAtMs).toBeGreaterThanOrEqual(timer.armedAtMs + timer.delayMs);
        fired += 1;
        const before = workerReminders.length;
        await timer.callback();
        expect(workerReminders.length).toBe(before + 1);
      };
      const nextReminder = async () => {
        expect(await reminder.settle(turn)).toBeUndefined();
        await fireReminder();
      };
      // A host that cannot deliver the immediate continuation reports it dropped. The product
      // then arms a real timer; its first delivered reminder tells the owner at architectAfter 1.
      expect(typeof (await reminder.settle(turn))).toBe("string");
      expect(reminder.continuationDropped()).toBe(true);
      await fireReminder();
      const initial = await observed();
      expect(initial.sends).toHaveLength(1);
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
        await nextReminder();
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
        expect(logs.filter((line) => line.level === "error")).toEqual([
          {
            level: "error",
            message: refusedLine,
            context: expect.objectContaining({ status: scenario.expectedStatus }),
          },
        ]);
        expect(logs.find((line) => line.level === "error")?.context?.code ?? "").toBe(
          scenario.expectedCode
        );
        await nextReminder();
      } else if (row === "d") {
        // The listener, not this driver, precharges its source bucket and writes each of these
        // five rate refusals. The sixth reminder's publish is allowed through to the stream.
        for (let attempt = 1; attempt < 6; attempt += 1) {
          const before = await observed();
          expect(before.sends).toHaveLength(attempt);
          expect(before.sends.at(-1)?.status).toBe(429);
          expect(before.sends.at(-1)?.code).toBe("sender_rate_limited");
          await nextReminder();
        }
      } else {
        expect(initial.sends[0]?.status).toBe(202);
        const kept = JSON.parse(initial.sends[0]?.body ?? "{}") as {
          kept?: boolean;
          kept_reason?: string;
        };
        expect(kept.kept).toBe(true);
        expect(kept.kept_reason).toBe(scenario.expectedCode);
        expect(initial.stored).toHaveLength(0);
        expect(initial.kept).toHaveLength(1);
        expect(initial.delivered).toHaveLength(0);
        expect(workerReminders).toHaveLength(1);
        expect(await control<{ released: boolean }>("/release", { id: active.id })).toEqual({
          released: true,
        });
      }

      if (row === "a" || row === "d" || row === "e") {
        const holder = row === "e" ? active.nextHolderSessionId : active.holderSessionId;
        await until("one notice reaches the holder's durable consumer", async () => {
          const view = await observed();
          return view.stored.length > 0 && view.delivered.length > 0;
        });
        const delivered = await observed();
        expect(delivered.stored).toHaveLength(1);
        expect(delivered.delivered).toHaveLength(1);
        expect(delivered.delivered[0]?.sessionId).toBe(holder);
        expect(delivered.stored[0]?.subject).toBe(`notifications.agent.${holder}`);
        expect(delivered.stored[0]?.eventId).toBe(delivered.delivered[0]?.eventId);
        if (row !== "e") {
          const published = notices.length;
          await nextReminder();
          expect(notices).toHaveLength(published);
        }
        // In e do not fire another reminder: a kept copy that was taken may legitimately be told
        // again later. All kept/delivered assertions must precede any such reminder.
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
        expect(notices[index]?.input.topic).toBe(active.topic);
        expect(notices[index]?.input.idempotencyKey).toBe(key);
        expect(notices[index]?.input.sourceSessionID).toBe(active.sourceSessionId);
      }
      // The listener keys a publish "publish.<idempotency key>" (api.go, publishHandler), and a
      // role forward of it RoleForwardDedupePrefix and that key (contracts.RoleForwardDedupeKey):
      // the kept copy carries the first, the stored and delivered forward the second.
      const publishKey = `publish.${key}`;
      for (const frame of [...final.stored, ...final.kept, ...final.delivered]) {
        expect([publishKey, `envoy.role.forward.${publishKey}`]).toContain(frame.key);
        expect(frame.eventId.length).toBeGreaterThan(0);
      }
      const errors = logs.filter((line) => line.level === "error");
      if (row === "b" || row === "c") {
        expect(final.sends).toHaveLength(1);
        expect(final.stored).toHaveLength(0);
        expect(final.kept).toHaveLength(0);
        expect(final.delivered).toHaveLength(0);
        expect(errors).toHaveLength(1);
        expect(errors[0]?.message).toBe(refusedLine);
        expect(errors[0]?.context?.status).toBe(scenario.expectedStatus);
        expect(errors[0]?.context?.code ?? "").toBe(scenario.expectedCode);
        expect(workerReminders).toHaveLength(2);
      } else {
        const holder = row === "e" ? active.nextHolderSessionId : active.holderSessionId;
        expect(errors).toHaveLength(0);
        expect(final.stored).toHaveLength(1);
        expect(final.delivered).toHaveLength(1);
        expect(final.delivered[0]?.sessionId).toBe(holder);
        if (row === "e") {
          expect(final.sends).toHaveLength(1);
          expect(workerReminders).toHaveLength(1);
          expect(timers).toHaveLength(1);
        } else {
          expect(final.kept).toHaveLength(0);
          expect(final.sends.at(-1)?.status).toBe(200);
          expect(entries.at(-1)?.reported).toBe(true);
          if (row === "a") {
            expect(final.sends).toHaveLength(2);
          } else {
            expect(final.sends).toHaveLength(6);
            expect(logs.filter((line) => line.level === "warn")).toHaveLength(5);
            for (let index = 0; index < 5; index += 1) {
              const previous = final.sends[index];
              const next = final.sends[index + 1];
              const previousHttp = httpAttempts[index];
              const nextHttp = httpAttempts[index + 1];
              const timer = timers[index + 1];
              if (
                !previous ||
                !next ||
                !previousHttp ||
                !nextHttp ||
                !timer ||
                timer.firedAtMs === undefined ||
                timer.startedWaitingAtMs === undefined
              ) {
                throw new Error(
                  "the rate refusal has no elapsed reminder timer and following HTTP attempt"
                );
              }
              expect(previous.status).toBe(429);
              expect(previous.code).toBe("sender_rate_limited");
              const body = JSON.parse(previous.body) as { retry_after_seconds: number };
              expect(body.retry_after_seconds).toBe(previous.retryAfterSeconds);
              expect(Number.isInteger(previous.retryAfterSeconds)).toBe(true);
              expect(previous.retryAfterSeconds).toBeGreaterThan(0);
              expect(timer.firedAtMs).toBeGreaterThanOrEqual(
                timer.startedWaitingAtMs + timer.delayMs
              );
              expect(next.atMs).toBeGreaterThanOrEqual(
                previous.atMs + previous.retryAfterSeconds * 1_000
              );
              expect(nextHttp.atMs).toBeGreaterThanOrEqual(
                previousHttp.atMs + previous.retryAfterSeconds * 1_000
              );
            }
          }
        }
      }
      const snapshot = await control<Observation>("/finish", { id: active.id });
      finished = true;
      expect(snapshot.finished).toBe(true);
      expect(snapshot.sends).toEqual(final.sends);
      expect(snapshot.stored).toEqual(final.stored);
      expect(snapshot.delivered).toEqual(final.delivered);
      console.log(
        `PUBLISHERS evidence ${context} ${JSON.stringify({ observation: snapshot, notices, httpAttempts, workerReminders, timers: timers.map(({ callback: _callback, ...timer }) => timer), logs, entries })}`
      );
    } catch (error) {
      failure = new Error(`${context}: ${error instanceof Error ? error.stack : String(error)}`, {
        cause: error,
      });
    } finally {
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
