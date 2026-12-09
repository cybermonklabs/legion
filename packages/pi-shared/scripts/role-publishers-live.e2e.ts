import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { setTimeout as sleep } from "node:timers/promises";
import { createEnvoyClient, type PublishInput } from "@legion/envoy-client/transport";
import {
  awaitDelivered,
  expectFinalRefusal,
  expectFirstSendAnswered,
  expectKeptFirstSend,
  expectOneCopyDelivered,
  expectOneKey,
  holderOf,
  type LogLine,
  releaseCase,
  releaseStalledPublish,
  runRolePublisherRow,
} from "@legion/test-fixtures/role-publishers-live";
import { until } from "@legion/test-fixtures/wait";
import { STREAM_REFUSED_CODE } from "../src/legion-claim-core";
import type { ClaimCapability } from "../src/legion-phase-ops";
import { createPhaseReminder } from "../src/phase-reminder";
import type { PhaseStallEntry } from "../src/phase-stall";
import { DEFAULT_STALL_LIMITS } from "../src/stall-limits";

interface ReminderTimer {
  readonly callback: () => void | Promise<void>;
  readonly delayMs: number;
  readonly armedAtMs: number;
  startedWaitingAtMs?: number;
  firedAtMs?: number;
}

const publisher = "phase-reminder";
const refusedLine = "legion: the listener refused the architect notice; it is not published again";

test("the real listener decides each role publisher live row", () =>
  runRolePublisherRow(publisher, () => {
    const logs: LogLine<"debug" | "warn" | "error">[] = [];
    const notices: { readonly atMs: number; readonly input: PublishInput }[] = [];
    const httpAttempts: { readonly atMs: number; readonly status: number }[] = [];
    const workerReminders: { readonly atMs: number; readonly text: string }[] = [];
    const timers: ReminderTimer[] = [];
    const entries: PhaseStallEntry[] = [];
    return {
      evidence: () => ({
        notices,
        httpAttempts,
        workerReminders,
        timers: timers.map(({ callback: _callback, ...timer }) => timer),
        logs,
        entries,
      }),
      run: async (live) => {
        const { row, scenario, active, observed } = live;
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
          armTimer: (callback, delayMs) =>
            timers.push({ callback, delayMs, armedAtMs: Date.now() }),
          saveEntry: (entry) => entries.push(entry),
          wakeChanged: () => {},
          // reminderMs, not the watchdog's stepMs, sets the reminder's timer.
          limits: { ...DEFAULT_STALL_LIMITS, architectAfter: 1, reminderMs: 1_000 },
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
        expectFirstSendAnswered(live, initial);

        if (row === "a") {
          await releaseStalledPublish(live, initial);
          await nextReminder();
        } else if (row === "b" || row === "c") {
          expectFinalRefusal(live, STREAM_REFUSED_CODE);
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
          expectKeptFirstSend(live, initial);
          expect(workerReminders).toHaveLength(1);
          await releaseCase(live);
        }

        if (row === "a" || row === "d" || row === "e") {
          await awaitDelivered(live);
          expectOneCopyDelivered(await observed(), holderOf(live));
          if (row !== "e") {
            const published = notices.length;
            await nextReminder();
            expect(notices).toHaveLength(published);
          }
          // In e do not fire another reminder: a kept copy that was taken may legitimately be told
          // again later. All kept/delivered assertions must precede any such reminder.
        }

        const final = await observed();
        const key = expectOneKey(live, final, notices, httpAttempts);
        for (const notice of notices) {
          expect(notice.input.topic).toBe(active.topic);
          expect(notice.input.idempotencyKey).toBe(key);
          expect(notice.input.sourceSessionID).toBe(active.sourceSessionId);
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
          expect(errors).toHaveLength(0);
          expect(final.stored).toHaveLength(1);
          expect(final.delivered).toHaveLength(1);
          expect(final.delivered[0]?.sessionId).toBe(holderOf(live));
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
        return final;
      },
    };
  }));
