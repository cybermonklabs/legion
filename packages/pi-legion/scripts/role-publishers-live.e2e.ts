import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential";
import { sessionEnvoySettings } from "@legion/envoy-client/session-settings";
import type { EnvoyFetch, PublishInput } from "@legion/envoy-client/transport";
import { STREAM_REFUSED_CODE } from "@legion/pi-shared/legion-claim-core";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import { createPhaseReminder } from "@legion/pi-shared/phase-reminder";
import type { PhaseStallEntry } from "@legion/pi-shared/phase-stall";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import {
  AUTH_ROW,
  AUTH_VARIANTS,
  authEnvironment,
  awaitDelivered,
  brokerTrades,
  endBrokerTokens,
  expectAuthFirstSend,
  expectBrokerRecovered401,
  expectBrokerWaited429,
  expectFinalRefusal,
  expectFirstSendAnswered,
  expectKeptFirstSend,
  expectOneCopyDelivered,
  expectOneKey,
  expectPlainFinal401,
  holderOf,
  type LiveRun,
  type LogLine,
  type Observation,
  releaseCase,
  releaseStalledPublish,
  runRolePublisherRow,
} from "@legion/test-fixtures/role-publishers-live";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  createNoticePublisher,
  createStallPublisher,
  createStallTeller,
} from "../src/stall-teller";
import { callOf, evidenceOf, MINUTE } from "../test/stall-fixtures";

const makeDir = temporaryDirectories("role-publishers-omp-");
const refusedLine = "legion: the owner was not told about this session's stuck tool call";
const keptLine = "legion: the listener kept the stall notice; no owner has taken it";
const reminderRefused =
  "legion: the listener refused the architect notice; it is not published again";

function claimFor(live: LiveRun): ClaimCapability {
  return {
    sessionID: live.active.sourceSessionId,
    tree: "LEGION-9001",
    issue: "LEGION-9001",
    role: "implementer",
    claimToken: "legion-legion-legion-9001-implementer",
    generation: 1,
    secret: randomUUID(),
  };
}

async function settingsFor(live: LiveRun) {
  const directory = makeDir();
  const env =
    live.row === AUTH_ROW
      ? authEnvironment(live, directory)
      : { HOME: directory, ENVOY_URL: live.active.listenerUrl };
  // The host's real loader selects bearer/broker/absent credentials. The factories receive the
  // same settings and live session name as extensions/legion.ts, not a copied HTTP client.
  const settings = await sessionEnvoySettings(
    { path: path.join(directory, "envoy.json"), error: null },
    env,
    { cwd: directory, nats: false, session: () => live.active.sourceSessionId }
  );
  if (!settings.enabled) throw new Error("the live publisher's Envoy settings are disabled");
  if (live.scenario.variant === AUTH_VARIANTS.brokerRecovers401) {
    if (settings.credential === undefined) throw new Error("the broker case has no credential");
    // Trade using the actual credential without presenting it to the listener, then end it.
    // Its first product-owned HTTP attempt must expose the listener's coded refusal to the teller.
    await settings.credential.headers(
      "POST",
      `${settings.url}/v1/messages/publish`,
      live.active.sourceSessionId
    );
    expect(await endBrokerTokens(live, live.active.sourceSessionId)).toBe(1);
  }
  return settings;
}

async function expectAuthResult(live: LiveRun, view: Observation) {
  const trades = await brokerTrades(live, live.active.sourceSessionId);
  switch (live.scenario.variant) {
    case AUTH_VARIANTS.brokerRecovers401:
      expectBrokerRecovered401(view, trades);
      break;
    case AUTH_VARIANTS.brokerRecovers429:
      expectBrokerWaited429(view, trades);
      break;
    case AUTH_VARIANTS.brokerFinal403:
      expect(view.sends.map((send) => send.status)).toEqual([403]);
      expect(view.sends[0]?.code).toBe("capability");
      expect(trades.map((trade) => trade.ended)).toEqual([false]);
      expect(view.stored).toEqual([]);
      expect(view.delivered).toEqual([]);
      break;
    default:
      expectPlainFinal401(view, trades);
  }
}

const recovers = (live: LiveRun) =>
  live.scenario.variant === AUTH_VARIANTS.brokerRecovers401 ||
  live.scenario.variant === AUTH_VARIANTS.brokerRecovers429;

test("the real listener decides each role publisher live row", () =>
  runRolePublisherRow("stall-teller", () => {
    const stopped = new AbortController();
    const logs: LogLine<"debug" | "info" | "warn">[] = [];
    const notices: { atMs: number; input: PublishInput }[] = [];
    const httpAttempts: { atMs: number; status: number }[] = [];
    const waits: { atMs: number; ms: number; endedAtMs?: number }[] = [];
    const pending: Promise<void>[] = [];
    const records: { customType: string; data: unknown }[] = [];
    return {
      evidence: () => ({ notices, httpAttempts, waits, logs, records }),
      cleanup: async () => {
        stopped.abort();
        await Promise.allSettled(pending);
        forgetBrokerClients();
      },
      run: async (live) => {
        const { row, active, observed } = live;
        const settings = await settingsFor(live);
        const factory = createStallPublisher({
          loadSettings: async () => settings,
          fetch: async (input, init) => {
            const atMs = Date.now();
            const response = await fetch(input, init);
            httpAttempts.push({ atMs, status: response.status });
            return response;
          },
        });
        const claim = claimFor(live);
        const call = callOf({
          toolCallId: `role-publish-${active.id}`,
          input: { command: "the live publisher proof keeps this call open" },
          startedAt: active.nowMs - 65 * MINUTE,
        });
        const evidence = evidenceOf({ call });
        const teller = createStallTeller({
          now: Date.now,
          session: () => ({
            kind: "phase-worker",
            role: "implementer",
            tree: claim.tree,
            issue: claim.issue,
          }),
          claim: () => claim,
          project: "legion",
          readOwed: async () => ({
            owes: true,
            work: "the live publisher proof",
            architect: active.role,
          }),
          publisher: async (guard) => {
            const publish = await factory(guard);
            if (publish === undefined) throw new Error("the real notice factory is disabled");
            return async (input) => {
              notices.push({ atMs: Date.now(), input });
              return publish(input);
            };
          },
          appendEntry: (customType, data) => records.push({ customType, data }),
          openCalls: () => [call],
          log: {
            debug: (message, context) => logs.push({ level: "debug", message, context }),
            info: (message, context) => logs.push({ level: "info", message, context }),
            warn: (message, context) => logs.push({ level: "warn", message, context }),
          },
          sleep: (ms) => {
            const wait: { atMs: number; ms: number; endedAtMs?: number } = { atMs: Date.now(), ms };
            waits.push(wait);
            const sleeping = (async () => {
              await sleep(ms, undefined, { signal: stopped.signal });
              await until("the product's full resend delay", () => Date.now() >= wait.atMs + ms);
              wait.endedAtMs = Date.now();
            })();
            pending.push(sleeping);
            return sleeping;
          },
        });
        expect(await teller.tellOverdue(evidence)).toEqual({
          evidenceWritten: true,
          ownerTold: false,
        });
        const initial = await observed();
        expect(initial.sends).toHaveLength(1);
        expectFirstSendAnswered(live, initial);
        const stored = row === "a" || row === "d" || (row === AUTH_ROW && recovers(live));
        if (row === "a") await releaseStalledPublish(live, initial);
        if (row === "e") {
          expectKeptFirstSend(live, initial);
          expect(logs.filter((line) => line.message === keptLine)).toHaveLength(1);
          await releaseCase(live);
        } else if (!stored) {
          if (row !== AUTH_ROW) expectFinalRefusal(live, STREAM_REFUSED_CODE);
          expect(logs.filter((line) => line.message === refusedLine)).toHaveLength(1);
          expect(waits).toHaveLength(0);
        }
        if (stored) {
          // A final-classification mutant fails here before an unbounded delivery wait.
          expect(waits.length).toBeGreaterThan(0);
          expect(logs.filter((line) => line.message === refusedLine)).toHaveLength(0);
        }
        if (stored || row === "e") {
          await awaitDelivered(live);
          await until(
            "the teller records its stored outcome",
            async () => (await teller.tellOverdue(evidence)).ownerTold === stored
          );
          expectOneCopyDelivered(await observed(), holderOf(live));
        } else {
          expect((await teller.tellOverdue(evidence)).ownerTold).toBe(false);
        }
        const final = await observed();
        expectOneKey(live, final, notices, httpAttempts);
        for (const notice of notices) expect(notice.input).toEqual(notices[0]?.input);
        if (row === AUTH_ROW) {
          expectAuthFirstSend(live, initial);
          await expectAuthResult(live, final);
        } else if (row === "d") {
          expect(final.sends.map((send) => send.status)).toEqual([429, 429, 429, 429, 429, 200]);
          expect(waits).toHaveLength(5);
          for (let i = 0; i < 5; i += 1) {
            const send = final.sends[i];
            const next = final.sends[i + 1];
            const wait = waits[i];
            if (!send || !next || !wait)
              throw new Error("a rate refusal has no following wait/send");
            expect(send.code).toBe("sender_rate_limited");
            expect(wait.ms).toBe(send.retryAfterSeconds * 1_000);
            expect(wait.endedAtMs).toBeGreaterThanOrEqual(wait.atMs + wait.ms);
            expect(next.atMs).toBeGreaterThanOrEqual(send.atMs + wait.ms);
          }
        } else if (row === "a") {
          expect(final.sends.length).toBeGreaterThanOrEqual(2);
          expect(final.sends.at(-1)?.status).toBe(200);
          expect(final.kept).toHaveLength(0);
          expect(
            logs.filter(
              (line) =>
                line.message ===
                "legion: the owner was told late about this session's stuck tool call"
            )
          ).toHaveLength(1);
        } else if (row === "e") {
          expect(final.sends).toHaveLength(1);
          expect(waits).toHaveLength(0);
        } else if (row === "b" || row === "c") {
          expect(final.sends).toHaveLength(1);
          expect(final.stored).toHaveLength(0);
          expect(final.delivered).toHaveLength(0);
          expect(final.kept).toHaveLength(0);
          const refused = logs.filter((line) => line.message === refusedLine);
          expect(refused).toHaveLength(1);
          expect(refused[0]?.level).toBe("warn");
          expect(refused[0]?.context?.attempt).toBe(1);
        }
        return final;
      },
    };
  }));

test("the real listener decides the Oh My Pi reminder auth row", () =>
  runRolePublisherRow("omp-reminder", () => {
    const logs: LogLine<"debug" | "warn" | "error">[] = [];
    const notices: { atMs: number; input: PublishInput }[] = [];
    const attempts: { atMs: number; status: number }[] = [];
    const entries: PhaseStallEntry[] = [];
    const workerReminders: number[] = [];
    const timers: { callback: () => void | Promise<void>; delayMs: number }[] = [];
    return {
      evidence: () => ({ logs, notices, attempts, entries, workerReminders }),
      cleanup: async () => {
        forgetBrokerClients();
      },
      run: async (live) => {
        expect(live.row).toBe(AUTH_ROW);
        const settings = await settingsFor(live);
        const recordingFetch: EnvoyFetch = async (input, init) => {
          const atMs = Date.now();
          const response = await fetch(input, init);
          attempts.push({ atMs, status: response.status });
          return response;
        };
        const factory = createNoticePublisher({
          loadSettings: async () => settings,
          fetch: recordingFetch,
        });
        const claim = claimFor(live);
        const reminder = createPhaseReminder({
          claim: () => claim,
          project: "legion",
          now: Date.now,
          readOwed: async () => ({
            owes: true,
            work: "the live publisher proof",
            architect: live.active.role,
          }),
          publisher: async () => {
            const publish = await factory();
            if (publish === undefined) throw new Error("the host's notice publisher is disabled");
            return async (input) => {
              notices.push({ atMs: Date.now(), input });
              return publish(input);
            };
          },
          sendReminder: () => {
            workerReminders.push(Date.now());
            reminder.turnStarted();
          },
          armTimer: (callback, delayMs) => timers.push({ callback, delayMs }),
          saveEntry: (entry) => entries.push(entry),
          wakeChanged: () => {},
          limits: { ...DEFAULT_STALL_LIMITS, architectAfter: 1, reminderMs: 100 },
          log: {
            debug: (message, context) => logs.push({ level: "debug", message, context }),
            warn: (message, context) => logs.push({ level: "warn", message, context }),
            error: (message, context) => logs.push({ level: "error", message, context }),
          },
        });
        const turn = {
          kind: "settle",
          lastAssistantText: "The live proof still owes work.",
        } as const;
        const next = async () => {
          await reminder.settle(turn);
          const timer = timers.shift();
          if (!timer) throw new Error("the product armed no reminder");
          await sleep(timer.delayMs);
          await timer.callback();
        };
        expect(typeof (await reminder.settle(turn))).toBe("string");
        expect(reminder.continuationDropped()).toBe(true);
        const firstTimer = timers.shift();
        if (!firstTimer) throw new Error("the dropped continuation armed no timer");
        await sleep(firstTimer.delayMs);
        await firstTimer.callback();
        const initial = await live.observed();
        expect(initial.sends).toHaveLength(1);
        expectAuthFirstSend(live, initial);
        if (recovers(live)) {
          expect(logs.filter((line) => line.level === "error")).toHaveLength(0);
          expect(entries.at(-1)?.reported).toBe(false);
          await until("a permitted reminder stores its notice", async () => {
            await next();
            if (live.scenario.variant === AUTH_VARIANTS.brokerRecovers429) {
              for (const notice of notices.slice(1))
                expect(notice.atMs).toBeGreaterThanOrEqual(
                  (initial.sends[0]?.atMs ?? 0) + Number(initial.sends[0]?.retryAfterHeader) * 1_000
                );
            }
            return entries.at(-1)?.reported === true;
          });
          await awaitDelivered(live);
          expectOneCopyDelivered(await live.observed(), holderOf(live));
        } else {
          expect(logs.filter((line) => line.message === reminderRefused)).toHaveLength(1);
        }
        const sent = notices.length;
        await next();
        expect(notices).toHaveLength(sent);
        expect(workerReminders.length).toBeGreaterThan(1);
        const final = await live.observed();
        expectOneKey(live, final, notices, attempts);
        await expectAuthResult(live, final);
        return final;
      },
    };
  }));
