import type { AcceptedMessageDelivery } from "@legion/contracts";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  writeOutcomeUnknown,
} from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";
import { type AcceptedUserTurn, handledAttemptKey, parseAttemptKey } from "./dispatch-user-turn";

/**
 * The accept step every Envoy plugin takes before a frame becomes a person's own user turn
 * (INFRA-1026), written once so a fix to the rule lands in every host: the Oh My Pi extension
 * (`acceptedUserTurn`, `packages/pi-envoy/extensions/envoy.ts`) and the Claude Code plugin
 * (`accepted`, `packages/claude-envoy/src/user-turn-router.ts`) both call it, and each supplies
 * the record of handled attempts its host keeps, its Dispatch client, the session id it accepts
 * as, and the way it reports a refusal or an unresolved acceptance.
 *
 * The order of the steps is the security property, and it is why this is one function rather
 * than a rule each host writes out:
 *
 *   - a candidate frame (`isUserTurnCandidate`). The listener takes an envelope's source from
 *     whoever publishes it and every session on the bus holds that token, so a frame saying a
 *     person wrote it proves nothing: the host's own checks can only keep a card.
 *   - an attempt this session has not already handled, as a card or as a turn.
 *   - the attempt recorded as handled **before** Dispatch is asked, so no later frame can make
 *     a fresh accept for it. A definite refusal keeps its card; an unresolved accept keeps its
 *     reservation and leaves the frame for listener redelivery through recovery only, which
 *     makes an ordinary accept of its own only when Dispatch finds no acceptance of the attempt
 *     and no accept of it is open in this process (`openAccepts`). The record is not skipped
 *     when the accept answers 404: that route answers 404 for a transient database
 *     error too, and forgetting the attempt would let a later forged frame spend it.
 *     The record has one limit: it keys on the attempt
 *     a frame names, so a client on the bus that reads the `message.created` event and names its
 *     attempt before Dispatch's own frame does spends that attempt, and the person's message then
 *     stays a card.
 *   - the accept itself, which is what makes a turn: Dispatch recording that this session
 *     accepted that very attempt.
 *   - the stored body Dispatch answers with (`turnFromAccept`), never the frame's own text.
 */

/** Why acceptance supplied no turn, for the host to report in its own words. Dispatch not being
 *  configured on an initial attempt is no refusal: there is nothing to accept with or report. */
export type UserTurnRefusal =
  /** The attempt is one this session already delivered, as a card or as a turn. */
  | { readonly reason: "handled"; readonly delivery: DispatchDelivery }
  /** Dispatch accepted the attempt and answered without the stored body to inject. */
  | { readonly reason: "no-body"; readonly delivery: DispatchDelivery }
  /** Dispatch recorded the accept and gave no copy of its answer (`DispatchWriteLandedError`):
   *  the accept landed and its answer was lost on the way back (`409 KEY_COMMITTED`), or the
   *  answer was too large for Dispatch to keep (`ANSWER_NOT_KEPT`; an issue-less message, the one
   *  kind accepted, is never edited or deleted, so no withdrawn text is why). The attempt is spent
   *  as this session's, but the stored body is not in hand, so neither a native turn nor a card
   *  follows. The error's message says what was made. */
  | {
      readonly reason: "landed";
      readonly delivery: DispatchDelivery;
      readonly error: DispatchWriteLandedError;
    }
  /** The accept call failed, timed out, or Dispatch refused it. */
  | { readonly reason: "failed"; readonly delivery: DispatchDelivery; readonly error: unknown };

/** No representation is authorized. Reject the current handoff so the listener can redeliver
 *  without holding later frames in the ordered queue. The original failure remains the cause. */
export class UserTurnAcceptanceUnresolvedError extends Error {
  override readonly name = "UserTurnAcceptanceUnresolvedError";

  constructor(delivery: DispatchDelivery, cause: unknown) {
    super(
      `Dispatch acceptance of message ${delivery.id} attempt ${delivery.attempt} remains unresolved; the delivery waits for recovery (${messageFor(cause)})`,
      { cause }
    );
  }
}

/** What a frame Dispatch accepted became: the delivery the host answers on, and the turn it
 *  injects. */
export type AcceptedUserTurnDelivery = {
  readonly delivery: DispatchDelivery;
  readonly turn: AcceptedUserTurn;
} & (
  | { readonly receipt: "legacy" }
  | { readonly receipt: "written" }
  | { readonly receipt: "settled" }
  | {
      readonly receipt: "unwritten";
      /** Confirms a native write, never a queue or a pre-accept handled marker. */
      readonly confirmWrite: () => Promise<void>;
    }
);

/** What a host supplies to the accept step; everything about it that differs between hosts. */
export interface UserTurnAcceptOptions {
  /** The frame as the host rendered it. */
  readonly rendered: RenderInboundResult;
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
  /** Where the host reports why acceptance supplied no turn. */
  readonly warn: (refusal: UserTurnRefusal) => void;
  /** A host with native idempotent writes may reconcile a previously handled reservation. */
  readonly recoverHandled?: boolean;
  /** Records whether this server supports receipts, without upgrading legacy accepts. */
  readonly receiptMode?: (key: string, supported: boolean) => void | Promise<void>;
}

/**
 * Whether a frame could be a person's direct Send or Aside, worth asking Dispatch to accept: a
 * Dispatch `message.created` delivery (renderInbound builds a message delivery for no other event)
 * on no issue, whose actor is a person, in aside or steer, and that names no broadcast. An issue
 * message and a comment mention keep their envelope, since their flow replies on the issue; a BTW
 * is a side turn; a broadcast keeps its envelope and its reply counts, and a frame that falsely
 * claims one only yields the card. It rules frames out and never in: Dispatch decides the rest.
 *
 * A true result permits preparation only. A host must call `acceptUserTurn` to take the frame
 * as a user turn.
 */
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

/** The fields of the accept's answer the session injects and tags, and nothing else. */
const AcceptedDeliverySchema = z.object({
  message_id: z.string(),
  body: z.string(),
  delivery: z.enum(["aside", "steer"]),
});

/**
 * The turn Dispatch's 200 from the accept route says to inject: the message's stored body in the
 * stored attempt's mode, never the frame's text or mode. The answer is JSON off the network, so
 * one without that shape injects nothing. Only an accept this module made reaches this check.
 */
function turnFromAccept(accepted: unknown): AcceptedUserTurn | undefined {
  const parsed = AcceptedDeliverySchema.safeParse(accepted);
  if (!parsed.success) return undefined;
  return { body: parsed.data.body, messageId: parsed.data.message_id, mode: parsed.data.delivery };
}

/** A server outcome takes precedence over independent receipt evidence, including legacy replies. */
export function classifyUserTurnReceipt(
  answer: AcceptedMessageDelivery
): AcceptedUserTurnDelivery["receipt"] {
  if (answer.answered === true || answer.reply_id != null) return "settled";
  if (answer.write_receipt == null) return "legacy";
  return answer.write_receipt === "written" ? "written" : "unwritten";
}

/** Uses the original accepting session even if the host moves while acquiring credentials. */
export async function confirmWrite(
  dispatch: () => Promise<DispatchClient | undefined>,
  actorId: string,
  messageId: string,
  attempt: number
): Promise<void> {
  const client = await dispatch();
  if (client === undefined) throw new Error("Dispatch is not configured for the write receipt");
  await client.confirmMessageDeliveryWritten(messageId, attempt, {
    actor: { id: actorId, kind: "session" },
  });
}

/** Only Dispatch's definitive domain refusals end recovery; proxy/route/backend errors do not.
 *  Recovery's `RECOVER_NO_ACCEPTANCE` is none of them (`isNoAcceptance`). */
export function isFinalUserTurnRefusal(error: unknown, operation: "accept" | "recover"): boolean {
  if (!(error instanceof DispatchServiceError) || !error.fromDispatch) return false;
  // Only the dedicated recovery route distinguishes a missing message from a backend read error.
  // Fresh accept retains its deployed ambiguous MESSAGE_NOT_FOUND for loadMessage errors.
  if (operation === "recover" && error.status === 404) return error.code === "MESSAGE_NOT_FOUND";
  if (error.status === 403) return error.code === "ACCEPT_FORBIDDEN";
  if (error.status !== 409) return false;
  return [
    "ACCEPT_ALREADY_ACCEPTED",
    "ACCEPT_NOT_DIRECT",
    "ACCEPT_NOT_WRITTEN_BY_PERSON",
    "ACCEPT_WRITTEN_BY_AGENT",
    "ACCEPT_NOT_ASIDE_OR_STEER",
    "ACCEPT_SUPERSEDED",
    "ACCEPT_NOT_REQUESTED_BY_PERSON",
    "ACCEPT_NOT_REQUESTED_BY_AUTHOR",
    "ACCEPT_FAILED",
    "ACCEPT_STALE",
  ].includes(error.code);
}

/** Whether Dispatch itself answered a recovery that this session holds no acceptance of the
 *  attempt. It refuses nothing: an accept still on its way can commit after the answer. */
function isNoAcceptance(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    error.status === 409 &&
    error.code === "RECOVER_NO_ACCEPTANCE"
  );
}

/** The accepts open in this process, by attempt (`handledAttemptKey`), counting overlaps: while
 *  one is open, Dispatch's "no acceptance" of its attempt says nothing, since that accept can
 *  still commit. Each host process bundles one copy of this module and the rule is about this
 *  process's own accepts, so the record is module state and lives for this process only. */
const openAccepts = new Map<string, number>();

/** The attempts whose unaccepted path this process took and settled: the ordinary accept made
 *  after "no acceptance" answered 200 and that answer was handled, or Dispatch refused it for
 *  good. Recovery asks Dispatch to recover none of them again. It lives for this process only:
 *  after a restart, recovery reads Dispatch again. */
const unacceptedPathsTaken = new Set<string>();

/** Runs `accept`, an accept of the attempt `key` names, as open in `openAccepts`. */
async function whileAcceptOpen<T>(key: string, accept: () => Promise<T>): Promise<T> {
  openAccepts.set(key, (openAccepts.get(key) ?? 0) + 1);
  try {
    return await accept();
  } finally {
    const open = (openAccepts.get(key) ?? 0) - 1;
    if (open > 0) openAccepts.set(key, open);
    else openAccepts.delete(key);
  }
}

/** Test seam: `bun test` runs every file in one process, and both records are process-wide. */
export function resetUserTurnAcceptsForTests(): void {
  openAccepts.clear();
  unacceptedPathsTaken.clear();
}

function acceptedDelivery(
  answer: AcceptedMessageDelivery,
  delivery: DispatchDelivery,
  dispatch: () => Promise<DispatchClient | undefined>,
  actorId: string
): AcceptedUserTurnDelivery | undefined {
  const turn = turnFromAccept(answer);
  if (turn === undefined || turn.messageId !== delivery.id) return undefined;
  const receipt = classifyUserTurnReceipt(answer);
  return receipt === "unwritten"
    ? {
        delivery,
        turn,
        receipt,
        confirmWrite: () => confirmWrite(dispatch, actorId, delivery.id, delivery.attempt),
      }
    : { delivery, turn, receipt };
}

/** The durable receipt operations shared hosts expose, without any host or filesystem types. */
export interface UserTurnReservations {
  receiptAttempts(): readonly string[];
  receiptMode(key: string, supported: boolean): void | Promise<void>;
  confirmReceipt(key: string): Promise<void>;
  nativeWritten(key: string): boolean;
  settleNativeWrite(key: string, confirm: () => Promise<void>): Promise<void>;
}

/**
 * What Dispatch answers for a reservation: its recovery, or, after "no acceptance" while no
 * accept of the attempt is open in this process, the unaccepted path's one ordinary accept
 * (`unaccepted`). Undefined when a final refusal of either retired the reservation, or an open
 * accept still owns it.
 */
async function reservationAnswer(
  client: DispatchClient,
  state: UserTurnReservations,
  key: string,
  messageId: string,
  attempt: number,
  actorId: string
): Promise<{ readonly answer: AcceptedMessageDelivery; readonly unaccepted: boolean } | undefined> {
  const actor = { actor: { id: actorId, kind: "session" as const } };
  try {
    return {
      answer: await client.recoverMessageDelivery(messageId, attempt, actor),
      unaccepted: false,
    };
  } catch (error) {
    if (!isNoAcceptance(error)) {
      if (!isFinalUserTurnRefusal(error, "recover")) throw error;
      await state.receiptMode(key, false);
      return undefined;
    }
  }
  if (openAccepts.has(key)) return undefined;
  try {
    const answer = await whileAcceptOpen(key, () =>
      client.acceptMessageDelivery(messageId, attempt, actor, { writeReceipt: "required" })
    );
    return { answer, unaccepted: true };
  } catch (error) {
    if (writeOutcomeUnknown(error) || !isFinalUserTurnRefusal(error, "accept")) throw error;
    await state.receiptMode(key, false);
    unacceptedPathsTaken.add(key);
    return undefined;
  }
}

/** Reconciles existing reservations only. Dispatch's "no acceptance" leaves a reservation to an
 *  accept of its attempt still open in this process; with none open, the reservation takes the
 *  unaccepted path (`reservationAnswer`), whose 200 is handled as a recovery's, and once that
 *  path is settled no pass asks for its recovery again: its native write, once seen, is confirmed
 *  directly. Only a final refusal, of the recovery or of that accept, retires one; configuration,
 *  persistence, confirmation and handoff failures leave it recoverable. */
export async function recoverReservations(options: {
  readonly state: UserTurnReservations;
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  readonly actorId: string;
  readonly recovery:
    | { readonly kind: "native-only" }
    | {
        readonly kind: "handoff";
        readonly handoff: (
          accepted: Extract<AcceptedUserTurnDelivery, { receipt: "unwritten" }>
        ) => Promise<void>;
      };
  readonly warn: (messageId: string, error: unknown) => void;
}): Promise<void> {
  const { state, actorId, dispatch } = options;
  for (const key of state.receiptAttempts()) {
    const parsed = parseAttemptKey(key);
    if (parsed === undefined) continue;
    const { messageId, attempt } = parsed;
    if (unacceptedPathsTaken.has(key)) {
      if (state.nativeWritten(key))
        await state
          .settleNativeWrite(key, () => confirmWrite(dispatch, actorId, messageId, attempt))
          .catch((error: unknown) => options.warn(messageId, error));
      continue;
    }
    try {
      const client = await dispatch();
      if (client === undefined) continue;
      const recovered = await reservationAnswer(client, state, key, messageId, attempt, actorId);
      if (recovered === undefined) continue;
      const { answer } = recovered;
      if (answer.delivery !== "aside" && answer.delivery !== "steer")
        throw new Error("recovery answered with an invalid delivery mode");
      const accepted = acceptedDelivery(
        answer,
        {
          id: messageId,
          attempt,
          mode: answer.delivery,
          resource: "message",
          issueKey: null,
          body: answer.body,
          replyPath: `/api/v1/messages/${encodeURIComponent(messageId)}/reply`,
          replyFields: { attempt: String(attempt) },
        },
        dispatch,
        actorId
      );
      if (accepted === undefined)
        throw new Error("recovery answered without this message's stored body");
      switch (accepted.receipt) {
        case "legacy":
          await state.receiptMode(key, false);
          break;
        case "settled":
        case "written":
          await state.confirmReceipt(key);
          break;
        case "unwritten":
          if (state.nativeWritten(key)) await state.settleNativeWrite(key, accepted.confirmWrite);
          else if (options.recovery.kind === "handoff") await options.recovery.handoff(accepted);
      }
      if (recovered.unaccepted) unacceptedPathsTaken.add(key);
    } catch (error) {
      options.warn(messageId, error);
    }
  }
}

/**
 * The stored turn, or undefined for a frame that keeps its card. Unresolved acceptance rejects
 * with UserTurnAcceptanceUnresolvedError: no card or native action, and no wait beyond this call.
 * A recovering frame takes the unaccepted path, one ordinary accept in place of recovery, when
 * Dispatch finds no acceptance of the attempt while no accept of it is open in this process, or
 * when this process already settled that path (`unacceptedPathsTaken`). That accept's answer
 * decides as a fresh accept's does, but for a token refusal, which leaves it unresolved.
 */
export async function acceptUserTurn(
  options: UserTurnAcceptOptions
): Promise<AcceptedUserTurnDelivery | undefined> {
  const { rendered } = options;
  if (!isUserTurnCandidate(rendered)) return undefined;
  const { delivery } = rendered;
  const key = handledAttemptKey(delivery.id, delivery.attempt);
  const alreadyHandled = options.handled(key);
  // Reservations outlive bounded handled-marker histories. They authorize no fresh accept but
  // the unaccepted path's.
  const recovering = options.recoverHandled === true;
  if (alreadyHandled && !recovering) {
    options.warn({ delivery, reason: "handled" });
    return undefined;
  }
  if (recovering) return takeUserTurn(options, delivery, key, alreadyHandled, true);
  // A fresh accept is open from before its handled marker is written until this call ends.
  return whileAcceptOpen(key, () => takeUserTurn(options, delivery, key, alreadyHandled, false));
}

/** `acceptUserTurn` for a candidate frame it may accept or recover: records the attempt, then
 *  asks Dispatch. */
async function takeUserTurn(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string,
  alreadyHandled: boolean,
  recovering: boolean
): Promise<AcceptedUserTurnDelivery | undefined> {
  if (!alreadyHandled) await options.handle(key, delivery);
  let unresolved = recovering;
  const checkRecipient = (): void => {
    try {
      options.checkRecipient();
    } catch (error) {
      // beforeFirstSend runs only before any POST can reach Dispatch.
      if (!recovering) unresolved = false;
      throw error;
    }
  };
  try {
    let dispatch: DispatchClient | undefined;
    try {
      checkRecipient();
      dispatch = await options.dispatch();
      if (dispatch === undefined) {
        if (recovering) throw new Error("Dispatch is not configured for acceptance recovery");
        return undefined;
      }
      checkRecipient();
      unresolved = true;
    } finally {
      // A fresh attempt that cannot reach Dispatch keeps only its handled-card marker.
      if (!unresolved) await options.receiptMode?.(key, false);
    }
    const actor = { actor: { id: options.actorId, kind: "session" as const } };
    const accept = (): Promise<AcceptedMessageDelivery> =>
      dispatch.acceptMessageDelivery(delivery.id, delivery.attempt, actor, {
        beforeFirstSend: checkRecipient,
        writeReceipt: "required",
      });
    let unaccepted = recovering && unacceptedPathsTaken.has(key);
    let accepted: AcceptedMessageDelivery;
    try {
      if (!recovering) accepted = await accept();
      else if (unaccepted) accepted = await whileAcceptOpen(key, accept);
      else {
        try {
          accepted = await dispatch.recoverMessageDelivery(delivery.id, delivery.attempt, actor, {
            beforeFirstSend: checkRecipient,
          });
        } catch (error) {
          // An accept of the attempt still open here can commit after Dispatch answered.
          if (!isNoAcceptance(error) || openAccepts.has(key)) throw error;
          unaccepted = true;
          accepted = await whileAcceptOpen(key, accept);
        }
      }
    } catch (error) {
      // Never unwrap a keyed-write error: even a token refusal can follow a possible commit.
      if (
        !writeOutcomeUnknown(error) &&
        (!unresolved ||
          isFinalUserTurnRefusal(error, recovering && !unaccepted ? "recover" : "accept") ||
          (!recovering &&
            error instanceof DispatchServiceError &&
            error.fromDispatch &&
            error.status === 401 &&
            (error.code === "UNAUTHORIZED" || error.code === "UNAUTHENTICATED")))
      ) {
        unresolved = false;
        await options.receiptMode?.(key, false);
        if (unaccepted) unacceptedPathsTaken.add(key);
      }
      throw error;
    }
    const result = acceptedDelivery(accepted, delivery, options.dispatch, options.actorId);
    if (result === undefined) {
      options.warn({ delivery, reason: "no-body" });
      throw new UserTurnAcceptanceUnresolvedError(
        delivery,
        new Error("acceptance answered without this message's stored body and mode")
      );
    }
    await options.receiptMode?.(key, accepted.write_receipt != null);
    if (unaccepted) unacceptedPathsTaken.add(key);
    return result;
  } catch (error) {
    if (error instanceof UserTurnAcceptanceUnresolvedError) throw error;
    options.warn(
      error instanceof DispatchWriteLandedError
        ? { delivery, error, reason: "landed" }
        : { delivery, error, reason: "failed" }
    );
    if (unresolved) throw new UserTurnAcceptanceUnresolvedError(delivery, error);
    return undefined;
  }
}
