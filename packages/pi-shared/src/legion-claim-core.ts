import { setTimeout as wait } from "node:timers/promises";
import type { LegionRegistration } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import { jsonLineRecord } from "@legion/envoy-client/json-line-record";
import {
  callReadyWithRetry,
  LegionDaemonApiError,
  type LegionDaemonClient,
  LegionRegistrationNotSentError,
  type ReadyInput,
  type RegisterInput,
} from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import { ROLE_CLAIM_RETRY_FIRST_DELAY_MS } from "./role-claim-retry-delay";

export interface LegionClaimHost {
  readonly daemon: LegionDaemonClient;
  readonly registration: RegisterInput;
  readonly afterRegister?: (claim: LegionRegistration) => Promise<void>;
  readonly setCapability: (capability: ClaimCapability) => void;
  readonly claimRole: (role: string, replaces?: string) => Promise<void>;
  readonly onFirstTurn: (started: () => void) => void;
  readonly firstTurnBoundMs: number;
  readonly recordClaimStep?: ((step: ClaimStep) => void) | undefined;
  readonly roleClaimRetryFirstDelayMs?: number;
  readonly signal?: AbortSignal;
  readonly onRoleRegained: (listener: (role: string, reason: string) => Promise<void>) => void;
  readonly log: (line: string) => void;
  readonly stopping: string;
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
  readonly stop: () => void;
||||||| 31582146
  /** Ends the claim's agent, so the daemon launches it again. */
  readonly stop: () => void;
=======
  /** Stops the agent; registration failure waits for the stop before startup can proceed. */
  readonly stop: (stage: "registering" | "registered") => void | Promise<void>;
>>>>>>> f18118e6
}

export type ClaimStep =
  | { readonly armed: number; readonly boundMs: number }
  | { readonly claimedBy: "bound" | "first-turn"; readonly at: number };

const CLAIM_RECORD_FILE = "LEGION_CLAIM_RECORD_FILE";

export function claimStepRecord(
  env: Record<string, string | undefined>
): ((step: ClaimStep) => void) | undefined {
  return jsonLineRecord<ClaimStep>(env, CLAIM_RECORD_FILE);
}

export interface LegionClaimBoot {
  readonly claimed: Promise<void>;
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
/**
 * Boots a claim on `/legion/v1/claims/*`, the same on every harness: `claims/register`; the
 * host's first-turn signal registered (`onFirstTurn`), which is why a turn that starts while the
 * ready below is still being retried is not lost; `afterRegister`; the capability recorded;
 * `claims/ready`, retried on an outage or a transport failure (`callReadyWithRetry`); the regain
 * listener, which re-runs that same ready each time the heartbeat regains the role; and then,
 * after this function has settled, the Envoy role claimed at the first turn the signal reported
 * or at the bound, whichever comes first, naming the session the registration says this one
 * replaces (`replaces`), whose unread messages the listener then hands to this one.
 *
 * The name is taken last because the Envoy listener keeps a message published to a role no
 * session holds and hands the whole kept lane over the moment the role is claimed: claimed before
 * the daemon's task, that lane takes the session's first turn and the task waits for the turn to
 * end; claimed at the first turn, it arrives inside a turn that is already running. Nothing of a
 * message is held, delayed, reordered or read here — only when this session answers to its name.
 *
 * The claim step is out of this function, and out of its one `try`, because a host awaits the
 * whole boot where no turn of its session can begin: pi-legion awaits it inside its
 * `session_start` handler, and Oh My Pi reads no input until every such handler has returned, so
 * a boot that waited there for a first turn would deadlock. `bootLegionClaim` settles once ready
 * has answered, with the claim still to come, and what it answers carries that step's own promise
 * ({@link LegionClaimBoot.claimed}).
 *
 * The ready carries no capability report. The session measures its capability rows later, on the
 * interval it runs while it is idle (`packages/pi-legion/src/capability-schedule.ts`).
 *
 * A registration the daemon refuses (a 4xx other than a 408 or a 429: a spent boot token, another
 * contract) and any failure after a registration are logged and `stop` the agent, since neither
 * changes on retry. An outage at the registration (`outage`: a 5xx, a 408 or a 429) is logged and
 * rejects, as a request that never reached the daemon does unlogged: both leave the agent to the
 * daemon's registration deadline. A claim the listener refuses is logged and stops the agent in
 * exactly the same words, now after the daemon may have delivered a task: the relaunch re-sends a
 * delivery that is pending and unconfirmed, the path a death inside a turn already takes. A
 * refusal of the registration, and a failure after a registration, once the host's `signal`
 * aborted - the host stopping - is not logged, and a failure after a registration is not stopped
 * on either: the host's stop ends the agent itself.
 */
=======
// Leave room in Oh My Pi's 30 s session_start handler for the exit pass (HOST_STOP_GRACE_MS).
const REGISTER_RETRY_BUDGET_MS = 20_000;

async function registerWhileDaemonStarts(
  host: LegionClaimHost,
  signal: AbortSignal
): Promise<LegionRegistration> {
  let waiting = false;
  for (;;) {
    signal.throwIfAborted();
    try {
      return await host.daemon.register(host.registration, signal);
    } catch (error) {
      // A lost response may have spent the boot token. Only repeat a request that never reached
      // the daemon.
      if (signal.aborted || !(error instanceof LegionRegistrationNotSentError)) throw error;
      if (!waiting) {
        host.log("claims/register could not reach the daemon; waiting for it to answer");
        waiting = true;
      }
      await wait(1_000, undefined, { signal });
    }
  }
}

/**
 * Boots a claim on `/legion/v1/claims/*`, the same on every harness: `claims/register`; the
 * host's first-turn signal registered (`onFirstTurn`), which is why a turn that starts while the
 * ready below is still being retried is not lost; `afterRegister`; the capability recorded;
 * `claims/ready`, retried on an outage or a transport failure (`callReadyWithRetry`); the regain
 * listener, which re-runs that same ready each time the heartbeat regains the role; and then,
 * after this function has settled, the Envoy role claimed at the first turn the signal reported
 * or at the bound, whichever comes first, naming the session the registration says this one
 * replaces (`replaces`), whose unread messages the listener then hands to this one.
 *
 * The name is taken last because the Envoy listener keeps a message published to a role no
 * session holds and hands the whole kept lane over the moment the role is claimed: claimed before
 * the daemon's task, that lane takes the session's first turn and the task waits for the turn to
 * end; claimed at the first turn, it arrives inside a turn that is already running. Nothing of a
 * message is held, delayed, reordered or read here — only when this session answers to its name.
 *
 * The claim step is out of this function, and out of its one `try`, because a host awaits the
 * whole boot where no turn of its session can begin: pi-legion awaits it inside its
 * `session_start` handler, and Oh My Pi reads no input until every such handler has returned, so
 * a boot that waited there for a first turn would deadlock. `bootLegionClaim` settles once ready
 * has answered, with the claim still to come, and what it answers carries that step's own promise
 * ({@link LegionClaimBoot.claimed}).
 *
 * The ready carries no capability report. The session measures its capability rows later, on the
 * interval it runs while it is idle (`packages/pi-legion/src/capability-schedule.ts`).
 *
 * A failed boot stops the agent so it cannot take a turn without its claim.
 * A claim the listener refuses also stops the agent, after the daemon may have delivered a task:
 * the relaunch re-sends a delivery that is pending and unconfirmed.
 * When the host's signal has aborted, its own shutdown already owns the exit.
 */
>>>>>>> f18118e6
export async function bootLegionClaim(host: LegionClaimHost): Promise<LegionClaimBoot> {
  const { daemon } = host;
  let claim: LegionRegistration;
  const deadline = AbortSignal.timeout(REGISTER_RETRY_BUDGET_MS);
  const signal = host.signal ? AbortSignal.any([host.signal, deadline]) : deadline;
  try {
    claim = await registerWhileDaemonStarts(host, signal);
  } catch (error) {
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
    if (!(error instanceof LegionDaemonApiError)) throw error;
    if (host.signal?.aborted !== true) {
      host.log(`claims/register registration failed (${error.status}): ${error.detail}`);
||||||| 31582146
    if (!(error instanceof LegionDaemonApiError)) throw error;
    // A refusal the host's stop overtook says nothing: the stop ends the agent itself.
    if (host.signal?.aborted !== true) {
      host.log(`claims/register registration failed (${error.status}): ${error.detail}`);
=======
    if (!host.signal?.aborted) {
      if (deadline.aborted) {
        host.log(
          `claims/register did not answer within ${REGISTER_RETRY_BUDGET_MS} ms; ${host.stopping}`
        );
      } else if (error instanceof LegionDaemonApiError) {
        host.log(`claims/register registration failed (${error.status}): ${error.detail}`);
      } else {
        host.log(`claims/register registration failed: ${messageFor(error)}`);
      }
      await host.stop("registering");
>>>>>>> f18118e6
    }
    return { claimed: Promise.resolve() };
  }
  const firstTurn = listenForFirstTurn(host);
  try {
    await host.afterRegister?.(claim);
    host.setCapability({
      sessionID: host.registration.sessionId,
      tree: claim.tree,
      issue: claim.issue,
      role: claim.role,
      secret: claim.secret,
      claimToken: claim.claimToken,
      generation: claim.generation,
      promptAgents: claim.promptAgents,
    });
    const ready: ReadyInput = {
      claimToken: claim.claimToken,
      sessionId: host.registration.sessionId,
      secret: claim.secret,
      generation: claim.generation,
    };
    await callReadyWithRetry("claims/ready", () => daemon.ready(ready), host);
    host.onRoleRegained(async (role, reason) => {
      if (role !== claim.claimToken) return;
      const stopped = (): boolean => host.signal?.aborted === true;
      if (stopped()) return;
      try {
        await callReadyWithRetry("claims/ready after role regain", () => daemon.ready(ready), host);
        if (stopped()) return;
        host.log(`re-ran claims/ready after role ${role} was ${reason}`);
      } catch (error) {
        if (stopped()) return;
        host.log(
          `claims/ready after role ${role} was ${reason} failed; the daemon's queued task stays undelivered until the next regain or boot: ${messageFor(error)}`
        );
      }
    });
  } catch (error) {
    if (host.signal?.aborted !== true) stopAfterRegistration(host, claim.claimToken, error);
    return { claimed: Promise.resolve() };
  }
  return { claimed: claimRoleAtFirstTurn(host, claim.claimToken, claim.replaces, firstTurn) };
}

function stopAfterRegistration(host: LegionClaimHost, role: string, error: unknown): void {
  host.log(
    `claim boot failed after claims/register registered ${role}; ${host.stopping}: ${messageFor(error)}`
  );
  void host.stop("registered");
}

function listenForFirstTurn(host: LegionClaimHost): (claim: () => void) => void {
  let started = false;
  let claim: (() => void) | undefined;
  host.onFirstTurn(() => {
    started = true;
    claim?.();
  });
  return (step) => {
    claim = step;
    if (started) step();
  };
}

function claimRoleAtFirstTurn(
  host: LegionClaimHost,
  role: string,
  replaces: string | undefined,
  firstTurn: (claim: () => void) => void
): Promise<void> {
  const done = Promise.withResolvers<void>();
  let ran = false;
  const stop = (): void => {
    if (ran) return;
    ran = true;
    clearTimeout(bound);
    done.resolve();
  };
  const claim = (by: "bound" | "first-turn"): void => {
    if (ran) return;
    ran = true;
    clearTimeout(bound);
    host.signal?.removeEventListener("abort", stop);
    host.recordClaimStep?.({ claimedBy: by, at: Date.now() });
    void (async () => {
      try {
        await claimRoleAgainOnBusy(() => host.claimRole(role, replaces), roleClaimWords(role), {
          log: host.log,
          firstDelayMs: host.roleClaimRetryFirstDelayMs,
          signal: host.signal,
        });
      } catch (error) {
        if (!host.signal?.aborted) stopAfterRegistration(host, role, error);
      }
      done.resolve();
    })();
  };
  host.recordClaimStep?.({ armed: Date.now(), boundMs: host.firstTurnBoundMs });
  const bound = setTimeout(() => claim("bound"), host.firstTurnBoundMs);
  bound.unref?.();
  if (host.signal?.aborted === true) stop();
  else host.signal?.addEventListener("abort", stop, { once: true });
  firstTurn(() => claim("first-turn"));
  return done.promise;
}

const ROLE_CLAIM_RETRY_MAX_DELAY_MS = 30_000;

export interface AgainOnBusyWords {
  readonly what: string;
  readonly again: string;
}

export function roleClaimWords(role: string): AgainOnBusyWords {
  return { what: `claim of Envoy role ${role}`, again: "claiming it again" };
}

export async function claimRoleAgainOnBusy(
  claim: () => Promise<void>,
  words: AgainOnBusyWords,
  options: {
    readonly log: (line: string, error: unknown) => void;
    readonly firstDelayMs?: number | undefined;
    readonly signal?: AbortSignal | undefined;
    readonly maxAttempts?: number | undefined;
  }
): Promise<void> {
  let wait = options.firstDelayMs ?? ROLE_CLAIM_RETRY_FIRST_DELAY_MS;
  for (let attempt = 1; ; attempt++) {
    try {
      await claim();
      return;
    } catch (error) {
      if (!listenerAskedToClaimAgain(error) || options.signal?.aborted) throw error;
      if (options.maxAttempts !== undefined && attempt >= options.maxAttempts) throw error;
      options.log(
        `${words.what} was answered 503 at attempt ${attempt}; ${words.again} in ${wait} ms: ${messageFor(error)}`,
        error
      );
      const waited = Promise.withResolvers<void>();
      const timer = setTimeout(waited.resolve, wait);
      timer.unref?.();
      const abort = (): void => {
        clearTimeout(timer);
        waited.resolve();
      };
      options.signal?.addEventListener("abort", abort, { once: true });
      await waited.promise;
      options.signal?.removeEventListener("abort", abort);
      if (options.signal?.aborted) throw error;
      wait = Math.min(wait * 2, ROLE_CLAIM_RETRY_MAX_DELAY_MS);
    }
  }
}

export function listenerAskedToClaimAgain(error: unknown): boolean {
  if (!(error instanceof Error) || error.name !== "EnvoyApiError" || !("details" in error)) {
    return false;
  }
  const { details } = error;
  return (
    typeof details === "object" && details !== null && "status" in details && details.status === 503
  );
}

const HANDOVER_UNRECORDED_CODE = "handover_unrecorded";

export function claimStandsWithoutHandover(error: unknown): boolean {
  if (!(error instanceof Error) || !listenerAskedToClaimAgain(error)) return false;
  const { code } = error as Error & { readonly code?: unknown };
  return code === HANDOVER_UNRECORDED_CODE;
}
