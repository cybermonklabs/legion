import { afterEach, expect, jest, test } from "bun:test";
import { CLAIM_CONTACT_PERIOD_MS, CLAIM_CONTACT_TIMEOUT_MS } from "@legion/contracts/daemon-wait";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { type ClaimContactClock, startClaimContact } from "./claim-contact";
import { createLegionDaemonClient } from "./daemon-client";

const PLUGIN_CONTRACT = 275;
const IDENTITY = {
  claimToken: "legion-legion-legion-208-implementer",
  sessionId: "ses_contact_worker",
  secret: fixtureSecret("contact"),
} as const;

afterEach(() => {
  jest.useRealTimers();
});

test("R1 claim contact sends lease-marked owed reads every 30 seconds without starting reminders", async () => {
  useRowGuard(5_000);
  const requests: { readonly path: string; readonly body: unknown; readonly at: number }[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const path = new URL(request.url).pathname;
      const body = await request.json();
      requests.push({ path, body, at: Date.now() });
      return Response.json({ owes: true, work: "the implementing phase of LEGION-208" });
    },
  });
  const rawClient = createLegionDaemonClient(String(server.url), {
    pluginContract: PLUGIN_CONTRACT,
  });
  let settled = 0;
  const client = {
    owed: (...args: Parameters<typeof rawClient.owed>) =>
      rawClient.owed(...args).finally(() => {
        settled += 1;
      }),
  };
  jest.useFakeTimers();
  const startedAt = Date.now();
  const schedule = startClaimContact({ client, identity: IDENTITY });
  try {
    expect(requests).toEqual([]);
    jest.advanceTimersByTime(CLAIM_CONTACT_PERIOD_MS - 1);
    await turn();
    expect(requests).toEqual([]);

    jest.advanceTimersByTime(1);
    await turnsUntil("the first scheduled contact read", () => requests.length >= 1);
    expect(requests).toEqual([
      {
        path: "/legion/v1/claims/owed",
        at: startedAt + CLAIM_CONTACT_PERIOD_MS,
        body: { ...IDENTITY, lease: true },
      },
    ]);

    await turnsUntil("the first scheduled contact read to settle", () => settled >= 1);
    await turn();
    jest.advanceTimersByTime(CLAIM_CONTACT_PERIOD_MS);
    await turnsUntil("the second scheduled contact read", () => requests.length >= 2);
    expect(requests.map(({ at }) => at - startedAt)).toEqual([
      CLAIM_CONTACT_PERIOD_MS,
      CLAIM_CONTACT_PERIOD_MS * 2,
    ]);
  } finally {
    schedule.stop();
    jest.useRealTimers();
    server.stop(true);
  }
}, 5_000);

test("R1 claim contact aborts an unanswered read after 5 seconds with no retry burst", async () => {
  useRowGuard(5_000);
  const signals: AbortSignal[] = [];
  const asked = Promise.withResolvers<void>();
  let calls = 0;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: PLUGIN_CONTRACT,
    fetch: (async (_input, init) => {
      calls += 1;
      if (init?.signal != null) signals.push(init.signal);
      if (calls === 1) {
        asked.resolve();
        const pending = Promise.withResolvers<Response>();
        init?.signal?.addEventListener(
          "abort",
          () => pending.reject(init.signal?.reason ?? new Error("aborted")),
          { once: true }
        );
        return await pending.promise;
      }
      return Response.json({ owes: false, work: "" });
    }) as typeof fetch,
  });
  jest.useFakeTimers();
  const schedule = startClaimContact({ client, identity: IDENTITY });
  try {
    jest.advanceTimersByTime(CLAIM_CONTACT_PERIOD_MS);
    await turnsUntil("the unanswered contact read to start", () => calls === 1);
    await asked.promise;

    jest.advanceTimersByTime(CLAIM_CONTACT_TIMEOUT_MS - 1);
    await turn();
    expect(signals[0]?.aborted).toBe(false);
    expect(calls).toBe(1);

    jest.advanceTimersByTime(1);
    await turn();
    expect(signals[0]?.aborted).toBe(true);
    expect(calls).toBe(1);

    // No immediate retry loop runs between the 5-second timeout and the next 30-second tick.
    jest.advanceTimersByTime(CLAIM_CONTACT_PERIOD_MS - CLAIM_CONTACT_TIMEOUT_MS - 1);
    await turn();
    expect(calls).toBe(1);

    jest.advanceTimersByTime(1);
    await turnsUntil("the next scheduled contact read after timeout", () => calls === 2);
    expect(calls).toBe(2);
    expect(signals[1]?.aborted).toBe(false);
  } finally {
    schedule.stop();
    jest.useRealTimers();
  }
}, 5_000);

test("R1 claim contact permits only one request in flight and does not burst after slow settlement", async () => {
  useRowGuard(5_000);
  const first = Promise.withResolvers<{ owes: boolean; work: string }>();
  let calls = 0;
  const timers = new Map<number, { readonly callback: () => void; readonly delayMs: number }>();
  let nextId = 0;
  const clock: ClaimContactClock = {
    setTimeout: (callback, delayMs) => {
      const id = ++nextId;
      timers.set(id, { callback, delayMs });
      return id;
    },
    clearTimeout: (timer) => {
      timers.delete(timer as number);
    },
  };
  const fireNext = (expectedDelayMs: number): void => {
    const match = [...timers.entries()].find(([, entry]) => entry.delayMs === expectedDelayMs);
    if (match === undefined) {
      throw new Error(`no timer armed for ${expectedDelayMs}ms`);
    }
    timers.delete(match[0]);
    match[1].callback();
  };
  const schedule = startClaimContact({
    client: {
      owed: async () => {
        calls += 1;
        if (calls === 1) return first.promise;
        return { owes: false, work: "" };
      },
    },
    identity: IDENTITY,
    clock,
  });
  try {
    fireNext(CLAIM_CONTACT_PERIOD_MS);
    expect(calls).toBe(1);

    // Even if the peer ignores abort and stays open across multiple ticks, no second request starts.
    fireNext(CLAIM_CONTACT_TIMEOUT_MS);
    fireNext(CLAIM_CONTACT_PERIOD_MS);
    fireNext(CLAIM_CONTACT_PERIOD_MS);
    await turn();
    expect(calls).toBe(1);

    // Settling the stuck call does not trigger a catch-up burst for skipped ticks.
    first.resolve({ owes: false, work: "" });
    await turn();
    expect(calls).toBe(1);

    fireNext(CLAIM_CONTACT_PERIOD_MS);
    await turn();
    expect(calls).toBe(2);
  } finally {
    schedule.stop();
  }
}, 5_000);

test("R1 claim contact absorbs refusals and transport errors without immediate retry", async () => {
  useRowGuard(5_000);
  let calls = 0;
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () => {
      calls += 1;
      if (calls === 1) return Response.json({ error: "proxy restarting" }, { status: 503 });
      return Response.json({ owes: false, work: "" });
    },
  });
  const rawClient = createLegionDaemonClient(String(server.url), {
    pluginContract: PLUGIN_CONTRACT,
  });
  let settled = 0;
  const client = {
    owed: (...args: Parameters<typeof rawClient.owed>) =>
      rawClient.owed(...args).finally(() => {
        settled += 1;
      }),
  };
  jest.useFakeTimers();
  const schedule = startClaimContact({ client, identity: IDENTITY });
  try {
    jest.advanceTimersByTime(CLAIM_CONTACT_PERIOD_MS);
    await turnsUntil("the failing contact read to settle", () => calls === 1 && settled >= 1);
    await turn();

    jest.advanceTimersByTime(CLAIM_CONTACT_PERIOD_MS - 1);
    await turn();
    expect(calls).toBe(1);

    jest.advanceTimersByTime(1);
    await turnsUntil("the next scheduled contact read after failure", () => calls === 2);
    expect(calls).toBe(2);
  } finally {
    schedule.stop();
    jest.useRealTimers();
    server.stop(true);
  }
}, 5_000);

test("R1 claim contact stop and lifetime signal abort in-flight work and invalidate stale callbacks", async () => {
  useRowGuard(5_000);
  const alreadyAborted = new AbortController();
  alreadyAborted.abort();
  let abortedCalls = 0;
  const noop = startClaimContact({
    client: {
      owed: async () => {
        abortedCalls += 1;
        return { owes: false, work: "" };
      },
    },
    identity: IDENTITY,
    signal: alreadyAborted.signal,
  });
  noop.stop();
  expect(abortedCalls).toBe(0);

  const lifetime = new AbortController();
  const captured: (() => void)[] = [];
  const cleared: unknown[] = [];
  let nextId = 0;
  const clock: ClaimContactClock = {
    setTimeout: (callback) => {
      captured.push(callback);
      return ++nextId;
    },
    clearTimeout: (timer) => {
      cleared.push(timer);
    },
  };
  let inFlightSignal: AbortSignal | undefined;
  let calls = 0;
  const schedule = startClaimContact({
    client: {
      owed: (_input, options) => {
        calls += 1;
        inFlightSignal = options?.signal;
        return Promise.withResolvers<{ owes: boolean; work: string }>().promise;
      },
    },
    identity: IDENTITY,
    signal: lifetime.signal,
    clock,
  });
  const initialTick = captured[0];
  expect(initialTick).toBeDefined();
  initialTick?.();
  expect(calls).toBe(1);
  expect(inFlightSignal?.aborted).toBe(false);

  const nextTick = captured[1];
  lifetime.abort();
  expect(inFlightSignal?.aborted).toBe(true);
  expect(cleared.length).toBeGreaterThanOrEqual(2);

  // Even if an old timer callback still runs after teardown, it starts no new request.
  nextTick?.();
  await turn();
  expect(calls).toBe(1);
  schedule.stop();
}, 5_000);
