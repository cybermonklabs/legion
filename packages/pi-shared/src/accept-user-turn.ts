import { IDEMPOTENCY_KEY_REUSED, NO_ROUTE_RETRY_LONGEST_MS } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import {
  type DispatchDelivery,
  isUserTurnCandidate,
  type RenderInboundResult,
} from "@legion/envoy-client/delivery";
import {
  type DispatchClient,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchWriteLandedError,
  refusedForGood,
} from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";
import { type AcceptedUserTurn, handledAttemptKey } from "./dispatch-user-turn";

export { isUserTurnCandidate };

const ACCEPT_TIMEOUT_MS = 10_000;

/** How long a take waits on Dispatch before its frame arrives as a card. A comment's take alone can
 *  reach a process of a build without its route, so it alone has time for the waits between sends. */
export const USER_TURN_ACCEPT_TIMEOUT_MS: Readonly<Record<DispatchDelivery["resource"], number>> = {
  message: ACCEPT_TIMEOUT_MS,
  comment: ACCEPT_TIMEOUT_MS + NO_ROUTE_RETRY_LONGEST_MS,
};

/** Dispatch's refusal of a take of an attempt that a Stop of this session withdrew first. */
export const ACCEPT_WITHDRAWN = "ACCEPT_WITHDRAWN";

export type UserTurnRefusal =
  | { readonly reason: "handled"; readonly delivery: DispatchDelivery }
  | { readonly reason: "already-accepted"; readonly delivery: DispatchDelivery }
  | { readonly reason: "withdrawn"; readonly delivery: DispatchDelivery }
  | { readonly reason: "no-body"; readonly delivery: DispatchDelivery }
  | {
      readonly reason: "landed";
      readonly delivery: DispatchDelivery;
      readonly error: DispatchWriteLandedError;
    }
  | { readonly reason: "failed"; readonly delivery: DispatchDelivery; readonly error: unknown };

export class TakeUnansweredError extends Error {
  override readonly name = "TakeUnansweredError";

  constructor(cause: unknown) {
    super(`Dispatch has not answered the take of this message: ${messageFor(cause)}`, { cause });
  }
}

class RetainedTakeError extends Error {}

const canStillBeAnswered = (error: unknown): boolean =>
  !(
    error instanceof RetainedTakeError ||
    error instanceof DispatchWriteLandedError ||
    refusedForGood(error)
  );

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

const AcceptedPostSchema = /* @__PURE__ */ lazySchema("AcceptedPostSchema", () =>
  z.object({
    id: z.string(),
    body: z.string(),
    delivery: z.enum(["aside", "steer"]),
  })
);

const RetainedAccept = /* @__PURE__ */ lazySchema("RetainedAccept", () =>
  AcceptedPostSchema.extend({
    session_id: z.string(),
    attempt: z.number().int(),
    accepted_at: z.string().min(1),
    accepted_as: z.literal("user_turn"),
  })
);

const refusalGivesNoTurn: Readonly<Record<string, true>> = {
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

function givesNoTurn(error: unknown, requestIsNew: boolean): boolean {
  return (
    (requestIsNew && error instanceof DispatchNoRouteError) ||
    (error instanceof DispatchServiceError &&
      error.fromDispatch &&
      Object.hasOwn(refusalGivesNoTurn, error.code))
  );
}

function keyGivesNoAnswer(error: unknown): boolean {
  return (
    error instanceof DispatchWriteLandedError ||
    (error instanceof DispatchServiceError &&
      error.fromDispatch &&
      error.code === IDEMPOTENCY_KEY_REUSED)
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

function isWithdrawn(accepted: unknown): boolean {
  return (
    typeof accepted === "object" &&
    accepted !== null &&
    "withdrawn_at" in accepted &&
    accepted.withdrawn_at != null
  );
}

function wasAcceptedBefore(accepted: unknown): boolean {
  return (
    typeof accepted === "object" &&
    accepted !== null &&
    "already_accepted" in accepted &&
    accepted.already_accepted === true
  );
}

function turnFromAccept(accepted: unknown): AcceptedUserTurn | undefined {
  const parsed = AcceptedPostSchema.safeParse(accepted);
  if (!parsed.success) return undefined;
  return { body: parsed.data.body, messageId: parsed.data.id, mode: parsed.data.delivery };
}

/**
 * Takes a person's direct Send or Aside as this session's turn. It answers the turn Dispatch
 * accepted; `"withdrawn"` when a Stop of this session withdrew the attempt first, which Dispatch
 * says by refusing the take, or in the attempt that it accepted all the same, so the session
 * dropped the post and shows it neither as a turn nor as a card;
 * and undefined for any other refusal or failure, after which the frame arrives as a card. A
 * retained request is forgotten only when Dispatch's answer proves that it gives this session no
 * turn, which is so too where an earlier accept took the attempt. No route proves that for the
 * delivery that made the request alone: a take sent for an earlier delivery of the frame can be
 * stored though its answer was lost.
 *
 * A request that was retained before this delivery never led to a turn, so it gives one also where
 * Dispatch says that it accepted the attempt before. Where its key can no longer get the answer,
 * the take goes again under a new key, without the first-handling proof, which holds for the
 * retained key alone.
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
  let requestIsNew = false;
  if (options.retained !== undefined) {
    options.checkRecipient();
    request = await options.retained.request(
      delivery,
      handled
        ? undefined
        : () => {
            requestIsNew = true;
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
  const endAsWithdrawn = async () => {
    if (request !== undefined) await options.retained?.forget(delivery);
    options.warn({ delivery, reason: "withdrawn" });
    return "withdrawn" as const;
  };
  if (!handled) await options.handle(key, delivery);
  try {
    options.checkRecipient();
    const dispatch = await options.dispatch(USER_TURN_ACCEPT_TIMEOUT_MS[delivery.resource]);
    if (dispatch === undefined) {
      if (request !== undefined)
        throw new RetainedTakeError("The retained Dispatch acceptance has no session credential");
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
    const send = async (
      proof: { readonly token: string; readonly key: string } | undefined,
      requestKey: string | undefined
    ): Promise<unknown> => {
      const args = [
        delivery.id,
        delivery.attempt,
        {
          actor: { id: options.actorId, kind: "session" as const },
          ...(proof === undefined ? {} : { firstHandling: proof }),
        },
        options.checkRecipient,
        timing,
        requestKey,
      ] as const;
      if (delivery.resource === "comment") {
        const { comment_id: id, ...answer } = await dispatch.acceptCommentDelivery(...args);
        return { id, ...answer };
      }
      const { message_id: id, ...answer } = await dispatch.acceptMessageDelivery(...args);
      return { id, ...answer };
    };
    const wasRetained = request !== undefined && !requestIsNew;
    let accepted: unknown;
    try {
      accepted = await send(firstHandling, request?.key);
    } catch (error) {
      if (!wasRetained || !keyGivesNoAnswer(error)) throw error;
      accepted = await send(undefined, crypto.randomUUID());
    }
    if (request !== undefined) {
      const owner = RetainedAccept.safeParse(accepted);
      if (
        !owner.success ||
        owner.data.session_id !== options.actorId ||
        owner.data.id !== delivery.id ||
        owner.data.attempt !== delivery.attempt
      ) {
        throw new RetainedTakeError(
          "The retained Dispatch acceptance does not prove this session's attempt"
        );
      }
    }
    if (isWithdrawn(accepted)) return await endAsWithdrawn();
    if (wasAcceptedBefore(accepted) && !wasRetained) {
      if (request !== undefined) await options.retained?.forget(delivery);
      options.warn({ delivery, reason: "already-accepted" });
      return undefined;
    }
    const turn = turnFromAccept(accepted);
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
      return await endAsWithdrawn();
    }
    if (request !== undefined) {
      if (!givesNoTurn(error, requestIsNew)) {
        options.checkRecipient();
        throw canStillBeAnswered(error) ? new TakeUnansweredError(error) : error;
      }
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
