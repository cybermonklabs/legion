import { messageFor } from "@legion/envoy-client/errors";
import {
  EnvoyApiError,
  type EnvoyClient,
  type Interest,
  type RoleInfo,
  isBusUnanswered,
  isInterestOrderSuperseded,
  type UnsubscribeInput,
} from "@legion/envoy-client/transport";

export type InterestRead =
  | { readonly known: false }
  | { readonly known: true; readonly row: Interest | undefined };

export interface ListenerReadsLog {
  readonly warn: (message: string, fields?: Record<string, unknown>) => void;
}

export type RoleHolderRead =
  | { readonly known: false }
  | {
      readonly known: true;
      readonly holder: string | undefined;
      readonly info?: RoleInfo;
    };

export interface UnregisterWarnings {
  readonly failed: string;
  readonly busUnanswered: string;
}

export type UnregisterOutcome = "removed" | "superseded" | "failed";

export type UnregisterTopics = (
  sessionID: string,
  topics: readonly string[],
  warnings: UnregisterWarnings,
  options?: Pick<UnsubscribeInput, "exactTopics" | "shortRegistryKeys" | "exactShortKeys">
) => Promise<UnregisterOutcome>;

export interface ListenerReadsDeps {
  readonly guard: () => void;
  readonly client: () => EnvoyClient;
  readonly log: ListenerReadsLog;
}

export function createListenerReads(deps: ListenerReadsDeps): {
  readonly readRoleHolder: (role: string, propagateFailure?: boolean) => Promise<RoleHolderRead>;
  readonly readInterest: (sessionID: string) => Promise<InterestRead>;
  readonly unregisterTopics: UnregisterTopics;
} {
  return {
    readRoleHolder: async (role, propagateFailure = false) => {
      deps.guard();
      return deps
        .client()
        .getRole(role)
        .then(
          (info): RoleHolderRead => ({ known: true, holder: info.holder, info }),
          (error: unknown): RoleHolderRead => {
            if (error instanceof EnvoyApiError && error.details.status === 404) {
              return { known: true, holder: error.holder };
            }
            if (propagateFailure) throw error;
            return { known: false };
          }
        );
    },
    readInterest: async (sessionID) => {
      deps.guard();
      return deps
        .client()
        .getInterest(sessionID)
        .then(
          (row): InterestRead => ({ known: true, row }),
          (error: unknown): InterestRead => {
            if (error instanceof EnvoyApiError && error.details.status === 404) {
              return { known: true, row: undefined };
            }
            return { known: false };
          }
        );
    },
    unregisterTopics: async (sessionID, topics, warnings, options) => {
      deps.guard();
      return deps
        .client()
        .unsubscribe({ sessionID, topics, ...options })
        .then(
          (): UnregisterOutcome => "removed",
          (error: unknown): UnregisterOutcome => {
            const superseded = isInterestOrderSuperseded(error);
            deps.log.warn(
              superseded
                ? "envoy: the listener refused to take topics out of the registry, as a newer call of the session stands; nothing sends that removal again"
                : isBusUnanswered(error)
                  ? warnings.busUnanswered
                  : warnings.failed,
              { sessionID, topics, error: messageFor(error) }
            );
            return superseded ? "superseded" : "failed";
          }
        );
    },
  };
}
