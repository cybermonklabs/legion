import type { DispatchDelivery } from "@legion/envoy-client/delivery";

/** Fields common to every person-turn event, regardless of host. */
interface PersonTurnEventBase {
  readonly type: "person-turn";
  readonly content: string;
  readonly session: string;
  readonly conversation: string;
  readonly delivery: DispatchDelivery;
  readonly envelopeSource: string;
  readonly actor: { readonly kind: string; readonly id?: string };
}

/** Claude Code variant: carries the subscription generation and optional first-handling claim. */
export interface ChannelPersonTurnEvent extends PersonTurnEventBase {
  readonly generation: number;
  readonly storedAt?: string;
  readonly firstHandling?: {
    readonly key: string;
    readonly token: string;
  };
}

/** Codex variant: carries the optional frame with timing data from the accept pipeline. */
export interface CodexPersonTurnEvent extends PersonTurnEventBase {
  readonly frame?: {
    readonly storedAt: string;
    readonly receivedAtMonotonicMs: number;
  };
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

export type SubscriberPhase =
  | "not-started"
  | "connecting"
  | "connected"
  | "disconnected"
  | "failed";

export interface DispatchLiveView {
  readonly session: string;
  readonly generation?: number;
  readonly conversation: unknown;
  readonly subscriber: SubscriberPhase;
  readonly turns: {
    readonly accepted: number;
    readonly last?: {
      readonly messageId: string;
      readonly mode: "aside" | "steer";
      readonly at: number;
    };
  };
  readonly lastRefused?: {
    readonly messageId: string;
    readonly reason: string;
    readonly at: number;
  };
}

export const HOST_ABI_METHODS = {
  conversation: "conversation",
  turnState: "turn-state",
} as const;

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
  // biome-ignore lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access on an index signature.
  if (
    r["kind"] === "accepted" &&
    typeof r["messageId"] === "string" &&
    typeof r["body"] === "string" &&
    typeof r["mode"] === "string" &&
    typeof r["conversation"] === "string"
  ) {
    return result as PersonTurnAccepted;
  }
  if (
    r["kind"] === "refused" &&
    typeof r["messageId"] === "string" &&
    typeof r["reason"] === "string"
  ) {
    return result as PersonTurnRefused;
  }
  if (r["kind"] === "withdrawn" && typeof r["messageId"] === "string") {
    return result as PersonTurnWithdrawn;
  }
  // biome-ignore-end lint/complexity/useLiteralKeys: see above
  return undefined;
}

export function bypassesSubscriber(delivery: {
  readonly body: string;
  readonly mode: string;
}): boolean {
  return delivery.body.startsWith("/") || delivery.mode === "btw";
}
