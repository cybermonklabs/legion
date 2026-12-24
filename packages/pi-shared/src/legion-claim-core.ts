import { setTimeout as wait } from "node:timers/promises";
import type { LegionRegistration } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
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
  readonly roleClaimRetryFirstDelayMs?: number;
  readonly signal?: AbortSignal;
  readonly onRoleRegained: (listener: (role: string, reason: string) => Promise<void>) => void;
  readonly log: (line: string) => void;
  readonly stopping: string;
  readonly stop: (stage: "registering" | "registered") => void | Promise<void>;
}

export interface LegionClaimBoot {
  readonly claimed: Promise<void>;
}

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
      if (signal.aborted || !(error instanceof LegionRegistrationNotSentError)) throw error;
      if (!waiting) {
        host.log("claims/register could not reach the daemon; waiting for it to answer");
        waiting = true;
      }
      await wait(1_000, undefined, { signal });
    }
  }
}

export async function bootLegionClaim(host: LegionClaimHost): Promise<LegionClaimBoot> {
  const { daemon } = host;
  let claim: LegionRegistration;
  const deadline = AbortSignal.timeout(REGISTER_RETRY_BUDGET_MS);
  const signal = host.signal ? AbortSignal.any([host.signal, deadline]) : deadline;
  try {
    claim = await registerWhileDaemonStarts(host, signal);
  } catch (error) {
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
    }
    return { claimed: Promise.resolve() };
  }
  const ready: ReadyInput = {
    claimToken: claim.claimToken,
    sessionId: host.registration.sessionId,
    secret: claim.secret,
    generation: claim.generation,
  };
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
  return { claimed: claimReadyRole(host, claim.claimToken, claim.replaces, () => daemon.ready(ready)) };
}

function stopAfterRegistration(host: LegionClaimHost, role: string, error: unknown): void {
  host.log(
    `claim boot failed after claims/register registered ${role}; ${host.stopping}: ${messageFor(error)}`
  );
  void host.stop("registered");
}

async function claimReadyRole(
  host: LegionClaimHost,
  role: string,
  replaces: string | undefined,
  ready: () => Promise<void>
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
    return;
  }
  if (host.signal?.aborted) return;
  try {
    await callReadyWithRetry("claims/ready after the role claim", ready, host);
  } catch (error) {
    if (host.signal?.aborted) return;
    host.log(
      `claims/ready after the claim of role ${role} failed; the daemon's queued task stays undelivered until the plugin asks for it, the next regain or boot: ${messageFor(error)}`
    );
  }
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
