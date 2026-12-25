import { logger } from "@oh-my-pi/pi-utils";
import type { SessionUserTurns } from "./injected-user-turns";
import type { LegionRoleClaimBridge } from "./role-claim-bridge";

export const ENVOY_PLUGIN_INTERFACE_VERSION = 12;
export const ENVOY_PLUGIN_INTERFACE_KEY = Symbol.for("legion.pi-shared.envoy-plugin-interface");
export const LEGION_PLUGIN_LOADED_KEY = Symbol.for("legion.pi-legion.loaded");
export const LEGACY_LEGION_LOADED_KEY = Symbol.for("legion.pi-envoy.legion-loaded");
export { LOCAL_ENVOY_NOTICE } from "./envoy-notice";

export interface EnvoyCardInput {
  readonly newTask: boolean;
  readonly waitNewsKey: string | undefined;
}

export interface EnvoyPluginInterface {
  readonly version: number;
  readonly publishers: string[];
  readonly roleClaim: LegionRoleClaimBridge;
  readonly injectedUserTurns: Map<string, SessionUserTurns>;
  readonly cardInputs: Map<string, Map<string, EnvoyCardInput>>;
  readonly bootstrappedSession: { file: string | undefined };
  startupTurn: { readonly session: string; readonly sentAt: number | undefined } | undefined;
}

type EnvoyPluginInterfaceReading =
  | { readonly kind: "present"; readonly iface: EnvoyPluginInterface }
  | { readonly kind: "absent" }
  | {
      readonly kind: "mismatch";
      readonly found: number;
      readonly expected: number;
      readonly from: string;
    };

interface GlobalEnvoyPluginInterfaceStore {
  [key: symbol]: EnvoyPluginInterface | undefined;
}

const store = globalThis as typeof globalThis & GlobalEnvoyPluginInterfaceStore;

let mismatchWarned = false;

export function envoyPluginInterface(): EnvoyPluginInterface {
  const existing = store[ENVOY_PLUGIN_INTERFACE_KEY];
  if (existing !== undefined) return existing;
  const created: EnvoyPluginInterface = {
    version: ENVOY_PLUGIN_INTERFACE_VERSION,
    publishers: [],
    roleClaim: {
      instances: [],
      managedSessions: new Set(),
      regained: undefined,
      slackRoleOwned: false,
      controllerProcess: false,
    },
    injectedUserTurns: new Map(),
    cardInputs: new Map(),
    bootstrappedSession: { file: undefined },
    startupTurn: undefined,
  };
  store[ENVOY_PLUGIN_INTERFACE_KEY] = created;
  return created;
}

export function publishEnvoyPluginInterface(from: string): EnvoyPluginInterface | undefined {
  const iface = envoyPluginInterface();
  if (iface.version !== ENVOY_PLUGIN_INTERFACE_VERSION) {
    if (!mismatchWarned) {
      mismatchWarned = true;
      logger.warn(
        `Envoy plugin interface version ${iface.version} is already published by ${iface.publishers[0] ?? "no Envoy entry (a consumer created it)"}; the Envoy entry at ${from} speaks version ${ENVOY_PLUGIN_INTERFACE_VERSION} and publishes nothing`,
        {
          found: iface.version,
          expected: ENVOY_PLUGIN_INTERFACE_VERSION,
          publishers: iface.publishers,
          from,
        }
      );
    }
    return undefined;
  }
  if (!iface.publishers.includes(from)) iface.publishers.push(from);
  return iface;
}

export function readEnvoyPluginInterface(): EnvoyPluginInterfaceReading {
  const iface = store[ENVOY_PLUGIN_INTERFACE_KEY];
  const from = iface?.publishers[0];
  if (iface === undefined || from === undefined) return { kind: "absent" };
  if (iface.version !== ENVOY_PLUGIN_INTERFACE_VERSION) {
    return {
      kind: "mismatch",
      found: iface.version,
      expected: ENVOY_PLUGIN_INTERFACE_VERSION,
      from,
    };
  }
  return { kind: "present", iface };
}

export function resetEnvoyPluginInterfaceForTests(): void {
  delete store[ENVOY_PLUGIN_INTERFACE_KEY];
  mismatchWarned = false;
}
