import { NO_ROUTE_RETRY_DELAYS_MS } from "@legion/contracts";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http";
import { z } from "zod";
import { type AcceptedUserTurn, handledAttemptKey } from "./dispatch-user-turn";

export const USER_TURN_ACCEPT_TIMEOUT_MS =
  10_000 + NO_ROUTE_RETRY_DELAYS_MS.reduce((total, delay) => total + delay * 1.25, 0);

/** Dispatch's refusal of a take of an attempt that a Stop of this session withdrew first. */
export const ACCEPT_WITHDRAWN = "ACCEPT_WITHDRAWN";

export type UserTurnRefusal =
  | { readonly reason: "handled"; readonly delivery: DispatchDelivery }
  | { readonly reason: "withdrawn"; readonly delivery: DispatchDelivery }
  | { readonly reason: "no-body"; readonly delivery: DispatchDelivery }
  | {
      readonly reason: "landed";
      readonly delivery: DispatchDelivery;
      readonly error: DispatchWriteLandedError;
    }
  | { readonly reason: "failed"; readonly delivery: DispatchDelivery; readonly error: unknown };

export interface AcceptedUserTurnDelivery {
  readonly delivery: DispatchDelivery;
  readonly turn: AcceptedUserTurn;
}

export type UserTurnAcceptFrame = Pick<
  ConsumerFrame,
  "storedAt" | "receivedAtMonotonicMs" | "claimFirstHandling"
>;

export interface UserTurnAcceptOptions {
  readonly rendered: RenderInboundResult;
  readonly frame?: UserTurnAcceptFrame | undefined;
  readonly handled: (key: string) => boolean;
  readonly handle: (key: string, delivery: DispatchDelivery) => void | Promise<void>;
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  readonly actorId: string;
  readonly checkRecipient: () => void;
  readonly warn: (refusal: UserTurnRefusal) => void;
}

export function isUserTurnCandidate(
  rendered: RenderInboundResult
): rendered is RenderInboundResult & { readonly delivery: DispatchDelivery } {
  const { delivery } = rendered;
  if (delivery === undefined) return false;
  const { target } = delivery.replyFields;
  return (
    rendered.envelope?.source === "dispatch" &&
    (delivery.resource === "message" ||
      (delivery.direct === true && target?.startsWith("session:") === true)) &&
    delivery.issueKey === null &&
    delivery.broadcastId === undefined &&
    rendered.dispatchActor?.kind === "user" &&
    (delivery.mode === "aside" || delivery.mode === "steer")
  );
}

const acceptedTurn = { body: z.string(), delivery: z.enum(["aside", "steer"]) };
const ACCEPTED_DELIVERY_SCHEMAS = {
  message: z
    .object({ ...acceptedTurn, message_id: z.string() })
    .transform(({ message_id, ...turn }) => ({ id: message_id, ...turn })),
  comment: z
    .object({ ...acceptedTurn, comment_id: z.string() })
    .transform(({ comment_id, ...turn }) => ({ id: comment_id, ...turn })),
} as const;

function turnFromAccept(
  resource: DispatchDelivery["resource"],
  accepted: unknown
): AcceptedUserTurn | undefined {
  const parsed = ACCEPTED_DELIVERY_SCHEMAS[resource].safeParse(accepted);
  if (!parsed.success) return undefined;
  return { body: parsed.data.body, messageId: parsed.data.id, mode: parsed.data.delivery };
}

/**
 * Takes a person's direct Send or Aside as this session's turn. It answers the turn Dispatch
 * accepted; `"withdrawn"` when Dispatch refused the take because a Stop of this session withdrew
 * the attempt first, so the session dropped the post and shows it neither as a turn nor as a card;
 * and undefined for any other refusal or failure, after which the frame arrives as a card.
 */
export async function acceptUserTurn(
  options: UserTurnAcceptOptions
): Promise<AcceptedUserTurnDelivery | "withdrawn" | undefined> {
  const { rendered } = options;
  if (!isUserTurnCandidate(rendered)) return undefined;
  const { delivery } = rendered;
  const key = handledAttemptKey(delivery.id, delivery.attempt);
  if (options.handled(key)) {
    options.warn({ delivery, reason: "handled" });
    return undefined;
  }
  await options.handle(key, delivery);
  try {
    options.checkRecipient();
    const dispatch = await options.dispatch();
    if (dispatch === undefined) return undefined;
    options.checkRecipient();
    const { frame } = options;
    const elapsedMs =
      frame === undefined ? undefined : performance.now() - frame.receivedAtMonotonicMs;
    const timing =
      frame !== undefined && elapsedMs !== undefined && Number.isFinite(elapsedMs) && elapsedMs >= 0
        ? { envoy_stored_at: frame.storedAt, plugin_receipt_to_accept_ms: elapsedMs }
        : undefined;
    const firstHandling = frame?.claimFirstHandling?.();
    const take = {
      actor: { id: options.actorId, kind: "session" as const },
      ...(firstHandling === undefined ? {} : { firstHandling }),
    };
    const accepted =
      delivery.resource === "comment"
        ? await dispatch.acceptCommentDelivery(
            delivery.id,
            delivery.attempt,
            take,
            options.checkRecipient,
            timing
          )
        : await dispatch.acceptMessageDelivery(
            delivery.id,
            delivery.attempt,
            take,
            options.checkRecipient,
            timing
          );
    const turn = turnFromAccept(delivery.resource, accepted);
    if (turn === undefined) {
      options.warn({ delivery, reason: "no-body" });
      return undefined;
    }
    return { delivery, turn };
  } catch (error) {
    if (
      error instanceof DispatchServiceError &&
      error.status === 409 &&
      error.code === ACCEPT_WITHDRAWN
    ) {
      options.warn({ delivery, reason: "withdrawn" });
      return "withdrawn";
    }
    options.warn(
      error instanceof DispatchWriteLandedError
        ? { delivery, error, reason: "landed" }
        : { delivery, error, reason: "failed" }
    );
    return undefined;
  }
}
