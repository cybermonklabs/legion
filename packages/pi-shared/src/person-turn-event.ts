/**
 * person-turn-event: the typed contract for person-turn events delivered
 * through host-abi from an Envoy plugin to a Dispatch subscriber.
 *
 * Both Claude Code and Codex use this contract. The Envoy plugin (server)
 * delivers person-turn events carrying the DispatchDelivery and envelope
 * fields that acceptUserTurn requires. The Dispatch plugin (subscriber)
 * runs the full acceptance policy and returns a disposition.
 *
 * The event carries enough data to reconstruct a RenderInboundResult and
 * call acceptUserTurn without a second round trip. This is the "one host
 * action across the boundary" — the envoy plugin sends one event per
 * person turn; the dispatch plugin runs the acceptance and returns one
 * disposition.
 *
 * Shape decisions follow from acceptUserTurn's requirements:
 *   - delivery carries all DispatchDelivery fields (id, attempt, mode,
 *     resource, replyFields, issueKey, body, broadcastId, direct) so
 *     isUserTurnCandidate and the HTTP accept call can work.
 *   - envelope.source and actor.kind are required for isUserTurnCandidate.
 *   - frame carries storedAt and receivedAtMonotonicMs for timing (but
 *     NOT claimFirstHandling, which is a closure and cannot cross a
 *     process boundary — the subscriber creates its own proof key).
 *   - content is the rendered text for display, separate from delivery.body.
 *   - conversation scopes the turn to a launcher conversation.
 */
import type { DispatchDelivery } from "@legion/envoy-client/delivery";

/** The event data the Envoy plugin delivers to the Dispatch subscriber. */
export interface PersonTurnEvent {
  readonly type: "person-turn";
  /** The rendered text content, for display. */
  readonly content: string;
  /** The session this event targets. */
  readonly session: string;
  /** The launcher conversation ID. */
  readonly conversation: string;
  /**
   * The DispatchDelivery from the inbound frame. The subscriber uses it
   * to call acceptUserTurn (which calls dispatch.acceptMessageDelivery
   * or dispatch.acceptCommentDelivery).
   */
  readonly delivery: DispatchDelivery;
  /**
   * The envelope source. isUserTurnCandidate requires envelope.source === "dispatch".
   */
  readonly envelopeSource: string;
  /**
   * The Dispatch actor. isUserTurnCandidate requires actor.kind === "user".
   */
  readonly actor: { readonly kind: string; readonly id?: string };
  /**
   * Frame timing from the NATS consumer. Used by acceptUserTurn for
   * acceptance timing. claimFirstHandling cannot cross process boundaries
   * (it's a closure), so the subscriber creates its own proof key.
   */
  readonly frame?: {
    readonly storedAt: string;
    readonly receivedAtMonotonicMs: number;
  };
}

/** Discriminated union disposition the subscriber returns. */
export type PersonTurnDisposition =
  | PersonTurnAccepted
  | PersonTurnRefused
  | PersonTurnWithdrawn;

export interface PersonTurnAccepted {
  readonly kind: "accepted";
  /** The delivery.id (message or comment ID). */
  readonly messageId: string;
  /** The accepted turn's body, from Dispatch's response. */
  readonly body: string;
  /** The accepted turn's mode. */
  readonly mode: "aside" | "steer";
  /** The conversation at acceptance time. */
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

/**
 * Subscriber lifecycle phases.
 *
 * The Dispatch plugin tracks these for the live view. The Envoy gate
 * uses the host-abi server's everSubscribed set to distinguish
 * standalone (NO_SUBSCRIBER) from disconnected (SUBSCRIBER_DISCONNECTED).
 *
 * Paths:
 *   not-started -> connecting -> connected -> disconnected (socket drop)
 *                             -> failed (bind or subscribe rejected)
 */
export type SubscriberPhase =
  | "not-started"
  | "connecting"
  | "connected"
  | "disconnected"
  | "failed";

/**
 * The live projection the dispatch_status tool returns.
 *
 * Fields:
 *   session       — the session ID this plugin serves
 *   conversation  — from host-abi conversation method
 *   subscriber    — the lifecycle phase of the host-abi subscriber connection
 *   turns         — count of accepted turns and last accepted turn detail
 *   lastRefused   — the last refused person-turn
 */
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

/**
 * Host-abi method names the Dispatch plugin calls on the Envoy server.
 *
 * Both Claude Code and Codex expose these on their host-abi server.
 */
export const HOST_ABI_METHODS = {
  conversation: "conversation",
  turnState: "turn-state",
} as const;

/**
 * Reconstruct the minimal RenderInboundResult that isUserTurnCandidate
 * and acceptUserTurn need from a PersonTurnEvent.
 */
export function renderFromEvent(event: PersonTurnEvent) {
  return {
    skip: false,
    content: event.content,
    envelope: { source: event.envelopeSource },
    dispatchActor: event.actor,
    delivery: event.delivery,
  };
}
