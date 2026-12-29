import type { DispatchDelivery } from "@legion/envoy-client/delivery";

export interface PersonTurnEvent {
  readonly type: "person-turn";
  readonly content: string;
  readonly session: string;
  readonly conversation: string;
  readonly delivery: DispatchDelivery;
  readonly envelopeSource: string;
  readonly actor: { readonly kind: string; readonly id?: string };
  readonly frame?: {
    readonly storedAt: string;
    readonly receivedAtMonotonicMs: number;
  };
}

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
