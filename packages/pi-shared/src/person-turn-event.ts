import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import type { RetainedUserTurnRequest } from "./accept-user-turn";

interface PersonTurnEventBase {
  readonly type: "person-turn";
  readonly content: string;
  readonly session: string;
  readonly conversation: string;
  readonly delivery: DispatchDelivery;
  readonly envelopeSource: string;
  readonly actor: { readonly kind: string; readonly id?: string };
}

export interface ChannelPersonTurnEvent extends PersonTurnEventBase {
  readonly generation: number;
  readonly storedAt?: string;
  readonly firstHandling?: {
    readonly key: string;
    readonly token: string;
  };
}

export interface CodexPersonTurnEvent extends PersonTurnEventBase {
  readonly request: RetainedUserTurnRequest;
}

export type PersonTurnEvent = ChannelPersonTurnEvent | CodexPersonTurnEvent;

export type PersonTurnDisposition = PersonTurnAccepted | PersonTurnRefused | PersonTurnWithdrawn;

export interface PersonTurnAccepted {
  readonly kind: "accepted";
  readonly messageId: string;
  readonly body: string;
  readonly mode: "aside" | "steer";
  readonly conversation: string;
}

export interface PersonTurnRefused {
  readonly kind: "refused";
  readonly messageId: string;
  readonly reason: string;
}

export interface PersonTurnWithdrawn {
  readonly kind: "withdrawn";
  readonly messageId: string;
}

export function renderFromEvent(event: PersonTurnEvent) {
  return {
    skip: false,
    content: event.content,
    envelope: { source: event.envelopeSource },
    dispatchActor: event.actor,
    delivery: event.delivery,
  };
}

export function parseDisposition(result: unknown): PersonTurnDisposition | undefined {
  if (result === null || result === undefined || typeof result !== "object") return undefined;
  const r = result as Record<string, unknown>;
  // biome-ignore-start lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access on an index signature.
  if (typeof r["messageId"] !== "string" || !r["messageId"].trim()) return undefined;
  if (
    r["kind"] === "accepted" &&
    typeof r["body"] === "string" &&
    (r["mode"] === "aside" || r["mode"] === "steer") &&
    typeof r["conversation"] === "string"
  ) {
    return result as PersonTurnAccepted;
  }
  if (r["kind"] === "refused" && typeof r["reason"] === "string") {
    return result as PersonTurnRefused;
  }
  if (r["kind"] === "withdrawn") {
    return result as PersonTurnWithdrawn;
  }
  // biome-ignore-end lint/complexity/useLiteralKeys: see above
  return undefined;
}
