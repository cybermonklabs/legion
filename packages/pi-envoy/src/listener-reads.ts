<<<<<<< e1a1a1c77c21e73ec3ad1906c92cc0dbc9fe674b
import { messageFor } from "@legion/envoy-client/errors";
import type { SessionRegistry } from "@legion/envoy-client/host/session-registry";
import {
  EnvoyApiError,
  type Interest,
  isBusUnanswered,
  type UnsubscribeInput,
} from "@legion/envoy-client/transport";
=======
import { EnvoyApiError, type EnvoyClient, type Interest } from "@legion/envoy-client/transport";
>>>>>>> 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa

export type InterestRead =
  | { readonly known: false }
  | { readonly known: true; readonly row: Interest | undefined };

export type RoleHolderRead =
  | { readonly known: false }
  | { readonly known: true; readonly holder: string | undefined };

export interface ListenerReadsDeps {
  readonly guard: () => void;
<<<<<<< e1a1a1c77c21e73ec3ad1906c92cc0dbc9fe674b
  readonly client: () => SessionRegistry;
  readonly log: ListenerReadsLog;
=======
  readonly client: () => EnvoyClient;
>>>>>>> 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa
}

export function createListenerReads(deps: ListenerReadsDeps): {
  readonly readRoleHolder: (role: string) => Promise<RoleHolderRead>;
  readonly readInterest: (sessionID: string) => Promise<InterestRead>;
} {
  return {
    readRoleHolder: async (role) => {
      deps.guard();
      return deps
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
  };
}
