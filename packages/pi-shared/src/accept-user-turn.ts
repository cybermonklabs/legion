import { USER_TURN_ACCEPT_TIMEOUT_MS } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import {
  type DispatchDelivery,
  isUserTurnCandidate,
  type RenderInboundResult,
} from "@legion/envoy-client/delivery";
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http";
import { z } from "zod";
import { type AcceptedUserTurn } from "./dispatch-user-turn";

export { isUserTurnCandidate };

/** Dispatch's refusal of a take of an attempt that a Stop of this session withdrew first. */
export const ACCEPT_WITHDRAWN = "ACCEPT_WITHDRAWN";

export type UserTurnRefusal =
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

export interface UserTurnAcceptOptions {
  readonly rendered: RenderInboundResult;
  readonly dispatch: (timeoutMs: number) => Promise<DispatchClient | undefined>;
  readonly actorId: string;
  readonly checkRecipient: () => void;
  readonly warn: (refusal: UserTurnRefusal) => void;
}

const AcceptedPostSchema = /* @__PURE__ */ lazySchema("AcceptedPostSchema", () =>
  z.object({
    id: z.string(),
    body: z.string(),
    delivery: z.enum(["aside", "steer"]),
  })
);

function isWithdrawn(accepted: unknown): boolean {
  return (
    typeof accepted === "object" &&
    accepted !== null &&
    "withdrawn_at" in accepted &&
    accepted.withdrawn_at != null
  );
}

function turnFromAccept(accepted: unknown): AcceptedUserTurn | undefined {
  const parsed = AcceptedPostSchema.safeParse(accepted);
  if (!parsed.success) return undefined;
  return { body: parsed.data.body, messageId: parsed.data.id, mode: parsed.data.delivery };
}

export async function acceptUserTurn(
  options: UserTurnAcceptOptions
): Promise<AcceptedUserTurnDelivery | "withdrawn" | undefined> {
  const { rendered } = options;
  if (!isUserTurnCandidate(rendered)) return undefined;
  const { delivery } = rendered;
  const endAsWithdrawn = () => {
    options.warn({ delivery, reason: "withdrawn" });
    return "withdrawn" as const;
  };
  try {
    options.checkRecipient();
    const dispatch = await options.dispatch(USER_TURN_ACCEPT_TIMEOUT_MS[delivery.resource]);
    if (dispatch === undefined) return undefined;
    options.checkRecipient();
    const args = [
      delivery.id,
      delivery.attempt,
      { actor: { id: options.actorId, kind: "session" as const } },
      options.checkRecipient,
    ] as const;
    let accepted: unknown;
    if (delivery.resource === "comment") {
      const { comment_id: id, ...answer } = await dispatch.acceptCommentDelivery(...args);
      accepted = { id, ...answer };
    } else {
      const { message_id: id, ...answer } = await dispatch.acceptMessageDelivery(...args);
      accepted = { id, ...answer };
    }
    if (isWithdrawn(accepted)) return endAsWithdrawn();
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
      return endAsWithdrawn();
    }
    options.warn(
      error instanceof DispatchWriteLandedError
        ? { delivery, error, reason: "landed" }
        : { delivery, error, reason: "failed" }
    );
    return undefined;
  }
}
