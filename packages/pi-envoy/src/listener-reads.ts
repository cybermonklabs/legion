import type { SessionRegistry } from "@legion/envoy-client/host/session-registry";
import { EnvoyApiError, type Interest } from "@legion/envoy-client/transport";

export type InterestRead =
  | { readonly known: false }
  | { readonly known: true; readonly row: Interest | undefined };

export type RoleHolderRead =
  | { readonly known: false }
  | { readonly known: true; readonly holder: string | undefined };

export interface ListenerReadsDeps {
  readonly guard: () => void;
  readonly client: () => SessionRegistry;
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
