import type { RoleClaimRetryState } from "@legion/envoy-client/transport";
import { envoyPluginInterface } from "./interface";
import type { SessionContext } from "./pi-types";

export type LegionRoleClaim = (
  sessionID: string,
  role: string,
  context?: SessionContext,
  replaces?: string,
  retryState?: RoleClaimRetryState
) => Promise<void>;

export type LegionNoticeSubscription = (
  sessionID: string,
  topic: string,
  context: SessionContext | undefined,
  whileHolding: string
) => Promise<void>;

export type RoleRegainReason = "reclaimed" | "reregistered";

type LegionRoleRegained = (role: string, reason: RoleRegainReason) => Promise<void>;

export type LegionRoleClaimInstance = {
  readonly claim: LegionRoleClaim;
  readonly subscribe: LegionNoticeSubscription;
  readonly sessionID: () => string;
};

export type LegionRoleClaimBridge = {
  readonly instances: LegionRoleClaimInstance[];
  readonly managedSessions: Set<string>;
  regained: LegionRoleRegained | undefined;
  controllerProcess: boolean;
};

export class RoleNotHeldError extends Error {
  override readonly name = "RoleNotHeldError";

  constructor(sessionID: string, role: string) {
    super(`Envoy session ${sessionID} does not hold role ${role} for a notice subscription`);
  }
}

export class RoleHeldError extends Error {
  override readonly name = "RoleHeldError";

  constructor(
    role: string,
    readonly holder: string
  ) {
    super(`role ${role} is held by session ${holder}; the claim was refused`);
  }
}

export function refusedForHolder(error: unknown): string | undefined {
  if (!(error instanceof Error) || error.name !== "RoleHeldError" || !("holder" in error)) {
    return undefined;
  }
  return typeof error.holder === "string" ? error.holder : undefined;
}

export function legionRoleClaimBridge(): LegionRoleClaimBridge {
  return envoyPluginInterface().roleClaim;
}

function boundInstance(sessionID: string, what: string): LegionRoleClaimInstance {
  const { instances } = legionRoleClaimBridge();
  const instance =
    instances.findLast((candidate) => candidate.sessionID() === sessionID) ?? instances.at(-1);
  if (instance === undefined) throw new Error(`Envoy has no bound instance for ${what}`);
  return instance;
}

export async function claimEnvoyRole(
  sessionID: string,
  role: string,
  context?: SessionContext,
  replaces?: string,
  retryState?: RoleClaimRetryState
): Promise<void> {
  legionRoleClaimBridge().managedSessions.add(sessionID);
  await boundInstance(sessionID, "a role claim").claim(
    sessionID,
    role,
    context,
    replaces,
    retryState
  );
}

export async function subscribeLegionNotice(
  sessionID: string,
  topic: string,
  context: SessionContext | undefined,
  whileHolding: string
): Promise<void> {
  await boundInstance(sessionID, "a notice subscription").subscribe(
    sessionID,
    topic,
    context,
    whileHolding
  );
}

export function onEnvoyRoleRegained(
  listener: (role: string, reason: RoleRegainReason) => Promise<void>
): void {
  legionRoleClaimBridge().regained = listener;
}
