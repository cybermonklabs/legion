/**
 * person-turn-event: the typed contract for person-turn events delivered
 * through host-abi from an Envoy plugin to a Dispatch subscriber.
 *
 * Both Claude Code and Codex use this contract. The Envoy plugin (server)
 * delivers person-turn events carrying the DispatchDelivery and envelope
 * fields that acceptUserTurn requires. The Dispatch plugin (subscriber)
 * runs the full acceptance policy and returns a typed disposition.
 *
 * Shape decisions follow from acceptUserTurn's requirements:
 *   - delivery carries all DispatchDelivery fields so isUserTurnCandidate
 *     and the HTTP accept call can work.
 *   - envelope.source and actor are authoritative from the frame, never
 *     fabricated as fallbacks. If either is absent the event is not a
 *     person turn.
 *   - firstHandling (key + token) is claimed ONCE on the envoy side
 *     from the NATS consumer frame and sent with the event. The
 *     subscriber cannot call claimFirstHandling across a process boundary.
 *   - frame.storedAt carries the NATS stored time for timing.
 *   - content is the rendered text for display, separate from delivery.body.
 *   - conversation scopes the turn to a launcher conversation.
 *   - generation tracks the envoy plugin's identity generation so the
 *     subscriber can detect stale events after a session change.
 */
import type { DispatchDelivery } from "@legion/envoy-client/delivery";

/** The event data the Envoy plugin delivers to the Dispatch subscriber. */
export interface PersonTurnEvent {
  readonly type: "person-turn";
  /** The rendered text content, for display. */
  readonly content: string;
  /** The session this event targets. */
  readonly session: string;
  /** The envoy identity generation (increments on session change). Optional until the session-change tracking is wired. */
  readonly generation?: number;
  /** The launcher conversation ID at event creation time. */
  readonly conversation: string;
  /**
   * The DispatchDelivery from the inbound frame. The subscriber uses it
   * to call acceptUserTurn (which calls dispatch.acceptMessageDelivery
   * or dispatch.acceptCommentDelivery).
   */
  readonly delivery: DispatchDelivery;
  /**
   * The envelope source from the inbound frame. isUserTurnCandidate
   * requires envelope.source === "dispatch". This is authoritative —
   * the gate must NOT fabricate a fallback.
   */
  readonly envelopeSource: string;
  /**
   * The Dispatch actor from the inbound frame. isUserTurnCandidate
   * requires actor.kind === "user". This is authoritative — the gate
   * must NOT fabricate a fallback.
   */
  readonly actor: { readonly kind: string; readonly id?: string };
  /**
   * First-handling proof, claimed once on the envoy side from the NATS
   * consumer frame's claimFirstHandling(). Absent when the frame does
   * not carry a first-handling epoch. The subscriber passes this to
   * acceptUserTurn so it reaches Dispatch in the HTTP call without
   * the subscriber needing the closure.
   */
  readonly firstHandling?: {
    readonly key: string;
    readonly token: string;
  };
  /**
   * NATS stored time from the consumer frame, for acceptance timing.
   */
  readonly storedAt?: string;
}

/**
 * Discriminated union disposition the subscriber returns.
 * The gate consumes this to decide TurnDelivery behavior:
 *   - accepted: run TurnDelivery with the accepted body
 *   - refused: nak so NATS redelivers
 *   - withdrawn: drop the event (do NOT retry)
 */
export type PersonTurnDisposition =
  | PersonTurnAccepted
  | PersonTurnRefused
  | PersonTurnWithdrawn;

export interface PersonTurnAccepted {
  readonly kind: "accepted";
  /** The delivery.id (message or comment ID). */
  readonly messageId: string;
  /**
   * The accepted turn's body from Dispatch's response. This may differ
   * from the original rendered content. The gate must use this body
   * for TurnDelivery blocks, not the original.
   */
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
 * The canonical lifecycle comes from HostCleanup33's host-abi:
 *   - everSubscribed tracks whether a subscriber was ever connected
 *   - onClose transitions connected -> disconnected
 *
 * The Dispatch plugin tracks these for the live view. The Envoy gate
 * uses everSubscribed to distinguish:
 *   - NO_SUBSCRIBER + never subscribed = explicit standalone (bypass)
 *   - NO_SUBSCRIBER + was subscribed = wait/redeliver (nak)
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
 */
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

/**
 * Parse a typed PersonTurnDisposition from a HostAbiDisposition's result
 * field. Returns undefined if the result is not a valid disposition.
 */
export function parseDisposition(result: unknown): PersonTurnDisposition | undefined {
  if (result === null || result === undefined || typeof result !== "object") return undefined;
  const r = result as Record<string, unknown>;
  if (r.kind === "accepted" && typeof r.messageId === "string" && typeof r.body === "string") {
    return result as PersonTurnAccepted;
  }
  if (r.kind === "refused" && typeof r.messageId === "string" && typeof r.reason === "string") {
    return result as PersonTurnRefused;
  }
  if (r.kind === "withdrawn" && typeof r.messageId === "string") {
    return result as PersonTurnWithdrawn;
  }
  return undefined;
}

// ---- Host-abi lifecycle types (from HostInterface 6013526d) ----
// These types are defined here locally so the dispatch plugin can use
// them without depending on host-abi source changes that HostCleanup33
// owns. When the host-abi package exports these, switch to re-exports.

/**
 * Delivery mode for host-abi registration.
 *   - "subscriber": the registrant subscribes to person-turn events
 *   - "standalone": the host runs without a subscriber; deliver()
 *     rejects with STANDALONE code
 */
export type HostAbiDeliveryMode = "subscriber" | "standalone";

/**
 * Lifecycle event types pushed by the host-abi server to watchers.
 *   - "registered": a subscriber registered for this session
 *   - "unregistered": the subscriber unregistered
 *   - "generation_replaced": the session's generation changed
 */
export type HostAbiLifecycleType = "registered" | "unregistered" | "generation_replaced";

/** A lifecycle event pushed from the host-abi server. */
export interface HostAbiLifecycleEvent {
  readonly type: HostAbiLifecycleType;
  readonly generation: number;
}

/** Handler for lifecycle events from watchSession. */
export type HostAbiLifecycleHandler = (event: HostAbiLifecycleEvent) => void;
