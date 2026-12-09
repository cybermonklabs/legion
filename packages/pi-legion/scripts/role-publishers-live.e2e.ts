import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { setTimeout as sleep } from "node:timers/promises";
import { createEnvoyClient, type PublishInput } from "@legion/envoy-client/transport";
import { STREAM_REFUSED_CODE } from "@legion/pi-shared/legion-claim-core";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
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
import { createStallTeller } from "../src/stall-teller";
import { callOf, evidenceOf, MINUTE } from "../test/stall-fixtures";

const publisher = "stall-teller";
const refusedLine = "legion: the owner was not told about this session's stuck tool call";
const storedLine = "legion: the owner was told late about this session's stuck tool call";
const keptLine = "legion: the listener kept the stall notice; no owner has taken it";
const givenUpLine =
  "legion: the listener refused the stall notice for this session's send rate 4 times; it was given up after 4 sends";

test("the real listener decides each role publisher live row", () =>
  runRolePublisherRow(publisher, () => {
    const stopped = new AbortController();
    const logs: LogLine<"debug" | "info" | "warn">[] = [];
    const notices: { readonly atMs: number; readonly input: PublishInput }[] = [];
    const httpAttempts: { readonly atMs: number; readonly status: number }[] = [];
    const waits: { readonly atMs: number; readonly ms: number; endedAtMs?: number }[] = [];
    const sleeping: Promise<void>[] = [];
    const records: { readonly customType: string; readonly data: unknown }[] = [];
    return {
      evidence: () => ({ notices, httpAttempts, waits, logs, records }),
      cleanup: async () => {
        stopped.abort();
        await Promise.allSettled(sleeping);
      },
      run: async (live) => {
        const { row, active, observed } = live;
        const claim: ClaimCapability = {
          sessionID: active.sourceSessionId,
          tree: "LEGION-9001",
          issue: "LEGION-9001",
          role: "implementer",
          claimToken: "legion-legion-legion-9001-implementer",
          generation: 1,
          secret: randomUUID(),
        };
        const call = callOf({
          toolCallId: `role-publish-${active.id}`,
          input: { command: "the live publisher proof keeps this call open" },
          startedAt: active.nowMs - 65 * MINUTE,
        });
        const evidence = evidenceOf({ call });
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
        const first = await teller.tellOverdue(evidence);
        expect(first).toEqual({ evidenceWritten: true, ownerTold: false });
        const initial = await observed();
        expect(initial.sends.length).toBeGreaterThan(0);
        expectFirstSendAnswered(live, initial);

        if (row === "a") {
          await releaseStalledPublish(live, initial);
          await until("the teller logs its successful resend", () =>
            logs.some((line) => line.message === storedLine)
          );
        } else if (row === "b" || row === "c") {
          expectFinalRefusal(live, STREAM_REFUSED_CODE);
          await until("the teller logs its final refusal", () =>
            logs.some((line) => line.message === refusedLine)
          );
        } else if (row === "d") {
          await until("the teller gives up after four real rate refusals", () =>
            logs.some((line) => line.message === givenUpLine)
          );
        } else {
          expect(initial.sends).toHaveLength(1);
          expectKeptFirstSend(live, initial);
          expect(logs.filter((line) => line.message === keptLine)).toHaveLength(1);
          await releaseCase(live);
        }

        if (row === "a" || row === "e") {
          await awaitDelivered(live);
          expect((await teller.tellOverdue(evidence)).ownerTold).toBe(row === "a");
          expectOneCopyDelivered(await observed(), holderOf(live));
        } else {
          // A second telling cannot start a new resend run after the positive terminal log.
          expect((await teller.tellOverdue(evidence)).ownerTold).toBe(false);
        }
        const final = await observed();
        expectOneKey(live, final, notices, httpAttempts);
        for (const notice of notices) expect(notice.input).toEqual(notices[0]?.input);
        const refusals = logs.filter((line) => line.message === refusedLine);
        if (row === "a" || row === "e") {
          expect(refusals).toHaveLength(0);
          expect(final.stored).toHaveLength(1);
          expect(final.delivered).toHaveLength(1);
          expect(final.delivered[0]?.sessionId).toBe(holderOf(live));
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
                throw new Error(
                  "the rate refusal has no completed wait and following HTTP attempt"
                );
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
        return final;
      },
    };
  }));
