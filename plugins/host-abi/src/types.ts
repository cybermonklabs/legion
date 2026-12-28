export const HOST_ABI_MAJOR = 1;

/** Conventional filename for the pointer file written by the host-abi server. */
export const HOST_ABI_POINTER_FILENAME = "host-abi.pointer";

export type HostAbiErrorCode =
  | "UNKNOWN_SESSION"
  | "MAJOR_MISMATCH"
  | "UNAUTHORIZED_CALLER"
  | "NOT_CONNECTED"
  | "INVALID_REQUEST";

export interface HostAbiRequest {
  readonly method: string;
  readonly session: string;
  readonly major: number;
  readonly params?: unknown;
}

export type HostAbiResponse =
  | { readonly ok: true; readonly result: unknown }
  | { readonly ok: false; readonly error: string; readonly code: HostAbiErrorCode };

export type HostAbiCapability = string;

export interface HostAbiRegistration {
  readonly session: string;
  readonly major: number;
  readonly capabilities: readonly HostAbiCapability[];
}

export interface HostAbiMethodHandler {
  (session: string, params: unknown): Promise<unknown>;
}
