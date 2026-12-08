// The half of the Bun live drivers of the role publisher rows that both drivers share: pi-legion's
// stall teller and pi-shared's phase reminder, each driven by its package's
// `scripts/role-publishers-live.e2e.ts`, which `scripts/e2e/role-publishers-retry.sh` runs against a
// real listener. The control service the rig runs (`TestRolePublishersLive`'s,
// `packages/daemon/internal/daemon/role_publishers_live_test.go`) lists a row's cases, begins each
// one against the listener, and answers what the listener stored, kept and delivered in it.
//
// This module holds that service's client and answers, the loop over a row's cases with each
// case's evidence line, pass line and cleanup, and the checks both publishers make of the same
// answer. How a publisher is built, driven and judged stays its driver's. The rig reads each case's
// pass line, so the words of every line here are the rig's contract.
import { expect } from "bun:test";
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
  if (row === undefined || !["a", "b", "c", "d", "e"].includes(row)) {
    throw new Error("ROLE_PUBLISH_ROW must be a, b, c, d or e");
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
 * code are exact only for the refusals of b, c and d. A 202's body names its reason as
 * kept_reason, so its code (code, else reason) is empty, and the case's expected code is that
 * reason. */
export function expectFirstSendAnswered({ row, scenario }: LiveRun, initial: Observation): void {
  if (row === "b" || row === "c" || row === "d") {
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
