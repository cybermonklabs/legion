import { messageFor } from "@legion/envoy-client/errors";
import {
  EnvoyApiError,
  type EnvoyClient,
  type Interest,
  isBusUnanswered,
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
  | { readonly known: true; readonly holder: string | undefined };

export interface UnregisterWarnings {
  readonly failed: string;
  readonly busUnanswered: string;
}

export type UnregisterTopics = (
  sessionID: string,
  topics: readonly string[],
  warnings: UnregisterWarnings,
  options?: Pick<UnsubscribeInput, "exactTopics" | "shortRegistryKeys" | "exactShortKeys">
) => Promise<boolean>;

export interface ListenerReadsDeps {
  readonly guard: () => void;
  readonly client: () => EnvoyClient;
  readonly log: ListenerReadsLog;
}

export function createListenerReads(deps: ListenerReadsDeps): {
  readonly readRoleHolder: (role: string) => Promise<RoleHolderRead>;
  readonly readInterest: (sessionID: string) => Promise<InterestRead>;
  readonly unregisterTopics: UnregisterTopics;
} {
  return {
    readRoleHolder: async (role) => {
      deps.guard();
      const read = await deps
        .client()
        .getRole(role)
        .then(
          (info): RoleHolderRead => ({ known: true, holder: info.holder }),
          (error: unknown): RoleHolderRead => {
            if (error instanceof EnvoyApiError && error.details.status === 404) {
              return { known: true, holder: error.holder };
            }
            return { known: false };
          }
        );
      deps.guard();
      return read;
    },
    readInterest: async (sessionID) => {
      deps.guard();
      const read = await deps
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
      deps.guard();
      return read;
    },
    unregisterTopics: async (sessionID, topics, warnings, options) => {
      deps.guard();
      return deps
        .client()
        .unsubscribe({ sessionID, topics, ...options })
        .then(
          () => true,
          (error: unknown) => {
            deps.log.warn(isBusUnanswered(error) ? warnings.busUnanswered : warnings.failed, {
              sessionID,
              topics,
              error: messageFor(error),
            });
            return false;
          }
        );
    },
  };
}
