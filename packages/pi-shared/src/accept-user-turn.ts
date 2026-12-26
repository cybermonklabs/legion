import { lazySchema } from "@legion/contracts/lazy-schema";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import { type DispatchClient, DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http";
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
    const accepted = await dispatch.acceptMessageDelivery(
      delivery.id,
      delivery.attempt,
      {
        actor: { id: options.actorId, kind: "session" },
        ...(firstHandling === undefined ? {} : { firstHandling }),
      },
      options.checkRecipient,
      timing
    );
    const turn = turnFromAccept(accepted);
    if (turn === undefined) {
      options.warn({ delivery, reason: "no-body" });
      return undefined;
    }
    return { delivery, turn };
  } catch (error) {
    options.warn(
      error instanceof DispatchWriteLandedError
        ? { delivery, error, reason: "landed" }
        : { delivery, error, reason: "failed" }
    );
    return undefined;
  }
}
