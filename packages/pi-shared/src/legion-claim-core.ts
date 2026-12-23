import { outage } from "@legion/contracts/http-status";
import type { LegionRegistration } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import {
  callReadyWithRetry,
  LegionDaemonApiError,
  type LegionDaemonClient,
  type ReadyInput,
  type RegisterInput,
} from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import { ROLE_CLAIM_RETRY_FIRST_DELAY_MS } from "./role-claim-retry-delay";

/** What a host gives the claim boot: the registration it sends, and how it claims the Envoy role,
 * hears a regain, records the capability, logs and stops. */
export interface LegionClaimHost {
  readonly daemon: LegionDaemonClient;
  /** `claims/register`'s body: the pane's boot token, the session, its transcript, and the
   * contract this build speaks (`pluginContract`, the package's `legion.daemonApiVersion`). */
  readonly registration: RegisterInput;
  /** Runs once the registration answered, before the capability is recorded. */
  readonly afterRegister?: (claim: LegionRegistration) => Promise<void>;
  /** Records the capability before `claims/ready`, so it is available when a delivery arrives. */
  readonly setCapability: (capability: ClaimCapability) => void;
  /** Claims `role`, the claim token, on Envoy for this session: the topic the daemon sends the
   * claim's task and every notice on. `replaces` is the registration's `replaces`, the session
   * this one replaces, undefined where it names none: the claim sends it as
   * `previous_session_id`, so the listener hands that session's unread direct and role messages
   * to this one once the claim lands. The boot starts the claim as soon as `claims/ready`
   * answers successfully. A 503 retries; any other refusal is logged and stops the session. */
  readonly claimRole: (role: string, replaces?: string) => Promise<void>;
  /** The first wait before the role is claimed again after the listener answered the claim 503,
   * doubled at each retry up to `ROLE_CLAIM_RETRY_MAX_DELAY_MS`. Unset, `ROLE_CLAIM_RETRY_FIRST_DELAY_MS`;
   * a test sets it short. */
  readonly roleClaimRetryFirstDelayMs?: number;
  /** Aborts when the host stops: no role claim starts or retries after the abort, a refused
   *  `claims/register` is not said, and a failed `claims/ready` at the boot is neither said nor
   *  sent again (`callReadyWithRetry`). A role regain from then on writes nothing: a regain that
   *  starts after the abort sends no `claims/ready`, and a regain whose `claims/ready` answers
   *  after it writes no line, whether that ready passed or failed. */
  readonly signal?: AbortSignal;
  /** Sets the one hook the Envoy heartbeat runs after it re-establishes this session as a role's
   * holder, with why it did (`reclaimed`, `reregistered`). */
  readonly onRoleRegained: (listener: (role: string, reason: string) => Promise<void>) => void;
  /** Writes one line to the agent's log: every line of the boot's, the `claims/ready` retries'
   *  included. */
  readonly log: (line: string) => void;
  /** What `stop` does, as a log line names it: `exiting so the daemon launches it again`. */
  readonly stopping: string;
  /** Ends the claim's agent, so the daemon launches it again. */
  readonly stop: () => void;
}

/** What the boot answers once ready: the outcome of the role claim, whose retries do not hold
 * the host's startup. */
export interface LegionClaimBoot {
  /** Settles once that step has run — the role claimed, or the refusal logged and the session
   * stopped — and at once for a boot that stopped before it ever reached the step. It never
   * rejects: a claim the listener refuses is the host's `stop`, not this promise's failure, and a
   * claim it answered 503 is claimed again until it lands or is refused. */
  readonly claimed: Promise<void>;
}

/**
 * Boots a claim on `/legion/v1/claims/*`, the same on every harness: `claims/register`,
 * `afterRegister`, the capability, then `claims/ready` with retries on an outage or transport
 * failure. The regain listener sends the same ready after the heartbeat regains the role.
 * As soon as ready answers, the boot starts the Envoy role claim: the daemon publishes the
 * first task to that role, so the role cannot wait for a turn the task itself would start.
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
export async function bootLegionClaim(host: LegionClaimHost): Promise<LegionClaimBoot> {
  const { daemon } = host;
  let claim: LegionRegistration;
  try {
    claim = await daemon.register(host.registration);
  } catch (error) {
    if (!(error instanceof LegionDaemonApiError)) throw error;
    // A refusal the host's stop overtook says nothing: the stop ends the agent itself.
    if (host.signal?.aborted !== true) {
      host.log(`claims/register registration failed (${error.status}): ${error.detail}`);
    }
    if (error.status < 400 || outage(error.status)) throw error;
    host.stop();
    return { claimed: Promise.resolve() };
  }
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
      // Once the host's stop began, a regain asks the daemon nothing and says nothing: the stop
      // ends the agent itself. The stop is read again after the ready, which can answer after it.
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
  return { claimed: claimReadyRole(host, claim.claimToken, claim.replaces) };
}

/** A failure after registration stops the session so the daemon can relaunch it. */
function stopAfterRegistration(host: LegionClaimHost, role: string, error: unknown): void {
  host.log(
    `claim boot failed after claims/register registered ${role}; ${host.stopping}: ${messageFor(error)}`
  );
  host.stop();
}

async function claimReadyRole(
  host: LegionClaimHost,
  role: string,
  replaces: string | undefined
): Promise<void> {
  if (host.signal?.aborted) return;
  try {
    await claimRoleAgainOnBusy(() => host.claimRole(role, replaces), roleClaimWords(role), {
      log: host.log,
      firstDelayMs: host.roleClaimRetryFirstDelayMs,
      signal: host.signal,
    });
  } catch (error) {
    if (!host.signal?.aborted) stopAfterRegistration(host, role, error);
  }
}

/** The longest wait before a claim the listener answered 503 is made again; the first is
 * `ROLE_CLAIM_RETRY_FIRST_DELAY_MS` (`src/role-claim-retry-delay.ts`) unless the caller names
 * one. */
const ROLE_CLAIM_RETRY_MAX_DELAY_MS = 30_000;

/**
 * What `claimRoleAgainOnBusy`'s log line calls the call it makes again: `what` was answered 503,
 * and `again` is how the line says it is made again (`claiming it again`).
 */
export interface AgainOnBusyWords {
  readonly what: string;
  readonly again: string;
}

/** The words of a claim of Envoy role `role` (`AgainOnBusyWords`). */
export function roleClaimWords(role: string): AgainOnBusyWords {
  return { what: `claim of Envoy role ${role}`, again: "claiming it again" };
}

/**
 * Makes `claim`, a claim of an Envoy role, and makes it again while the listener answers it 503
 * (`listenerAskedToClaimAgain`) and asks for the claim again: it wrote no claim - every try of
 * its write met a conflict, or the takeover record a claim writes first did not store - or the
 * claim landed and stands, and only the handover of the session it names as replaced was not
 * judged or its record did not store (`claimStandsWithoutHandover`), which the listener's answer
 * says. The same holds for any call the listener answers 503 and asks for again, such as a
 * subscription an edge listener refuses while it cannot read the project's repositories: `words`
 * names the call in the log line (`roleClaimWords` for a role claim). The wait starts at
 * `firstDelayMs` (`ROLE_CLAIM_RETRY_FIRST_DELAY_MS` unset) and doubles up to
 * `ROLE_CLAIM_RETRY_MAX_DELAY_MS`, with one `log` line per wait naming the attempt the listener
 * answered and its answer, and the 503 itself beside it, so a caller can say which of the two it
 * waits on; the timer is unref'd, so it holds no process open. Any other failure is thrown at
 * once, for the caller to stop on. An aborted `signal` - the host stopping - ends the
 * waiting with the last 503 thrown and makes no more calls, so no claim after a stop makes a
 * session the host ended live again. With `maxAttempts`, the 503 of the last attempt is thrown,
 * for a claim a person is waiting on to fail where they see it.
 */
export async function claimRoleAgainOnBusy(
  claim: () => Promise<void>,
  words: AgainOnBusyWords,
  options: {
    readonly log: (line: string, error: unknown) => void;
    readonly firstDelayMs?: number | undefined;
    readonly signal?: AbortSignal | undefined;
    /** The most claims made, the first included; the 503 of the last is thrown. Unset, no bound. */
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

/**
 * Whether `error` is the listener's 503 to a role claim: an `EnvoyApiError` whose status is 503.
 * It is read by its name and status, not by class, because it crosses plugin bundles: pi-envoy
 * throws it from its own copy of envoy-client, behind the role-claim bridge, and pi-legion runs
 * this boot from another copy.
 */
export function listenerAskedToClaimAgain(error: unknown): boolean {
  if (!(error instanceof Error) || error.name !== "EnvoyApiError" || !("details" in error)) {
    return false;
  }
  const { details } = error;
  return (
    typeof details === "object" && details !== null && "status" in details && details.status === 503
  );
}

/** The `code` of a listener's 503 to a role claim that landed and stands, whose handover of the
 *  session it replaces was not judged or whose handover record did not store
 *  (`listenerwire.CodeHandoverUnrecorded`). */
const HANDOVER_UNRECORDED_CODE = "handover_unrecorded";

/**
 * Whether `error` is the listener's 503 to a role claim that landed and stands, so the session
 * holds the role, and that only the handover of the session the claim replaces is not recorded
 * yet: its `code` is `handover_unrecorded`. Every other claim 503 wrote nothing. Read by name and
 * shape, as `listenerAskedToClaimAgain` reads it.
 */
export function claimStandsWithoutHandover(error: unknown): boolean {
  if (!(error instanceof Error) || !listenerAskedToClaimAgain(error)) return false;
  const { code } = error as Error & { readonly code?: unknown };
  return code === HANDOVER_UNRECORDED_CODE;
}
