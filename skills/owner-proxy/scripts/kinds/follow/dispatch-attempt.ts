import { text } from "../dispatch/shape.ts";
import { type DispatchRow, row, timeOf } from "./dispatch-source.ts";

export function sessionDelivery(post: DispatchRow, target: string, kind: "comment" | "message") {
  const { deliveries } = post;
  if (deliveries === null) return undefined;
  if (!Array.isArray(deliveries)) throw new Error("Dispatch returned unreadable delivery attempts");
  let latest:
    | { number: number; state: string; retryMode?: string; requester?: unknown }
    | undefined;
  let uncertain = false;
  for (const value of deliveries) {
    const receipt = row(value, "delivery attempt");
    if (
      receipt.session_id !== target.slice("session:".length) &&
      !(receipt.target === target && receipt.session_id == null)
    )
      continue;
    const { attempt, state } = receipt;
    if (
      receipt[`${kind}_id`] !== post.id ||
      typeof attempt !== "number" ||
      !Number.isSafeInteger(attempt) ||
      attempt < 1 ||
      typeof state !== "string" ||
      !["pending", "queued", "sent", "failed"].includes(state)
    ) {
      throw new Error("Dispatch returned an invalid recipient delivery attempt");
    }
    if (
      (state === "sent" || (kind === "message" && receipt.accepted_at != null)) &&
      (post.edited_at == null || timeOf(post.edited_at) <= timeOf(receipt.created_at))
    )
      return {
        number: attempt,
        state: "sent",
        unsent: false,
        retryMode: undefined,
        requester: undefined,
      };
    const mode = text(receipt.delivery);
    const unsent =
      state === "failed" &&
      receipt.first_tried_at == null &&
      Number.isFinite(Date.parse(String(receipt.stopped_at)));
    uncertain ||= !unsent;
    const retryMode =
      kind === "comment" &&
      unsent &&
      receipt.target === target &&
      post.edited_at == null &&
      mode &&
      ["btw", "aside", "steer"].includes(mode)
        ? mode
        : undefined;
    if (!latest || attempt > latest.number)
      latest = {
        number: attempt,
        state: state === "sent" ? "pending" : state,
        retryMode,
        requester: receipt.requested_by,
      };
  }
  return (
    latest && { ...latest, unsent: !uncertain, retryMode: uncertain ? undefined : latest.retryMode }
  );
}
