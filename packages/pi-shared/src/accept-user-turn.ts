import { NO_ROUTE_RETRY_DELAYS_MS } from "@legion/contracts";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import { type DispatchClient, DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http";
import { z } from "zod";
import { type AcceptedUserTurn, handledAttemptKey } from "./dispatch-user-turn";

/**
 * How long a host waits on Dispatch's take of a person's Send or Aside before the frame arrives as
 * a card instead: the frames on the agent subject reach a session one at a time, so a hung
 * Dispatch must not hold every frame behind this one for the client's own minute. It holds the
 * 10 s a take is given and the waits between the sends of a take that a process of a build without
 * the route answered with no route (`NO_ROUTE_RETRY_DELAYS_MS`, each at its longest jitter), well
 * inside the minute Dispatch takes an attempt in. Each host bounds its client for the take by it.
 */
export const USER_TURN_ACCEPT_TIMEOUT_MS =
  10_000 + NO_ROUTE_RETRY_DELAYS_MS.reduce((total, delay) => total + delay * 1.25, 0);

/**
 * The accept step every Envoy plugin takes before a frame becomes a person's own user turn
 * (INFRA-1026), written once so a fix to the rule lands in every host: the Oh My Pi extension
 * (`acceptedUserTurn`, `packages/pi-envoy/extensions/envoy.ts`) and the Claude Code plugin
 * (`accepted`, `packages/claude-envoy/src/user-turn-router.ts`) both call it, and each supplies
 * the record of handled attempts its host keeps, its Dispatch client, the session id it accepts
 * as, and the way it says why a frame kept its card.
 *
 * The order of the steps is the security property, and it is why this is one function rather
 * than a rule each host writes out:
 *
 *   - a candidate frame (`isUserTurnCandidate`). The listener takes an envelope's source from
 *     whoever publishes it and every session on the bus holds that token, so a frame saying a
 *     person wrote it proves nothing: the host's own checks can only keep a card.
 *   - an attempt this session has not already handled, as a card or as a turn.
 *   - the attempt recorded as handled **before** Dispatch is asked, so whatever the frame
 *     becomes - a turn, or the card every refusal, error and timeout keeps - no later frame
 *     naming that attempt is accepted: a replay, or one forged inside the accept's minute for a
 *     message that arrived as a card. The record is not skipped when the accept answers 404:
 *     that route answers 404 for a transient database error too, and forgetting the attempt
 *     would let a later forged frame spend it. The record has one limit: it keys on the attempt
 *     a frame names, so a client on the bus that reads the post's `message.created` or
 *     `comment.created` event and names its attempt before Dispatch's own frame does spends that
 *     attempt, and the person's post then stays a card.
 *   - the accept itself, which is what makes a turn: Dispatch recording that this session
 *     accepted that very attempt, a message at its accept route and a post of the session's
 *     direct conversation at the comment take route, which a process of a build without that
 *     route answers with no route, so the client sends the take again on the rolling release's
 *     waits, inside `USER_TURN_ACCEPT_TIMEOUT_MS`.
 *   - the stored body Dispatch answers with (`turnFromAccept`), never the frame's own text.
 */

/** Why a frame kept its card, for the host to say in its own words. Dispatch not being
 *  configured is no refusal: there is nothing to accept with, and nothing to report. */
export type UserTurnRefusal =
  /** The attempt is one this session already delivered, as a card or as a turn. */
  | { readonly reason: "handled"; readonly delivery: DispatchDelivery }
  /** Dispatch accepted the attempt and answered without the stored body to inject. */
  | { readonly reason: "no-body"; readonly delivery: DispatchDelivery }
  /** Dispatch recorded the accept and gave no copy of its answer (`DispatchWriteLandedError`):
   *  the accept landed and its answer was lost on the way back (`409 KEY_COMMITTED`), or the
   *  answer was too large for Dispatch to keep (`ANSWER_NOT_KEPT`; an issue-less message, the one
   *  kind accepted, is never edited or deleted, so no withdrawn text is why). The attempt is spent
   *  as this session's, and the stored body the turn is made of is not in hand, so no turn
   *  follows and the frame keeps its card. The error's message says what was made. */
  | {
      readonly reason: "landed";
      readonly delivery: DispatchDelivery;
      readonly error: DispatchWriteLandedError;
    }
  /** The accept call failed, timed out, or Dispatch refused it. */
  | { readonly reason: "failed"; readonly delivery: DispatchDelivery; readonly error: unknown };

/** What a frame Dispatch accepted became: the delivery the host answers on, and the turn it
 *  injects. */
export interface AcceptedUserTurnDelivery {
  readonly delivery: DispatchDelivery;
  readonly turn: AcceptedUserTurn;
}

export type UserTurnAcceptFrame = Pick<ConsumerFrame, "storedAt" | "receivedAtMonotonicMs">;

/** What a host supplies to the accept step; everything about it that differs between hosts. */
export interface UserTurnAcceptOptions {
  /** The frame as the host rendered it. */
  readonly rendered: RenderInboundResult;
  /** The relay frame's store time and monotonic receipt stamp, when it came through the relay. */
  readonly frame?: UserTurnAcceptFrame | undefined;
  /** Whether this session has already handled the attempt `key` names (`handledAttemptKey`):
   *  the Oh My Pi extension reads its transcript's entries, the Claude Code plugin its state
   *  file. */
  readonly handled: (key: string) => boolean;
  /** Records the attempt as handled, awaited before Dispatch is asked so no later frame naming
   *  it can be accepted. The delivery comes with it for a host whose record names the message
   *  and the attempt rather than the key. */
  readonly handle: (key: string, delivery: DispatchDelivery) => void | Promise<void>;
  /** The session's Dispatch for this one call, bounded by the host's accept timeout; undefined
   *  when Dispatch is not configured, which keeps the card and says nothing. */
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  /** The id this session accepts as, read at the call so a `/clear` moves it. */
  readonly actorId: string;
  /** Throws if the frame's relay or recipient no longer owns this accept. */
  readonly checkRecipient: () => void;
  /** Where the host says why a frame kept its card. */
  readonly warn: (refusal: UserTurnRefusal) => void;
}

/**
 * Whether a frame could be a person's direct Send or Aside, worth asking Dispatch to accept: a
 * Dispatch delivery on no issue, whose actor is a person, in aside or steer, and that names no
 * broadcast, of a `message.created` event (renderInbound builds a message delivery for no other
 * event) or of a post of the session's direct conversation (a `direct` comment delivery) whose
 * attempt names a session, never a role. An issue message and a comment mention keep their
 * envelope, since their flow replies on the issue; a BTW is a side turn; a broadcast keeps its
 * envelope and its reply counts, and a frame that falsely claims one only yields the card. It
 * rules frames out and never in: Dispatch decides the rest.
 *
 * A true result permits preparation only. A host must call `acceptUserTurn` to take the frame
 * as a user turn.
 */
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

/** The fields of the take's answer the session injects and tags, and nothing else: the stored
 *  body and mode, and the post's id, `message_id` for a message and `comment_id` for a comment. */
const acceptedTurn = { body: z.string(), delivery: z.enum(["aside", "steer"]) };
const ACCEPTED_DELIVERY_SCHEMAS = {
  message: z
    .object({ ...acceptedTurn, message_id: z.string() })
    .transform(({ message_id, ...turn }) => ({ id: message_id, ...turn })),
  comment: z
    .object({ ...acceptedTurn, comment_id: z.string() })
    .transform(({ comment_id, ...turn }) => ({ id: comment_id, ...turn })),
} as const;

/**
 * The turn Dispatch's 200 from the take route says to inject: the post's stored body in the
 * stored attempt's mode, never the frame's text or mode. The answer is JSON off the network, so
 * one without that shape injects nothing. Only a take this module made reaches this check.
 */
function turnFromAccept(
  resource: DispatchDelivery["resource"],
  accepted: unknown
): AcceptedUserTurn | undefined {
  const parsed = ACCEPTED_DELIVERY_SCHEMAS[resource].safeParse(accepted);
  if (!parsed.success) return undefined;
  return { body: parsed.data.body, messageId: parsed.data.id, mode: parsed.data.delivery };
}

/**
 * The turn Dispatch says this frame is, or undefined for every frame that keeps its card, which
 * the caller then delivers as the card it always was.
 */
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
    const take = { actor: { id: options.actorId, kind: "session" as const } };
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
    options.warn(
      error instanceof DispatchWriteLandedError
        ? { delivery, error, reason: "landed" }
        : { delivery, error, reason: "failed" }
    );
    return undefined;
  }
}
