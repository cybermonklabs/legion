import { lazySchema } from "@legion/contracts/lazy-schema";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http";
import { z } from "zod";
import { type AcceptedUserTurn, handledAttemptKey } from "./dispatch-user-turn";

export type UserTurnRefusal =
  | { readonly reason: "handled"; readonly delivery: DispatchDelivery }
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
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  readonly actorId: string;
  readonly checkRecipient: () => void;
  readonly warn: (refusal: UserTurnRefusal) => void;
  readonly retained?: UserTurnAcceptance | undefined;
}

export function isUserTurnCandidate(
  rendered: RenderInboundResult
): rendered is RenderInboundResult & { readonly delivery: DispatchDelivery } {
  const { delivery } = rendered;
  return (
    rendered.envelope?.source === "dispatch" &&
    delivery?.resource === "message" &&
    delivery.issueKey === null &&
    delivery.broadcastId === undefined &&
    rendered.dispatchActor?.kind === "user" &&
    (delivery.mode === "aside" || delivery.mode === "steer")
  );
}

const AcceptedDeliverySchema = /* @__PURE__ */ lazySchema("AcceptedDeliverySchema", () =>
  z.object({
    message_id: z.string(),
    body: z.string(),
    delivery: z.enum(["aside", "steer"]),
  })
);
const RetainedAccept = /* @__PURE__ */ lazySchema("RetainedAccept", () =>
  AcceptedDeliverySchema.extend({
    session_id: z.string(),
    attempt: z.number().int(),
    accepted_at: z.string().min(1),
    accepted_as: z.literal("user_turn"),
  })
);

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
};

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

function turnFromAccept(accepted: unknown): AcceptedUserTurn | undefined {
  const parsed = AcceptedDeliverySchema.safeParse(accepted);
  if (!parsed.success) return undefined;
  return { body: parsed.data.body, messageId: parsed.data.message_id, mode: parsed.data.delivery };
}

export async function acceptUserTurn(
  options: UserTurnAcceptOptions
): Promise<AcceptedUserTurnDelivery | undefined> {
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
    const dispatch = await options.dispatch();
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
    const accepted = await dispatch.acceptMessageDelivery(
      delivery.id,
      delivery.attempt,
      {
        actor: { id: options.actorId, kind: "session" },
        ...(firstHandling === undefined ? {} : { firstHandling }),
      },
      options.checkRecipient,
      timing,
      request?.key
    );
    if (request !== undefined) {
      const owner = RetainedAccept.safeParse(accepted);
      if (
        !owner.success ||
        owner.data.session_id !== options.actorId ||
        owner.data.message_id !== delivery.id ||
        owner.data.attempt !== delivery.attempt
      ) {
        throw new Error("The retained Dispatch acceptance does not prove this session's attempt");
      }
    }
    const turn = turnFromAccept(accepted);
    if (turn === undefined) {
      options.warn({ delivery, reason: "no-body" });
      return undefined;
    }
    return { delivery, turn };
  } catch (error) {
    if (request !== undefined) {
      if (
        !(error instanceof DispatchServiceError) ||
        !error.fromDispatch ||
        !Object.hasOwn(acceptDidNotLand, error.code)
      ) {
        throw error;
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
