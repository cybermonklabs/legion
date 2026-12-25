import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { until } from "./wait";

export interface LiveCase {
  readonly row: string;
  readonly variant: string;
  readonly expectedStatus: number;
  readonly expectedCode: string;
}

export interface Begun {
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

export interface Observation {
  readonly sends: {
    readonly key: string;
    readonly topic: string;
    readonly sourceSessionId: string;
    readonly status: number;
    readonly code: string;
    readonly body: string;
    readonly atMs: number;
    readonly retryAfterSeconds: number;
    readonly retryAfterHeader: string;
    readonly hasCredential: boolean;
    readonly sameAsPrevious: boolean;
    readonly matchesTrade: boolean;
    readonly matchesLatestTrade: boolean;
    readonly tradeEnded: boolean;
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

export interface LogLine<Level extends string> {
  readonly level: Level;
  readonly message: string;
  readonly context?: Record<string, unknown> | undefined;
}

export type Control = <T>(path: string, body?: { readonly [field: string]: string }) => Promise<T>;

function controlAt(controlUrl: string): Control {
  return async <T>(path: string, body?: { readonly [field: string]: string }): Promise<T> => {
    const response = await fetch(new URL(path, controlUrl), {
      method: body === undefined ? "GET" : "POST",
      headers: { "Content-Type": "application/json" },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const text = await response.text();
    if (!response.ok) throw new Error(`${path}: control returned ${response.status}: ${text}`);
    return JSON.parse(text) as T;
  };
}

export interface LiveRun {
  readonly row: string;
  readonly scenario: LiveCase;
  readonly active: Begun;
  readonly control: Control;
  readonly observed: () => Promise<Observation>;
}

export function publisherClaim({ active }: LiveRun) {
  return {
    sessionID: active.sourceSessionId,
    tree: "LEGION-9001",
    issue: "LEGION-9001",
    role: "implementer" as const,
    claimToken: "legion-legion-legion-9001-implementer",
    generation: 1,
    secret: randomUUID(),
  };
}

export interface PublisherCase {
  readonly run: (live: LiveRun) => Promise<Observation>;
  readonly evidence: () => Record<string, unknown>;
  readonly cleanup?: () => Promise<void>;
}

export async function runRolePublisherRow(
  publisher: string,
  caseFor: () => PublisherCase
): Promise<void> {
  const row = process.env["ROLE_PUBLISH_ROW"];
  const controlUrl = process.env["ROLE_PUBLISH_CONTROL_URL"];
  if (row === undefined || !["a", "b", "c", "d", "e", AUTH_ROW].includes(row)) {
    throw new Error("ROLE_PUBLISH_ROW must be a, b, c, d, e or f");
  }
  if (process.env["ROLE_PUBLISH_AUTH_ONLY"] && row !== AUTH_ROW) {
    throw new Error(`this run is --auth-only, which drives row ${AUTH_ROW} alone, not row ${row}`);
  }
  if (!controlUrl) throw new Error("ROLE_PUBLISH_CONTROL_URL is required");
  const control = controlAt(controlUrl);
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
  if (row === AUTH_ROW) {
    expect(cases.map((item) => item.variant)).toEqual(Object.values(AUTH_VARIANTS));
  }

  for (const scenario of cases) {
    const context = `row=${row} publisher=${publisher} variant=${scenario.variant}`;
    const publisherCase = caseFor();
    let begun: Begun | undefined;
    let finished = false;
    let failure: Error | undefined;
    try {
      expect(scenario.row).toBe(row);
      begun = await control<Begun>("/begin", { row, variant: scenario.variant, publisher });
      const active = begun;
      expect(active.id.length).toBeGreaterThan(0);
      expect(active.sourceSessionId.length).toBeGreaterThan(0);
      expect(active.topic).toBe(`notifications.role.${active.role}`);
      expect(active.expectedStatus).toBe(scenario.expectedStatus);
      expect(active.expectedCode).toBe(scenario.expectedCode);
      const observed = () => control<Observation>(`/observed?id=${encodeURIComponent(active.id)}`);
      const final = await publisherCase.run({ row, scenario, active, control, observed });
      const snapshot = await control<Observation>("/finish", { id: active.id });
      finished = true;
      expect(snapshot.finished).toBe(true);
      expect(snapshot.sends).toEqual(final.sends);
      expect(snapshot.stored).toEqual(final.stored);
      expect(snapshot.delivered).toEqual(final.delivered);
      console.log(
        `PUBLISHERS evidence ${context} ${JSON.stringify({ observation: snapshot, ...publisherCase.evidence() })}`
      );
    } catch (error) {
      failure = new Error(`${context}: ${error instanceof Error ? error.stack : String(error)}`, {
        cause: error,
      });
    } finally {
      await publisherCase.cleanup?.();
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
}

export function expectFirstSendAnswered({ row, scenario }: LiveRun, initial: Observation): void {
  if (row === "b" || row === "c" || row === "d" || row === AUTH_ROW) {
    expect(initial.sends[0]?.status).toBe(scenario.expectedStatus);
    expect(initial.sends[0]?.code).toBe(scenario.expectedCode);
  }
}

export async function releaseCase({ control, active }: LiveRun): Promise<void> {
  expect(await control<{ released: boolean }>("/release", { id: active.id })).toEqual({
    released: true,
  });
}

export async function releaseStalledPublish(live: LiveRun, initial: Observation): Promise<void> {
  expect(initial.sends[0]?.status).toBeGreaterThanOrEqual(500);
  expect(initial.sends[0]?.status).toBeLessThan(600);
  expect(initial.stalledPublishes).toBeGreaterThan(0);
  await releaseCase(live);
}

export function expectFinalRefusal({ row, scenario }: LiveRun, streamRefusedCode: string): void {
  expect(scenario.expectedStatus).toBeGreaterThanOrEqual(400);
  expect(scenario.expectedStatus).toBeLessThan(500);
  expect(scenario.expectedStatus).not.toBe(404);
  expect(scenario.expectedStatus).not.toBe(408);
  expect(scenario.expectedStatus === 429 && scenario.expectedCode === "sender_rate_limited").toBe(
    false
  );
  if (row === "b") {
    expect(scenario.expectedStatus).toBe(409);
    expect(scenario.expectedCode).toBe(streamRefusedCode);
  }
}

export function expectKeptFirstSend({ scenario }: LiveRun, initial: Observation): void {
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
}

export function holderOf({ row, active }: LiveRun): string {
  return row === "e" ? active.nextHolderSessionId : active.holderSessionId;
}

export async function awaitDelivered({ observed }: LiveRun): Promise<void> {
  await until("one notice reaches the holder's durable consumer", async () => {
    const view = await observed();
    return view.stored.length > 0 && view.delivered.length > 0;
  });
}

export function expectOneCopyDelivered(view: Observation, holder: string): void {
  expect(view.stored).toHaveLength(1);
  expect(view.delivered).toHaveLength(1);
  expect(view.delivered[0]?.sessionId).toBe(holder);
  expect(view.stored[0]?.subject).toBe(`notifications.agent.${holder}`);
  expect(view.stored[0]?.eventId).toBe(view.delivered[0]?.eventId);
}

export function expectOneKey(
  { active }: LiveRun,
  final: Observation,
  publishes: readonly { readonly input: { readonly idempotencyKey?: string | undefined } }[],
  httpAttempts: readonly { readonly status: number }[]
): string {
  expect(final.sends.length).toBe(publishes.length);
  expect(final.sends.length).toBe(httpAttempts.length);
  const key = publishes[0]?.input.idempotencyKey;
  if (typeof key !== "string" || key.length === 0) {
    throw new Error("the publisher sent no nonempty idempotency key");
  }
  for (const [index, send] of final.sends.entries()) {
    expect(send.key).toBe(key);
    expect(send.topic).toBe(active.topic);
    expect(send.sourceSessionId).toBe(active.sourceSessionId);
    expect<number | undefined>(send.status).toBe(httpAttempts[index]?.status);
  }
  const publishKey = `publish.${key}`;
  for (const frame of [...final.stored, ...final.kept, ...final.delivered]) {
    expect([publishKey, `envoy.role.forward.${publishKey}`]).toContain(frame.key);
    expect(frame.eventId.length).toBeGreaterThan(0);
  }
  return key;
}

export const AUTH_ROW = "f";

export const AUTH_VARIANTS = {
  brokerRecovers401: "broker-401-recovers",
  brokerRecovers429: "broker-429-recovers",
  fixedFinal401: "fixed-401-final",
  absentFinal401: "absent-401-final",
  brokerFinal403: "broker-403-final",
} as const;

export function authRecovers({ scenario }: LiveRun): boolean {
  return (
    scenario.variant === AUTH_VARIANTS.brokerRecovers401 ||
    scenario.variant === AUTH_VARIANTS.brokerRecovers429
  );
}

export async function prepareBroker401(
  live: LiveRun,
  settings: {
    readonly url: string;
    readonly credential:
      | { headers(method: string, url: string, session?: string): unknown }
      | undefined;
  }
): Promise<void> {
  if (live.scenario.variant !== AUTH_VARIANTS.brokerRecovers401) return;
  if (settings.credential === undefined) throw new Error("the broker case has no credential");
  await settings.credential.headers(
    "POST",
    `${settings.url}/v1/messages/publish`,
    live.active.sourceSessionId
  );
  expect(await endBrokerTokens(live, live.active.sourceSessionId)).toBe(1);
}

export interface Trade {
  readonly ended: boolean;
}

export function authEnvironment(
  { active, scenario }: LiveRun,
  directory: string
): Record<string, string> {
  const env: Record<string, string> = { HOME: directory, ENVOY_URL: active.listenerUrl };
  switch (scenario.variant) {
    case AUTH_VARIANTS.brokerRecovers401:
    case AUTH_VARIANTS.brokerRecovers429:
    case AUTH_VARIANTS.brokerFinal403: {
      const token = path.join(directory, "projected-token");
      writeFileSync(token, `projected-${randomUUID()}\n`);
      env["AGENT_SECRETS_URL"] = active.listenerUrl;
      env["AGENT_SECRETS_MACHINE_IDENTITY"] = "kubernetes";
      env["AGENT_SECRETS_MACHINE_TOKEN_FILE"] = token;
      break;
    }
    case AUTH_VARIANTS.fixedFinal401:
      env["ENVOY_TOKEN"] = `not-the-listeners-bearer-${randomUUID()}`;
      break;
    case AUTH_VARIANTS.absentFinal401:
      break;
    default:
      throw new Error(`row ${AUTH_ROW} has no variant ${scenario.variant}`);
  }
  return env;
}

export async function brokerTrades({ control }: LiveRun, session: string): Promise<Trade[]> {
  const { trades } = await control<{ readonly trades: Trade[] }>(
    `/trades?session=${encodeURIComponent(session)}`
  );
  return trades;
}

export async function endBrokerTokens(
  { control, active }: LiveRun,
  session: string
): Promise<number> {
  const { ended } = await control<{ readonly ended: number }>("/revoke", {
    id: active.id,
    session,
  });
  return ended;
}

export function expectAuthFirstSend({ scenario }: LiveRun, initial: Observation): void {
  const first = initial.sends[0];
  expect(first?.status).toBe(scenario.expectedStatus);
  expect(first?.code).toBe(scenario.expectedCode);
  if (scenario.variant === AUTH_VARIANTS.brokerRecovers429) {
    expect(Number.isInteger(Number(first?.retryAfterHeader))).toBe(true);
    expect(Number(first?.retryAfterHeader)).toBeGreaterThanOrEqual(1);
  }
}

export function expectBrokerRecovered401(final: Observation, trades: readonly Trade[]): void {
  expect(final.sends.map((send) => send.status)).toEqual([401, 200]);
  expect(final.sends[0]?.code).toBe("BROKER_TOKEN_NOT_ACTIVE");
  expect(trades.map((trade) => trade.ended)).toEqual([true, false]);
  expect(final.sends[0]).toMatchObject({
    hasCredential: true,
    matchesTrade: true,
    tradeEnded: true,
  });
  expect(final.sends[1]).toMatchObject({
    sameAsPrevious: false,
    matchesLatestTrade: true,
    tradeEnded: false,
  });
}

export function expectBrokerWaited429(final: Observation, trades: readonly Trade[]): void {
  expect(final.sends.map((send) => send.status)).toEqual([429, 200]);
  const seconds = Number(final.sends[0]?.retryAfterHeader);
  expect(Number.isInteger(seconds)).toBe(true);
  expect(seconds).toBeGreaterThanOrEqual(1);
  expect(final.sends[1]?.atMs).toBeGreaterThanOrEqual(
    (final.sends[0]?.atMs ?? 0) + seconds * 1_000
  );
  expect(trades).toHaveLength(1);
  expect(trades[0]?.ended).toBe(false);
  expect(final.sends[0]).toMatchObject({ matchesLatestTrade: true, tradeEnded: false });
  expect(final.sends[1]).toMatchObject({
    sameAsPrevious: true,
    matchesLatestTrade: true,
    tradeEnded: false,
  });
}

export function expectPlainFinal401(final: Observation, trades: readonly Trade[]): void {
  expect(final.sends).toHaveLength(1);
  expect(final.sends[0]?.status).toBe(401);
  expect(final.sends[0]?.code).toBe("");
  expect(trades).toHaveLength(0);
  expect(final.stored).toHaveLength(0);
  expect(final.kept).toHaveLength(0);
  expect(final.delivered).toHaveLength(0);
}

export async function expectAuthResult(live: LiveRun, view: Observation): Promise<void> {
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
