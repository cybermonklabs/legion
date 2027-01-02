import { messageFor } from "@legion/envoy-client/errors";
import type { RoleClaimRetryState } from "@legion/envoy-client/transport";
import { ROLE_CLAIM_RETRY_FIRST_DELAY_MS } from "./role-claim-retry-delay";

const ROLE_CLAIM_RETRY_MAX_DELAY_MS = 30_000;

export interface AgainOnBusyWords {
  readonly what: string;
  readonly again: string;
}

export function roleClaimWords(role: string): AgainOnBusyWords {
  return { what: `claim of Envoy role ${role}`, again: "claiming it again" };
}

export async function claimRoleAgainOnBusy(
  claim: (retryState: RoleClaimRetryState) => Promise<void>,
  words: AgainOnBusyWords,
  options: {
    readonly log: (line: string, error: unknown) => void;
    readonly firstDelayMs?: number | undefined;
    readonly signal?: AbortSignal | undefined;
    readonly maxAttempts?: number | undefined;
  }
): Promise<void> {
  const retryState: RoleClaimRetryState = { conditioned: false, legacy: false };
  let wait = options.firstDelayMs ?? ROLE_CLAIM_RETRY_FIRST_DELAY_MS;
  for (let attempt = 1; ; attempt++) {
    try {
      await claim(retryState);
      return;
    } catch (error) {
      const reason = claimAgainReason(error);
      if (reason === undefined || options.signal?.aborted) throw error;
      if (options.maxAttempts !== undefined && attempt >= options.maxAttempts) throw error;
      retryState.conditioned = !retryState.legacy;
      options.log(
        `${words.what} ${reason} at attempt ${attempt}; ${words.again} in ${wait} ms: ${messageFor(error)}`,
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

const CLAIMED_AGAIN: Record<string, true> = {
  EnvoyUnreachedError: true,
  EnvoyUnansweredError: true,
  EnvoyNoAnswerError: true,
  NoRelaySubjectError: true,
  AbandonedTaskError: true,
};

export function claimAgainReason(error: unknown): "was answered 503" | "did not land" | undefined {
  let reason: "did not land" | undefined;
  for (let failure = error; failure instanceof Error; failure = failure.cause) {
    if (failure.name === "EnvoyApiError") {
      return answered503(failure) ? "was answered 503" : undefined;
    }
    if (failure.name === "EnvoyCredentialError" || olderCredentialError(failure)) return undefined;
    if (CLAIMED_AGAIN[failure.name] === true) reason = "did not land";
  }
  return reason;
}

function olderCredentialError({ name, message, cause }: Error): boolean {
  return name === "EnvoyUnansweredError" && cause instanceof Error && message === messageFor(cause);
}

function answered503(error: Error): boolean {
  if (!("details" in error)) return false;
  const { details } = error;
  return (
    typeof details === "object" && details !== null && "status" in details && details.status === 503
  );
}

const HANDOVER_UNRECORDED_CODE = "handover_unrecorded";

export function claimStandsWithoutHandover(error: unknown): boolean {
  if (!(error instanceof Error) || !answered503(error)) return false;
  const { code } = error as Error & { readonly code?: unknown };
  return code === HANDOVER_UNRECORDED_CODE;
}
