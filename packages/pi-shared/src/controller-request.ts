import {
  type DispatchDelivery,
  type RenderInboundResult,
  WHOLE_BODY_TIMEOUT_MS,
} from "@legion/envoy-client/delivery";
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";

export type ControllerInbound = { readonly kind: "person" } | { readonly kind: "deliver" };

/**
 * What a frame is to a controller: a person's own Dispatch message, which it acts on only once
 * Dispatch's stored copy matches, or anything else, which it is shown as it came.
 */
export function controllerInbound(rendered: RenderInboundResult): ControllerInbound {
  const { dispatchActor: actor, envelope } = rendered;
  if (envelope?.source !== "dispatch" || actor?.kind !== "user") return { kind: "deliver" };
  const { act } = actor;
  return act === undefined ? { kind: "person" } : { kind: "deliver" };
}

export const CONTROLLER_UNMATCHED_REQUEST =
  "The message was not sent: it does not match the request Dispatch stored for this controller.";

const CONTROLLER_UNREADABLE_REQUEST = "The controller could not read your request in Dispatch.";

/** What Dispatch's stored copy of a person's request says: act on it, refuse it, or ask again. */
export type ControllerRequest =
  | { readonly body: string }
  | { readonly refusal: string }
  | { readonly askAgain: string };

/**
 * Reads Dispatch's own copy of the request a delivery carries, and answers with the stored body
 * where that copy is this person's, is not deleted, and records this delivery to this session.
 * `person` is the actor as Dispatch names it, `user:<id>`.
 */
export async function controllerRequestStored(
  dispatch: (ms: number) => Promise<DispatchClient | undefined>,
  session: string,
  person: string,
  delivery: DispatchDelivery
): Promise<ControllerRequest> {
  const { target = "" } = delivery.replyFields;
  const readStored = async () => {
    const client = await dispatch(WHOLE_BODY_TIMEOUT_MS);
    if (client === undefined) throw new Error("the controller cannot read the Dispatch request");
    if (delivery.resource === "message") {
      const thread = await client.getMessageThread(delivery.id, session);
      return {
        stored:
          thread.message.id === delivery.id
            ? thread.message
            : thread.replies?.find((message) => message.id === delivery.id),
        replacedSession: thread.replaced_session,
      };
    }
    const thread = await client.getComment(
      delivery.id,
      {},
      { session, target, attempt: delivery.attempt }
    );
    return {
      stored:
        thread.comment.id === delivery.id
          ? thread.comment
          : thread.replies?.find((comment) => comment.id === delivery.id),
      replacedSession: thread.replaced_session,
    };
  };
  const read = await readStored().then(
    (found) => ({ found, error: undefined }),
    (error: unknown) => ({ found: undefined, error })
  );
  if (read.found === undefined) {
    const { error } = read;
    if (
      error instanceof DispatchServiceError &&
      error.fromDispatch &&
      (error.status === 403 || error.status === 404)
    ) {
      return { refusal: CONTROLLER_UNREADABLE_REQUEST };
    }
    return { askAgain: messageFor(error) };
  }
  const { stored, replacedSession } = read.found;
  if (
    stored === undefined ||
    stored.deleted_at != null ||
    stored.author.kind !== "user" ||
    stored.author.act != null ||
    `user:${stored.author.id}` !== person ||
    !stored.deliveries?.some(
      (item) =>
        (item.session_id === session ||
          (replacedSession !== undefined && item.session_id === replacedSession)) &&
        item.attempt === delivery.attempt &&
        item.delivery === delivery.mode &&
        (delivery.resource === "message" || ("target" in item && item.target === target))
    )
  ) {
    return { refusal: CONTROLLER_UNMATCHED_REQUEST };
  }
  return { body: stored.body };
}
