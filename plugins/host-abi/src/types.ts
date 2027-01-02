export const HOST_ABI_MAJOR = 1;

export const HOST_ABI_POINTER_PREFIX = "host-abi.";
export const HOST_ABI_POINTER_SUFFIX = ".pointer";

export function hostAbiPointerFilename(hostPid: number): string {
  return `${HOST_ABI_POINTER_PREFIX}${hostPid}${HOST_ABI_POINTER_SUFFIX}`;
}

export type HostAbiErrorCode =
  | "UNKNOWN_SESSION"
  | "MAJOR_MISMATCH"
  | "UNAUTHORIZED_CALLER"
  | "NOT_CONNECTED"
  | "INVALID_REQUEST"
  | "NO_SUBSCRIBER"
  | "DUPLICATE_DELIVERY";

export type HostAbiDeliveryFailure =
  | "NO_SUBSCRIBER"
  | "DUPLICATE_DELIVERY"
  | "SUBSCRIBER_DISCONNECTED"
  | "STANDALONE";

export class HostAbiDeliveryError extends Error {
  readonly code: HostAbiDeliveryFailure;
  constructor(message: string, code: HostAbiDeliveryFailure) {
    super(message);
    this.name = "HostAbiDeliveryError";
    this.code = code;
  }
}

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

export type HostAbiDeliveryMode = "subscriber" | "standalone";

export interface HostAbiRegistration {
  readonly session: string;
  readonly major: number;
  readonly capabilities: readonly HostAbiCapability[];
  readonly deliveryMode?: HostAbiDeliveryMode;
}

export type HostAbiMethodHandler = (session: string, params: unknown) => Promise<unknown>;

export interface HostAbiEvent {
  readonly id: string;
  readonly attempt: number;
  readonly data: HostAbiEventData;
}

export interface HostAbiEventData {
  readonly type: string;
  readonly messageId?: string;
  readonly identity?: string;
  readonly session?: string;
  readonly mode?: string;
  readonly content?: unknown;
  readonly conversation?: string;
  readonly [key: string]: unknown;
}

export interface HostAbiDisposition {
  readonly id: string;
  readonly accepted: boolean;
  readonly result?: unknown;
}

export type HostAbiEventHandler = (event: HostAbiEvent) => Promise<HostAbiDisposition>;

export type HostAbiLifecycleType =
  | "subscribed"
  | "registered"
  | "unregistered"
  | "generation_replaced"
  | "major_mismatch";

export interface HostAbiLifecycleEvent {
  readonly type: HostAbiLifecycleType;
  readonly generation: number;
}

export type HostAbiLifecycleHandler = (event: HostAbiLifecycleEvent) => void;

export interface HostAbiRegistrationEvent extends HostAbiLifecycleEvent {
  readonly reason?: string;
  readonly session: string;
  readonly deliveryMode?: HostAbiDeliveryMode;
}
