import { NO_ROUTE_RETRY_DELAYS_MS } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import {
  type DispatchClient,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http";
import { z } from "zod";
import { type AcceptedUserTurn, handledAttemptKey } from "./dispatch-user-turn";

const ACCEPT_TIMEOUT_MS = 10_000;

/** How long a take waits on Dispatch before its frame arrives as a card. A comment's take alone can
 *  reach a process of a build without its route, so it alone has time for the waits between sends. */
export const USER_TURN_ACCEPT_TIMEOUT_MS: Readonly<Record<DispatchDelivery["resource"], number>> = {
  message: ACCEPT_TIMEOUT_MS,
  comment:
    ACCEPT_TIMEOUT_MS + NO_ROUTE_RETRY_DELAYS_MS.reduce((total, delay) => total + delay * 1.25, 0),
};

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

export interface RetainedUserTurnRequest {
  readonly key: string;
  readonly proof?: string | undefined;
  readonly timing?:
    | {
        readonly envoy_stored_at: string;
        readonly plugin_receipt_to_accept_ms: number;
      }
    | undefined;
}

export interface UserTurnAcceptance {
  readonly request: (
    delivery: DispatchDelivery,
    create?: () => RetainedUserTurnRequest
  ) => Promise<RetainedUserTurnRequest | undefined>;
  readonly forget: (delivery: DispatchDelivery) => Promise<void>;
}

export interface UserTurnAcceptOptions {
  readonly rendered: RenderInboundResult;
  readonly frame?: UserTurnAcceptFrame | undefined;
  readonly handled: (key: string) => boolean;
  readonly handle: (key: string, delivery: DispatchDelivery) => void | Promise<void>;
  readonly dispatch: (timeoutMs: number) => Promise<DispatchClient | undefined>;
  readonly actorId: string;
  readonly checkRecipient: () => void;
  readonly warn: (refusal: UserTurnRefusal) => void;
  readonly retained?: UserTurnAcceptance | undefined;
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

const ACCEPTED_DELIVERY_SCHEMAS = {
  message: /* @__PURE__ */ lazySchema("AcceptedMessageDeliverySchema", () =>
    z
      .object({
        message_id: z.string(),
        body: z.string(),
        delivery: z.enum(["aside", "steer"]),
      })
      .transform(({ message_id, ...turn }) => ({ id: message_id, ...turn }))
  ),
  comment: /* @__PURE__ */ lazySchema("AcceptedCommentDeliverySchema", () =>
    z
      .object({
        comment_id: z.string(),
        body: z.string(),
        delivery: z.enum(["aside", "steer"]),
      })
      .transform(({ comment_id, ...turn }) => ({ id: comment_id, ...turn }))
  ),
} as const;

const RETAINED_ACCEPT_SCHEMAS = {
  message: /* @__PURE__ */ lazySchema("RetainedMessageAcceptSchema", () =>
    z
      .object({
        message_id: z.string(),
        body: z.string(),
        delivery: z.enum(["aside", "steer"]),
        session_id: z.string(),
        attempt: z.number().int(),
        accepted_at: z.string().min(1),
        accepted_as: z.literal("user_turn"),
      })
      .transform(({ message_id, ...rest }) => ({ id: message_id, ...rest }))
  ),
  comment: /* @__PURE__ */ lazySchema("RetainedCommentAcceptSchema", () =>
    z
      .object({
        comment_id: z.string(),
        body: z.string(),
        delivery: z.enum(["aside", "steer"]),
        session_id: z.string(),
        attempt: z.number().int(),
        accepted_at: z.string().min(1),
        accepted_as: z.literal("user_turn"),
      })
      .transform(({ comment_id, ...rest }) => ({ id: comment_id, ...rest }))
  ),
} as const;

const acceptDidNotLand: Readonly<Record<string, true>> = {
  // Another attempt was taken, or an earlier request of ours whose answer nobody got. Neither showed this frame.
  ACCEPT_ALREADY_ACCEPTED: true,
  ACCEPT_FAILED: true,
  ACCEPT_NOT_ASIDE_OR_STEER: true,
  ACCEPT_NOT_DIRECT: true,
  ACCEPT_NOT_REQUESTED_BY_AUTHOR: true,
  ACCEPT_NOT_REQUESTED_BY_PERSON: true,
  ACCEPT_NOT_WRITTEN_BY_PERSON: true,
  ACCEPT_STALE: true,
  ACCEPT_SUPERSEDED: true,
  ACCEPT_WRITTEN_BY_AGENT: true,
  COMMENT_HAS_NO_OWNER: true,
};

function takeDidNotLand(error: unknown): boolean {
  return (
    error instanceof DispatchNoRouteError ||
    (error instanceof DispatchServiceError &&
      error.fromDispatch &&
      Object.hasOwn(acceptDidNotLand, error.code))
  );
}

function acceptanceTiming(
  frame: UserTurnAcceptFrame | undefined
): RetainedUserTurnRequest["timing"] {
  const elapsedMs =
    frame === undefined ? undefined : performance.now() - frame.receivedAtMonotonicMs;
  return frame !== undefined &&
    elapsedMs !== undefined &&
    Number.isFinite(elapsedMs) &&
    elapsedMs >= 0
    ? { envoy_stored_at: frame.storedAt, plugin_receipt_to_accept_ms: elapsedMs }
    : undefined;
}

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
  const handled = options.handled(key);
  let request: RetainedUserTurnRequest | undefined;
  if (options.retained !== undefined) {
    options.checkRecipient();
    request = await options.retained.request(
      delivery,
      handled
        ? undefined
        : () => {
            const timing = acceptanceTiming(options.frame);
            const proof = options.frame?.claimFirstHandling?.();
            return { key: proof?.key ?? crypto.randomUUID(), proof: proof?.token, timing };
          }
    );
  }
  if (handled && request === undefined) {
    options.warn({ delivery, reason: "handled" });
    return undefined;
  }
  if (!handled) await options.handle(key, delivery);
  try {
    options.checkRecipient();
    const dispatch = await options.dispatch(USER_TURN_ACCEPT_TIMEOUT_MS[delivery.resource]);
    if (dispatch === undefined) {
      if (request !== undefined)
        throw new Error("The retained Dispatch acceptance has no session credential");
      return undefined;
    }
    options.checkRecipient();
    const timing = request === undefined ? acceptanceTiming(options.frame) : request.timing;
    const firstHandling =
      request === undefined
        ? options.frame?.claimFirstHandling?.()
        : request.proof === undefined
          ? undefined
          : { token: request.proof, key: request.key };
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
            timing,
            request?.key
          )
        : await dispatch.acceptMessageDelivery(
            delivery.id,
            delivery.attempt,
            take,
            options.checkRecipient,
            timing,
            request?.key
          );
    if (request !== undefined) {
      const owner = RETAINED_ACCEPT_SCHEMAS[delivery.resource].safeParse(accepted);
      if (
        !owner.success ||
        owner.data.session_id !== options.actorId ||
        owner.data.id !== delivery.id ||
        owner.data.attempt !== delivery.attempt
      ) {
        throw new Error("The retained Dispatch acceptance does not prove this session's attempt");
      }
    }
    const turn = turnFromAccept(delivery.resource, accepted);
    if (turn === undefined) {
      options.warn({ delivery, reason: "no-body" });
      return undefined;
    }
    return { delivery, turn };
  } catch (error) {
    if (
      error instanceof DispatchServiceError &&
      error.fromDispatch &&
      error.status === 409 &&
      error.code === ACCEPT_WITHDRAWN
    ) {
      if (request !== undefined) await options.retained?.forget(delivery);
      options.warn({ delivery, reason: "withdrawn" });
      return "withdrawn";
    }
    if (request !== undefined) {
      if (!takeDidNotLand(error)) throw error;
      await options.retained?.forget(delivery);
    }
    options.warn(
      error instanceof DispatchWriteLandedError
        ? { delivery, error, reason: "landed" }
        : { delivery, error, reason: "failed" }
    );
    return undefined;
  }
}
