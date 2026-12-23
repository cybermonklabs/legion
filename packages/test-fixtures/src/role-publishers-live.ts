// The half of the Bun live drivers of the role publisher rows that all drivers share: pi-legion's
// stall teller and Oh My Pi phase reminder, pi-shared's phase reminder and claude-envoy's channel
// server reminder, each driven by its package's `scripts/role-publishers-live.e2e.ts`, which
// `scripts/e2e/role-publishers-retry.sh` runs against a real listener. The control service the rig
// runs (`TestRolePublishersLive`'s, `packages/daemon/internal/daemon/role_publishers_live_test.go`)
// lists a row's cases, begins each one against the listener, and answers what the listener stored,
// kept and delivered in it. It is also the rig's secrets broker, which row f's publishers trade at.
//
// This module holds that service's client and answers, the loop over a row's cases with each
// case's evidence line, pass line and cleanup, and the checks the publishers make of the same
// answer. How a publisher is built, driven and judged stays its driver's. The rig reads each case's
// pass line, so the words of every line here are the rig's contract.
import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { until } from "./wait";

/** One case of a row, as the control service lists it. */
export interface LiveCase {
  readonly row: string;
  readonly variant: string;
  readonly expectedStatus: number;
  readonly expectedCode: string;
}

/** A case the control service has begun: the listener, the role topic and the sessions it set up,
 * the service's clock, and the answer the case expects of the listener's first send. */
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

/** What the control service saw of one case: each send the listener answered, and each frame it
 * stored, kept and delivered. */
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

/** One line a publisher logged, at one of its `Level`s. */
export interface LogLine<Level extends string> {
  readonly level: Level;
  readonly message: string;
  readonly context?: Record<string, unknown> | undefined;
}

/** The control service's client: a GET of `path`, or a POST of `body` as JSON, answered with the
 * JSON the service returned. Any other status than a 2xx fails, naming the path, the status and
 * the body. */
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

/** One case as its driver runs it: the row, the case as listed and as begun, the control service,
 * and what the service has observed of the case so far. */
export interface LiveRun {
  readonly row: string;
  readonly scenario: LiveCase;
  readonly active: Begun;
  readonly control: Control;
  readonly observed: () => Promise<Observation>;
}

/** The worker claim each live publisher acts for, under the source session the case began. */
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

/** What a driver gives each case. `run` is its checks, once the case is begun, and answers the
 * case's last observation, which the service's snapshot at the case's end must repeat. `evidence`
 * is what the case's evidence line names beside that snapshot, in its order. `cleanup` ends what
 * the case left running, passed or failed, before a case whose checks did not reach its end is
 * finished. */
export interface PublisherCase {
  readonly run: (live: LiveRun) => Promise<Observation>;
  readonly evidence: () => Record<string, unknown>;
  readonly cleanup?: () => Promise<void>;
}

/**
 * Runs every case `publisher` has in the row `ROLE_PUBLISH_ROW` names, against the control service
 * at `ROLE_PUBLISH_CONTROL_URL`, one after another: `caseFor` gives each case its own state. Each
 * case is begun, run, and finished, and a case that failed is finished all the same. A case that
 * passes prints its evidence line and then its pass line,
 * `PUBLISHERS row=<row> publisher=<publisher> variant=<variant> PASS`, which the rig counts; the
 * first case that fails throws, naming the row, the publisher and the variant.
 */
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

/** The listener's first send in the case is the answer the case expects, status and code, in the
 * rows of a refusal. Row a's rule is a 5xx, and row e's a 202 kept; the case's expected status and
 * code are exact only for the refusals of b, c, d and f. A 202's body names its reason as
 * kept_reason, so its code (code, else reason) is empty, and the case's expected code is that
 * reason. */
export function expectFirstSendAnswered({ row, scenario }: LiveRun, initial: Observation): void {
  if (row === "b" || row === "c" || row === "d" || row === AUTH_ROW) {
    expect(initial.sends[0]?.status).toBe(scenario.expectedStatus);
    expect(initial.sends[0]?.code).toBe(scenario.expectedCode);
  }
}

/** The control service's release of the case: the publish it stalled in row a, or the role's next
 * holder in row e, which claims the role the kept copy waits for. */
export async function releaseCase({ control, active }: LiveRun): Promise<void> {
  expect(await control<{ released: boolean }>("/release", { id: active.id })).toEqual({
    released: true,
  });
}

/** Row a: the listener answered the first send a 5xx because the control service stalled its
 * publish, which the service now releases, so the publisher's next send can be stored. */
export async function releaseStalledPublish(live: LiveRun, initial: Observation): Promise<void> {
  expect(initial.sends[0]?.status).toBeGreaterThanOrEqual(500);
  expect(initial.sends[0]?.status).toBeLessThan(600);
  expect(initial.stalledPublishes).toBeGreaterThan(0);
  await releaseCase(live);
}

/** Rows b and c: the case's answer is a 4xx that refuses the notice however often it is sent, so
 * neither the 404 of a role no live session holds, nor a 408, nor the 429 `sender_rate_limited`;
 * and row b's is the 409 of the stream that refuses it, whose code is `streamRefusedCode`
 * (`STREAM_REFUSED_CODE` of pi-shared's `legion-claim-core.ts`; a row of `legion-claim-core.test.ts`
 * reads the captured listener answer
 * `packages/daemon/internal/notify/testdata/publish/409-stream-refused.json`, whose code
 * `packages/daemon/internal/notify/notify_test.go` holds to `listenerwire.CodeStreamRefused`). */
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

/** Row e: the listener kept the first send for the role's next holder, a 202 whose body names the
 * case's reason as `kept_reason`, and has stored and delivered nothing yet. */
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

/** The session the case's notice reaches: in row e the role's next holder, since the holder the
 * case began with was not live, and the role's holder otherwise. */
export function holderOf({ row, active }: LiveRun): string {
  return row === "e" ? active.nextHolderSessionId : active.holderSessionId;
}

/** Waits until the listener has stored a copy of the case's notice and delivered one to a session's
 * durable consumer. */
export async function awaitDelivered({ observed }: LiveRun): Promise<void> {
  await until("one notice reaches the holder's durable consumer", async () => {
    const view = await observed();
    return view.stored.length > 0 && view.delivered.length > 0;
  });
}

/** One copy of the notice was stored, on `holder`'s own subject, and that copy was delivered to
 * `holder`. */
export function expectOneCopyDelivered(view: Observation, holder: string): void {
  expect(view.stored).toHaveLength(1);
  expect(view.delivered).toHaveLength(1);
  expect(view.delivered[0]?.sessionId).toBe(holder);
  expect(view.stored[0]?.subject).toBe(`notifications.agent.${holder}`);
  expect(view.stored[0]?.eventId).toBe(view.delivered[0]?.eventId);
}

/**
 * Every send the listener answered in the case is one publish of the notice under one idempotency
 * key, and answers that key: as many sends as the publisher made (`publishes`) and as its client
 * made HTTP attempts (`httpAttempts`), each of the case's topic and source session and answered
 * the status the client read; and every frame the listener stored, kept or delivered carries that
 * key. Answers the key.
 */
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
  // The listener keys a publish "publish.<idempotency key>" (api.go, publishHandler), and a role
  // forward of it RoleForwardDedupePrefix and that key (contracts.RoleForwardDedupeKey): the kept
  // copy carries the first, the stored and delivered forward the second.
  const publishKey = `publish.${key}`;
  for (const frame of [...final.stored, ...final.kept, ...final.delivered]) {
    expect([publishKey, `envoy.role.forward.${publishKey}`]).toContain(frame.key);
    expect(frame.eventId.length).toBeGreaterThan(0);
  }
  return key;
}

/** Row f, the auth row: each publisher built by its production constructor over a real credential. */
export const AUTH_ROW = "f";

/** The cases of row f, in the order the control service lists them: a broker token the broker ended
 * before its first use, the listener's empty introspection bucket, a bearer the listener does not
 * hold, and no credential. */
export const AUTH_VARIANTS = {
  brokerRecovers401: "broker-401-recovers",
  brokerRecovers429: "broker-429-recovers",
  fixedFinal401: "fixed-401-final",
  absentFinal401: "absent-401-final",
  brokerFinal403: "broker-403-final",
} as const;

/** Whether the auth case must recover on a later product-owned attempt. */
export function authRecovers({ scenario }: LiveRun): boolean {
  return (
    scenario.variant === AUTH_VARIANTS.brokerRecovers401 ||
    scenario.variant === AUTH_VARIANTS.brokerRecovers429
  );
}

/** Trades through the host-loaded credential without presenting it to the listener, then ends
 * that token. The first product-owned HTTP attempt must expose the listener's coded refusal. */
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

/** Token lifecycle facts in trade order. Credentials and their fingerprints never leave the broker. */
export interface Trade {
  readonly ended: boolean;
}

/**
 * The environment a production settings loader reads in an auth-row case, the way a pod's is: the
 * listener at `ENVOY_URL`, and the credential the case holds. The broker cases name the control
 * service as the secrets broker and give the pod identity (`AGENT_SECRETS_MACHINE_IDENTITY`) its
 * projected token in a file of `directory`'s; the fixed case holds a bearer the listener does not,
 * and the absent case holds nothing. `HOME` is `directory`, where a broker credential keeps its key.
 */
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

/** Every token the broker traded for `session`, oldest first. */
export async function brokerTrades({ control }: LiveRun, session: string): Promise<Trade[]> {
  const { trades } = await control<{ readonly trades: Trade[] }>(
    `/trades?session=${encodeURIComponent(session)}`
  );
  return trades;
}

/** The broker ends every token it traded for `session`, as a revoke does before the token lapses,
 * and says how many it ended: the next time the listener asks about one, it is not active. */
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

/** Row f's first send is the answer the case expects. The listener's 429 for too many access
 * tokens checked from one address names its wait in the `Retry-After` header alone: whole seconds
 * of at least one, and no `reason` the body names. */
export function expectAuthFirstSend({ scenario }: LiveRun, initial: Observation): void {
  const first = initial.sends[0];
  expect(first?.status).toBe(scenario.expectedStatus);
  expect(first?.code).toBe(scenario.expectedCode);
  if (scenario.variant === AUTH_VARIANTS.brokerRecovers429) {
    expect(Number.isInteger(Number(first?.retryAfterHeader))).toBe(true);
    expect(Number(first?.retryAfterHeader)).toBeGreaterThanOrEqual(1);
  }
}

/** An ended presentation is replaced by a fresh broker trade, with no hidden HTTP resend. */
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

/** The broker-429 case: the listener refused the first send with a 429 whose `Retry-After` names
 * its wait, no send came before that wait ended, and the next one presented the token the 429 did
 * not drop, under the same key, and was stored. */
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

/** The fixed and absent cases: the listener's plain 401, no code, which no credential cures, ended
 * the case with one send; nothing was traded, stored, kept or delivered. */
export function expectPlainFinal401(final: Observation, trades: readonly Trade[]): void {
  expect(final.sends).toHaveLength(1);
  expect(final.sends[0]?.status).toBe(401);
  expect(final.sends[0]?.code).toBe("");
  expect(trades).toHaveLength(0);
  expect(final.stored).toHaveLength(0);
  expect(final.kept).toHaveLength(0);
  expect(final.delivered).toHaveLength(0);
}

/** Checks the auth case's credential lifecycle and listener outcome for either host. */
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
