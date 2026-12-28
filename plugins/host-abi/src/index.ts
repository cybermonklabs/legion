export { HOST_ABI_MAJOR, HOST_ABI_POINTER_FILENAME, HostAbiDeliveryError } from "./types";
export type {
  HostAbiCapability,
  HostAbiDeliveryFailure,
  HostAbiDisposition,
  HostAbiErrorCode,
  HostAbiEvent,
  HostAbiEventData,
  HostAbiEventHandler,
  HostAbiMethodHandler,
  HostAbiRegistration,
  HostAbiRequest,
  HostAbiResponse,
} from "./types";

export { startHostAbiServer } from "./server";
export type { HostAbiServer, HostAbiServerOptions } from "./server";

export { HostAbiClient, HostAbiConnection, HostAbiError } from "./client";
export type { HostAbiClientOptions } from "./client";

export { discoverSocketPath } from "./discover";

export { isDescendantOf, processExists, readPpid } from "./peer-check";

export {
  getPeerCredentials,
  parseDarwinXucred,
  parseLinuxUcred,
} from "./peercred";
export type { PeerCredentials } from "./peercred";
