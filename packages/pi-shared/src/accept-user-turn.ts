import type { AcceptedMessageDelivery } from "@legion/contracts";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import {
  type DispatchDelivery,
  messageDelivery,
  type RenderInboundResult,
} from "@legion/envoy-client/delivery";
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
  | {
      readonly receipt: "settled";
      /** Posts a native write the host holds evidence of: Dispatch keeps the write receipt apart
       *  from the reply or host error that settled the attempt (`settleReservation`). */
      readonly confirmWrite: () => Promise<void>;
    }
  | {
      readonly receipt: "unwritten";
      /** Confirms a native write, never a queue or a pre-accept handled marker. */
      readonly confirmWrite: () => Promise<void>;
    }
);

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
  /** Where the host reports why acceptance supplied no turn. */
  readonly warn: (refusal: UserTurnRefusal) => void;
  /** Whether this session holds a reservation of the attempt `key` names that recovery may still
   *  settle. A frame of such an attempt recovers it and never makes a fresh accept. */
  readonly canRecover: (key: string) => boolean;
  /** Drops the reservation of the attempt `key` names: its frame keeps the card, Dispatch refused
   *  the attempt for good, or a server without write receipts accepted it. */
  readonly retireReservation: (key: string) => void | Promise<void>;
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
function classifyUserTurnReceipt(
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
 *  Recovery's `RECOVER_NO_ACCEPTANCE` is none of them (`isNoAcceptance`). `operation` is the
 *  request Dispatch refused: a frame's first accept of an attempt (`fresh-accept`), the
 *  unaccepted path's accept (`accept`), or a recovery (`recover`). */
function isFinalUserTurnRefusal(
  error: unknown,
  operation: "fresh-accept" | "accept" | "recover"
): boolean {
  if (!(error instanceof DispatchServiceError) || !error.fromDispatch) return false;
  // Dispatch's token check answers before any handler runs: a first accept it refused accepted
  // nothing, while on any later request it says nothing of an acceptance an earlier one made.
  if (error.status === 401)
    return (
      operation === "fresh-accept" &&
      (error.code === "UNAUTHORIZED" || error.code === "UNAUTHENTICATED")
    );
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
  if (receipt === "legacy" || receipt === "written") return { delivery, turn, receipt };
  return {
    delivery,
    turn,
    receipt,
    confirmWrite: () => confirmWrite(dispatch, actorId, delivery.id, delivery.attempt),
  };
}

/** The durable receipt operations shared hosts expose, without any host or filesystem types. */
export interface UserTurnReservations {
  receiptAttempts(): readonly string[];
  /** Drops the reservation of the attempt `key` names, which leaves no receipt to recover. */
  retireReservation(key: string): void | Promise<void>;
  confirmReceipt(key: string): Promise<void>;
  nativeWritten(key: string): boolean;
  settleNativeWrite(key: string, confirm: () => Promise<void>): Promise<void>;
}

/**
 * Ends a reservation whose attempt Dispatch already settled (`settled`: a stored reply or a host
 * error) or already holds the native write of (`written`). Dispatch keeps the write receipt apart
 * from the outcome that settled the attempt, so a native write the host holds evidence of is
 * posted before the reservation is confirmed: a turn the agent has shows as written, not failed.
 */
export async function settleReservation(
  state: Pick<UserTurnReservations, "confirmReceipt" | "nativeWritten" | "settleNativeWrite">,
  key: string,
  accepted: Extract<AcceptedUserTurnDelivery, { receipt: "settled" | "written" }>
): Promise<void> {
  if (accepted.receipt === "settled" && state.nativeWritten(key))
    await state.settleNativeWrite(key, accepted.confirmWrite);
  else await state.confirmReceipt(key);
}

/** What the recovery of one reserved attempt came to (`recoverAttempt`). */
type AttemptRecovery =
  /** Dispatch recovered this session's acceptance of the attempt. */
  | { readonly outcome: "recovered"; readonly answer: AcceptedMessageDelivery }
  /** The unaccepted path's ordinary accept answered. Its caller adds the attempt to
   *  `unacceptedPathsTaken` once it has handled the answer. */
  | { readonly outcome: "unaccepted"; readonly answer: AcceptedMessageDelivery }
  /** Dispatch holds no acceptance of the attempt while an accept of it is open in this process,
   *  which can still commit one: the reservation is left to that accept. */
  | { readonly outcome: "open-accept"; readonly error: unknown }
  /** Dispatch refused the recovery or the unaccepted path's accept for good (`error`), and the
   *  reservation is retired, or `retireFailure` says why it could not be: the refusal stays final
   *  either way, so a frame keeps its card and a pass reports the failure. */
  | { readonly outcome: "retired"; readonly error: unknown; readonly retireFailure?: unknown };

/**
 * The recovery of one reserved attempt, which both a frame of it (`recoveredUserTurn`) and a
 * recovery pass (`recoverReservations`) run. It asks Dispatch to recover this session's
 * acceptance; on Dispatch's "no acceptance" while no accept of the attempt is open in this
 * process, it takes the unaccepted path: one ordinary accept, whose 200 is handled as a
 * recovery's. An attempt whose unaccepted path this process already settled is never recovered
 * again: a frame of it makes that accept directly, and a pass asks Dispatch nothing of it. A
 * final refusal of either request retires the reservation, and a final refusal of the accept also
 * settles the path; a failure to retire leaves the refusal final. Any other failure throws,
 * leaving the reservation to the next frame or pass.
 * `beforeFirstSend` is a frame's recipient check, run before each request's first POST.
 */
async function recoverAttempt(
  reservations: Pick<UserTurnReservations, "retireReservation">,
  request: {
    readonly client: DispatchClient;
    readonly key: string;
    readonly messageId: string;
    readonly attempt: number;
    readonly actorId: string;
    readonly beforeFirstSend?: () => void;
  }
): Promise<AttemptRecovery> {
  const { client, key, messageId, attempt, beforeFirstSend } = request;
  const actor = { actor: { id: request.actorId, kind: "session" as const } };
  if (!unacceptedPathsTaken.has(key)) {
    try {
      const answer = await client.recoverMessageDelivery(messageId, attempt, actor, {
        beforeFirstSend,
      });
      return { outcome: "recovered", answer };
    } catch (error) {
      if (!isNoAcceptance(error)) {
        if (!isFinalUserTurnRefusal(error, "recover")) throw error;
        return retiredAfter(reservations, key, error);
      }
      // An accept of the attempt still open here can commit after Dispatch answered.
      if (openAccepts.has(key)) return { outcome: "open-accept", error };
    }
  }
  try {
    const answer = await whileAcceptOpen(key, () =>
      client.acceptMessageDelivery(messageId, attempt, actor, {
        beforeFirstSend,
        writeReceipt: "required",
      })
    );
    return { outcome: "unaccepted", answer };
  } catch (error) {
    // Never unwrap a keyed-write error: even a token refusal can follow a possible commit.
    if (writeOutcomeUnknown(error) || !isFinalUserTurnRefusal(error, "accept")) throw error;
    unacceptedPathsTaken.add(key);
    return retiredAfter(reservations, key, error);
  }
}

/** The `retired` outcome of Dispatch's final refusal `error` of the attempt `key` names, after
 *  retiring its reservation. */
async function retiredAfter(
  reservations: Pick<UserTurnReservations, "retireReservation">,
  key: string,
  error: unknown
): Promise<AttemptRecovery> {
  try {
    await reservations.retireReservation(key);
    return { outcome: "retired", error };
  } catch (retireFailure) {
    return { outcome: "retired", error, retireFailure };
  }
}

/** Reconciles existing reservations only, each through `recoverAttempt`. Once an attempt's
 *  unaccepted path is settled no pass asks for its recovery again: its native write, once seen,
 *  is confirmed directly. Only a final refusal, of the recovery or of the unaccepted path's
 *  accept, retires a reservation; configuration, persistence, confirmation and handoff failures
 *  leave it recoverable. */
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
      const recovery = await recoverAttempt(state, { client, key, messageId, attempt, actorId });
      if (recovery.outcome === "retired") {
        if (recovery.retireFailure !== undefined) options.warn(messageId, recovery.retireFailure);
        continue;
      }
      if (recovery.outcome === "open-accept") continue;
      const { answer } = recovery;
      if (answer.delivery !== "aside" && answer.delivery !== "steer")
        throw new Error("recovery answered with an invalid delivery mode");
      const accepted = acceptedDelivery(
        answer,
        messageDelivery({
          id: messageId,
          attempt,
          mode: answer.delivery,
          issueKey: null,
          body: answer.body,
        }),
        dispatch,
        actorId
      );
      if (accepted === undefined)
        throw new Error("recovery answered without this message's stored body");
      switch (accepted.receipt) {
        case "legacy":
          await state.retireReservation(key);
          break;
        case "settled":
        case "written":
          await settleReservation(state, key, accepted);
          break;
        case "unwritten":
          if (state.nativeWritten(key)) await state.settleNativeWrite(key, accepted.confirmWrite);
          else if (options.recovery.kind === "handoff") await options.recovery.handoff(accepted);
      }
      if (recovery.outcome === "unaccepted") unacceptedPathsTaken.add(key);
    } catch (error) {
      options.warn(messageId, error);
    }
  }
}

/**
 * The stored turn, or undefined for a frame that keeps its card. Unresolved acceptance rejects
 * with UserTurnAcceptanceUnresolvedError: no card or native action, and no wait beyond this call.
 * A frame of an attempt this session holds a reservation of recovers it (`recoveredUserTurn`);
 * any other frame of an attempt not yet handled makes a fresh accept (`freshUserTurn`).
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
  if (options.canRecover(key)) return recoveredUserTurn(options, delivery, key, alreadyHandled);
  if (alreadyHandled) {
    options.warn({ delivery, reason: "handled" });
    return undefined;
  }
  // A fresh accept is open from before its handled marker is written until this call ends.
  return whileAcceptOpen(key, () => freshUserTurn(options, delivery, key));
}

/**
 * A frame's first accept of an attempt: it records the attempt, then asks Dispatch to accept it
 * once. A failure before any request can have reached Dispatch, and Dispatch's final refusal,
 * keep the frame's card and retire its reservation; any other failure leaves it unresolved.
 */
async function freshUserTurn(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string
): Promise<AcceptedUserTurnDelivery | undefined> {
  await options.handle(key, delivery);
  let client: DispatchClient | undefined;
  try {
    options.checkRecipient();
    client = await options.dispatch();
    if (client !== undefined) options.checkRecipient();
  } catch (error) {
    return keptCard(options, delivery, key, error);
  }
  // A session with no Dispatch has nothing to accept with, and says nothing.
  if (client === undefined) return keptCard(options, delivery, key);
  let recipientMoved = false;
  let answer: AcceptedMessageDelivery;
  const { frame } = options;
  const elapsedMs =
    frame === undefined ? undefined : performance.now() - frame.receivedAtMonotonicMs;
  const timing =
    frame !== undefined && elapsedMs !== undefined && Number.isFinite(elapsedMs) && elapsedMs >= 0
      ? { envoy_stored_at: frame.storedAt, plugin_receipt_to_accept_ms: elapsedMs }
      : undefined;
  try {
    answer = await client.acceptMessageDelivery(
      delivery.id,
      delivery.attempt,
      { actor: { id: options.actorId, kind: "session" } },
      {
        // Runs before the first POST: a recipient that moved by then sent Dispatch nothing.
        beforeFirstSend: () => {
          try {
            options.checkRecipient();
          } catch (error) {
            recipientMoved = true;
            throw error;
          }
        },
        writeReceipt: "required",
        timing,
      }
    );
  } catch (error) {
    // Never unwrap a keyed-write error: even a token refusal can follow a possible commit.
    if (
      !writeOutcomeUnknown(error) &&
      (recipientMoved || isFinalUserTurnRefusal(error, "fresh-accept"))
    )
      return keptCard(options, delivery, key, error);
    return unresolved(options, delivery, error);
  }
  return answeredTurn(options, delivery, key, answer);
}

/**
 * A frame of an attempt this session holds a reservation of: it recovers the attempt
 * (`recoverAttempt`) and never makes a fresh accept. An attempt whose handled marker the bounded
 * history dropped is recorded again first. Anything short of an answer or a final refusal leaves
 * the frame unresolved.
 */
async function recoveredUserTurn(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string,
  alreadyHandled: boolean
): Promise<AcceptedUserTurnDelivery | undefined> {
  if (!alreadyHandled) await options.handle(key, delivery);
  let recovery: AttemptRecovery;
  try {
    options.checkRecipient();
    const client = await options.dispatch();
    if (client === undefined) throw new Error("Dispatch is not configured for acceptance recovery");
    options.checkRecipient();
    recovery = await recoverAttempt(options, {
      client,
      key,
      messageId: delivery.id,
      attempt: delivery.attempt,
      actorId: options.actorId,
      beforeFirstSend: options.checkRecipient,
    });
  } catch (error) {
    return unresolved(options, delivery, error);
  }
  switch (recovery.outcome) {
    case "open-accept":
      return unresolved(options, delivery, recovery.error);
    case "retired":
      warnUnaccepted(options, delivery, recovery.retireFailure ?? recovery.error);
      return undefined;
    case "recovered":
    case "unaccepted": {
      const accepted = await answeredTurn(options, delivery, key, recovery.answer);
      if (recovery.outcome === "unaccepted") unacceptedPathsTaken.add(key);
      return accepted;
    }
  }
}

/** The turn an accept's or a recovery's 200 says to inject. An answer without the stored body
 *  leaves the frame unresolved; one from a server without write receipts retires the
 *  reservation, since no receipt of it can be recovered. */
async function answeredTurn(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string,
  answer: AcceptedMessageDelivery
): Promise<AcceptedUserTurnDelivery> {
  const accepted = acceptedDelivery(answer, delivery, options.dispatch, options.actorId);
  if (accepted === undefined) {
    options.warn({ delivery, reason: "no-body" });
    throw new UserTurnAcceptanceUnresolvedError(
      delivery,
      new Error("acceptance answered without this message's stored body and mode")
    );
  }
  if (answer.write_receipt == null) {
    try {
      await options.retireReservation(key);
    } catch (error) {
      return unresolved(options, delivery, error);
    }
  }
  return accepted;
}

/** Keeps the frame's card: retires its reservation and reports `error`, or the failure to retire
 *  it. */
async function keptCard(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string,
  error?: unknown
): Promise<undefined> {
  let failure = error;
  try {
    await options.retireReservation(key);
  } catch (retiring) {
    failure = retiring;
  }
  if (failure !== undefined) warnUnaccepted(options, delivery, failure);
  return undefined;
}

/** Reports `error` and leaves the frame for recovery. */
function unresolved(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  error: unknown
): never {
  warnUnaccepted(options, delivery, error);
  throw new UserTurnAcceptanceUnresolvedError(delivery, error);
}

/** Reports why `error` left the frame without a turn: an accept Dispatch recorded with no copy of
 *  its answer (`landed`), or any other failure or refusal. */
function warnUnaccepted(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  error: unknown
): void {
  options.warn(
    error instanceof DispatchWriteLandedError
      ? { delivery, error, reason: "landed" }
      : { delivery, error, reason: "failed" }
  );
}
