import type { MessageRead } from "@legion/contracts";
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
  MOVED_ACCEPTED_SEND_REPLY,
} from "@legion/contracts/agent-stream";
import { DELIVERY_ACCEPT_WINDOW_MS } from "@legion/contracts/dispatch-api-limits";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import {
  type DeliveryReplyTarget,
  type DispatchDelivery,
  messageDelivery,
  messageReplyTarget,
  type RenderInboundResult,
} from "@legion/envoy-client/delivery";
import {
  type AcceptedDeliveryAnswer,
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  writeOutcomeUnknown,
} from "@legion/envoy-client/dispatch-http";
import { markClass, messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";
import { type AcceptedUserTurn, handledAttemptKey, parseAttemptKey } from "./dispatch-user-turn";

/**
 * The accept step every Envoy plugin takes before a frame becomes a person's own user turn,
 * written once so a fix to the rule lands in every host: the Oh My Pi extension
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
 *   - an attempt this session has not already handled, as a card or as a turn. A frame of a
 *     handled attempt keeps its card but where a release before write receipts handled the
 *     attempt (`handledTurn`). It becomes a turn from this session's existing acceptance, which
 *     recovery reads, where that acceptance predates write receipts, Dispatch and the host show the
 *     Send never reached the host, and its one answer is this session's moved-Send reply or there
 *     is none, with no bound on its age but the frame's own window in Envoy's stream. Where
 *     Dispatch holds no acceptance of it, unanswered, the frame makes the one accept such an
 *     attempt gets, stating that the earlier release recorded it handled, so Dispatch takes it past
 *     the minute, where the host's record holds no row of its words. Where that record holds a row
 *     of them, which no identity ties to the Send, whether the host has it cannot be told, and the
 *     frame hands nothing over; where that record or Dispatch's thread cannot be read, the frame
 *     stays unresolved.
 *   - the attempt recorded as handled **before** Dispatch is asked, so no later frame can make
 *     a fresh accept for it. A definite refusal keeps its card; an unresolved accept keeps its
 *     reservation and leaves the frame for listener redelivery through recovery only, which
 *     makes an ordinary accept of its own only when Dispatch finds no acceptance of the attempt.
 *     Every step on an attempt runs as the one action its owner allows at a time
 *     (`actOnAttempt`), so no accept of the attempt is open in this process while recovery
 *     reads Dispatch's answer. The record is not skipped
 *     when the accept answers 404: that route answers 404 for a transient database
 *     error too, and forgetting the attempt would let a later forged frame spend it.
 *     The record has one limit: it keys on the attempt
 *     a frame names, so a client on the bus that reads the `message.created` event and names its
 *     attempt before Dispatch's own frame does spends that attempt, and the person's message then
 *     stays a card.
 *   - the accept itself, which is what makes a turn: Dispatch recording that this session
 *     accepted that very attempt. A frame whose whole wait the host's bridge held this session's
 *     lines through states so (`waitedBehindBridge`), so Dispatch takes its first accept past the
 *     minute that wait used up. Where Dispatch answers with a release before write receipts'
 *     acceptance naming a reply, as it answers a repeat accept, Dispatch's thread and the host's
 *     record decide the frame as they decide a handled attempt's (`legacyReplyTurn`): the host's
 *     record that such a release handled the attempt can be gone, as a new pod's is.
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
markClass(UserTurnAcceptanceUnresolvedError, "legion.pi-shared.UserTurnAcceptanceUnresolvedError");

/** A frame of a Send a release before write receipts recorded handled, where Dispatch, or the
 *  host's record of the Send's words (`HandledSendWords`, "unread"), cannot tell whether the Send
 *  reached the host: a read of either failed, or answered nothing of this attempt. Whether the host
 *  has the Send stays undecided until a read can tell, so the frame stays unresolved, with no card
 *  and no turn, and each redelivery reads again (`handledTurn`). A host that reports held Sends
 *  reports it held while it stays so. */
export class UserTurnUndecidedError extends UserTurnAcceptanceUnresolvedError {}
markClass(UserTurnUndecidedError, "legion.pi-shared.UserTurnUndecidedError");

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
      /** Dispatch's answer holds the attempt's handoff pending (`recordsHandoff`): Dispatch
       *  serves the handoff record, and has none of this attempt yet. */
      readonly handoffPending?: true;
    }
);

/** How long after a Stop recorded a withdrawal Dispatch may still record that Stop's answer: its
 *  wait for the answer and its window for a late one. A withdrawal whose time the host holds is
 *  owed its answer only once this has passed (`stopAnswerOwed`). */
export const STOP_ANSWER_WINDOW_MS =
  AGENT_STREAM_INTERRUPT_ANSWER_MS + AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS;

/** What a host saved of when the answer of the Stop that withdrew an attempt is owed to Dispatch.
 *  The host reports the facts, and `stopAnswerOwed` applies the rule to them. */
export type StopAnswerDue =
  /** Owed at once: the host holds no time of the withdrawal, which a process before this one
   *  recorded and saved no time of, or no answer of the Stop names the Send, so Dispatch never
   *  records that Stop's answer for it. */
  | { readonly owed: "at-once" }
  /** The withdrawal was recorded at `recordedAt`, on the host's clock
   *  (`UserTurnWithdrawals.now`), by this process or by one before it that saved the time, and
   *  the Stop's answer may name the Send. */
  | { readonly owed: "after-window"; readonly recordedAt: number };

/** Whether the answer of a Stop's withdrawal whose saved due is `due` is owed at `at`, on the
 *  host's clock: at once, or once `STOP_ANSWER_WINDOW_MS` has passed since the withdrawal was
 *  recorded, after which Dispatch records no answer of that Stop. An answer to a request that
 *  started at `at`, before then, may predate the Stop's own answer, so it finishes nothing. No
 *  answer is owed where the host saved no due (`due` undefined). */
export function stopAnswerOwed(due: StopAnswerDue | undefined, at: number): boolean {
  if (due === undefined) return false;
  return due.owed === "at-once" || due.recordedAt + STOP_ANSWER_WINDOW_MS <= at;
}

/** A host's saved record of the Stops that withdrew a person's Send before the host had it, which
 *  every path that could hand the Send to the host, settle its replay or show it as a card reads as
 *  its action on the attempt (`actOnAttempt`), after the answer it waited for. */
export interface UserTurnWithdrawals {
  /** Whether a Stop withdrew the attempt `key` names: no path hands its Send to the host. */
  withdrawn(key: string): boolean;
  /** The host's clock, in milliseconds, on which `stopAnswerDue` times a withdrawal. */
  now(): number;
  /** When this shared path owes the Stop's answer for attempt `key` to Dispatch
   *  (`stopAnswerOwed`). Undefined for an attempt no Stop withdrew. Undefined means this path
   *  owes no answer, not that every host path has settled the withdrawal. Claude Code answers
   *  native-written withdrawals through an owned thread check. It hides `nativeWritten` keys
   *  here and excludes confirmed keys before reading their due (`receiptConfirmed`,
   *  `receiptAttempts`); those keys can still owe the host's separate Stop answer. */
  stopAnswerDue(key: string): StopAnswerDue | undefined;
  /** Posts on the attempt `target` names the Stop's error reply, which says a Stop withdrew the
   *  Send before it reached the session, and resolves once Dispatch holds it, a post Dispatch made
   *  and gave no copy of its answer for among them. Its caller holds the attempt's owner. `target`
   *  is a frame's delivery, or the reply target of the attempt alone (`messageReplyTarget`). */
  answer(target: DeliveryReplyTarget): Promise<void>;
  /** Records that Dispatch holds the outcome of the attempt `key` names, so that no answer of its
   *  withdrawal is owed from then on. */
  answered(key: string): Promise<void>;
}

/** Whether a Stop withdrew the attempt `key` names, by the host's record `withdrawals`, if any. */
function isWithdrawn(withdrawals: UserTurnWithdrawals | undefined, key: string): boolean {
  return withdrawals?.withdrawn(key) === true;
}

/** What a host saved of one attempt of a person's Send, which each handoff of the Send to the host
 *  reads as its action on the attempt (`actOnAttempt`), right before it would hand the Send over:
 *  the answer from Dispatch that the handoff acts on may predate each of them. A Stop's withdrawal
 *  is none of them: a host with a Stop reads its own record of it first, in that same action, and
 *  answers it in its own way. */
export interface SavedSendFacts {
  /** The host wrote the Send, and Dispatch does not hold its write receipt yet. */
  readonly written: boolean;
  /** Dispatch holds the attempt's outcome: the Send's write receipt, a reply or a host failure. */
  readonly confirmed: boolean;
  /** The host holds the Send unwritten, handed by an earlier frame of the attempt. */
  readonly held: boolean;
}

/** A saved outcome of an attempt that keeps its handoff from handing the Send to the host. */
export type SavedSendOutcome = keyof SavedSendFacts;

/** The saved outcome of an attempt (`facts`) that keeps its handoff from handing the Send to the
 *  host, or undefined when none stands and the handoff hands the Send over. A written Send
 *  settles as taken: the host posts its write receipt where Dispatch does not hold it yet
 *  (`written`), and posts nothing where it does (`confirmed`). A Send the host holds settles as
 *  taken too: the earlier frame's handoff is the one that writes it. Every host's handoff applies
 *  this one rule, a host with a Stop after its own read of the Stop's withdrawal, so a person's
 *  Send reaches its host once. */
export function savedSendOutcome(facts: SavedSendFacts): SavedSendOutcome | undefined {
  if (facts.written) return "written";
  if (facts.confirmed) return "confirmed";
  if (facts.held) return "held";
  return undefined;
}

export type UserTurnAcceptFrame = Pick<
  ConsumerFrame,
  "storedAt" | "storedAtMs" | "delivered" | "receivedAtMonotonicMs"
>;

/** Why a frame's first accept of an attempt comes past Dispatch's minute, which the accept states
 *  (`handled`) so that Dispatch takes it: a release before write receipts recorded the attempt
 *  handled and never accepted it (`unacceptedHandledTurn`), or the frame waited behind the hold of
 *  the host's bridge (`waitedBehindBridge`). */
export type LateAcceptReason = "before_receipts" | "behind_bridge_hold";

/** What a host supplies to the accept step; everything about it that differs between hosts. */
export interface UserTurnAcceptOptions {
  /** The frame as the host rendered it. */
  readonly rendered: RenderInboundResult;
  /** The relay frame's store time, delivery count and monotonic receipt stamp, when it came
   *  through the relay. */
  readonly frame?: UserTurnAcceptFrame | undefined;
  /** Whether this session has already handled the attempt `key` names (`handledAttemptKey`):
   *  the Oh My Pi extension reads its transcript's entries, the Claude Code plugin its state
   *  file. */
  readonly handled: (key: string) => boolean;
  /** Records the attempt as handled, awaited before Dispatch is asked so no later frame naming
   *  it can be accepted. The delivery comes with it for a host whose record names the message
   *  and the attempt rather than the key. `late` is the reason the frame's first accept states
   *  for coming late, where it states one: the host saves it with the reservation the record
   *  makes (`lateAccept`), and a later record of the attempt that gives none keeps it. */
  readonly handle: (
    key: string,
    delivery: DispatchDelivery,
    late?: LateAcceptReason
  ) => void | Promise<void>;
  /** The reason the first accept of the reserved attempt `key` names stated for coming late, as
   *  `handle` saved it with the reservation (`UserTurnReservations.lateAccept`). */
  readonly lateAccept?: (key: string) => LateAcceptReason | undefined;
  /** The session's Dispatch for this one call, bounded by the host's accept timeout; undefined
   *  when Dispatch is not configured, which keeps the card and says nothing. */
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  /** The id this session accepts as, read at the call so a `/clear` moves it. */
  readonly actorId: string;
  /** Throws if the frame's relay or recipient no longer owns this accept. */
  readonly checkRecipient: () => void;
  /** Where the host reports why acceptance supplied no turn. */
  readonly warn: (refusal: UserTurnRefusal) => void;
  /** Whether recovery may still settle this session's reservation of the attempt `key` names.
   *  A frame runs `recoverAttempt`, including the ordinary accept after `RECOVER_NO_ACCEPTANCE`. */
  readonly canRecover: (key: string) => boolean;
  /** Whether Dispatch already holds the attempt's outcome. Read under its owner before any
   *  request: a frame of a confirmed attempt settles as taken, never as a card. */
  readonly receiptConfirmed?: (key: string) => boolean;
  /** Saves a settled answer inside the frame's owned action, before a queued pass can run.
   *  Hosts without durable reservation operations settle their own receipt records. */
  readonly reservations?: Pick<
    UserTurnReservations,
    "confirmReceipt" | "nativeWritten" | "settleNativeWrite"
  >;
  /** Drops the reservation of the attempt `key` names: its frame keeps the card, Dispatch refused
   *  the attempt for good, or a server without write receipts accepted it. */
  readonly retireReservation: (key: string) => void | Promise<void>;
  /** Settles once the host is done with the frame, its handoff made or given up: the frame's
   *  claim on the attempt's handoff ends then, and only then (`frameHandoffs`). */
  readonly handoffEnds: Promise<unknown>;
  /** The host's record of its Stops' withdrawals; a host with no Stop has none. */
  readonly withdrawals?: UserTurnWithdrawals | undefined;
  /** The host's read of what reached it, for a frame of an attempt this session already handled
   *  and holds no reservation of (`handledTurn`). A host that gives none keeps every such frame's
   *  card. */
  readonly handledSends?: HandledSendRecovery | undefined;
  /** Whether the host records the handoff of a Send it accepts now in Dispatch before it happens
   *  (`recordMessageDeliveryHandoff`), so the accept asks `handoff: "required"`: Dispatch then
   *  holds the handoff pending until that record, and a gone session's attempt reads by it. Read
   *  at each accept: a host that cannot make the record for a while asks for none meanwhile. */
  readonly recordsHandoff?: () => boolean;
  /** Whether the host's bridge held this session's lines unanswered without a break from `from`
   *  to `to`, each in milliseconds since the epoch on the host's clock, as the host's own record
   *  shows it across restarts. A host with no bridge gives none, and none of its frames states
   *  that it waited behind one (`waitedBehindBridge`). */
  readonly bridgeHeld?: ((from: number, to: number) => boolean) | undefined;
}

/** What a host's own record holds of the words of a person's Send (`HandledSendRecovery.words`):
 *  its words, or, for a Send of pictures alone, the links its turn and its card give them. */
export type HandledSendWords =
  /** No row of the record holds them: the Send never reached the host. */
  | "absent"
  /** A row of the record holds them, as a turn or as a card. Nothing ties the row to the Send: it
   *  may be the Send's own write or another input that said the same, so whether the host has the
   *  Send cannot be told. */
  | "row"
  /** The host recorded a row it delivered as the Send's message, its turn or its card: the Send
   *  reached the host, which more than the words ties to it. */
  | "delivered"
  /** The record cannot be read now; a later read may. */
  | "unread"
  /** Nothing can be matched: the Send holds neither words nor a picture's link, or the host keeps
   *  no record to read. No later read tells more. */
  | "unmatchable";

/** What a host reads before a frame of an attempt it already handled, and holds no reservation
 *  of, becomes the person's own turn (`handledTurn`). */
export interface HandledSendRecovery {
  /** Whether a release before write receipts recorded the attempt `key` names handled. Such a
   *  release saves no reservation, so the attempt may be a Send it accepted and never handed
   *  over, or one it recorded handled and never accepted. An attempt a release with write
   *  receipts handled is one only where Dispatch answered it with an acceptance a release before
   *  write receipts made (`recordBeforeReceipts`); any other it saved a reservation of, then
   *  retired or settled it, or refused the attempt before any accept, and a frame of it asks
   *  Dispatch nothing. */
  readonly handledBeforeReceipts: (key: string) => boolean;
  /** Records the attempt `key` names handled by a release before write receipts, as
   *  `handledBeforeReceipts` then answers, also after a restart, and resolves once the record is
   *  saved: Dispatch answered this session's accept or recovery of it with such a release's
   *  acceptance naming a reply (`decidedByHostRecord`), while the host's own record of that
   *  release's handling is gone, as a new pod's is with the old pod's disk. */
  readonly recordBeforeReceipts: (key: string) => Promise<void>;
  /** What the host's own record holds of the person's words `body` of the message `messageId`,
   *  which Dispatch stored at `createdAt` (milliseconds since the epoch), as a turn or as a card
   *  (`HandledSendWords`). */
  readonly words: (body: string, createdAt: number, messageId: string) => Promise<HandledSendWords>;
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

/** A server outcome takes precedence over independent receipt evidence, including legacy replies.
 *  A reply on an acceptance made without a write receipt is read further where the host can
 *  (`legacyReplyTurn`). */
function classifyUserTurnReceipt(
  answer: AcceptedDeliveryAnswer
): AcceptedUserTurnDelivery["receipt"] {
  if (answer.answered === true || answer.reply_id != null) return "settled";
  if (answer.write_receipt == null) return "legacy";
  return answer.write_receipt === "written" ? "written" : "unwritten";
}

/** Whether Dispatch's answer to an accept or a recovery of the attempt `key` names leaves that
 *  attempt to the host's record of what reached it (`HandledSendRecovery`): `answer` is this
 *  session's acceptance of the attempt as a user turn, made without a write receipt, that names a
 *  reply, and the attempt is one no Stop withdrew (`withdrawals`) and whose native write the host
 *  holds no evidence of (`reservations`). Every accept this module makes asks for a write receipt,
 *  so such an acceptance is one a release before write receipts made, which Dispatch answers a
 *  repeat accept with too, or one a Dispatch without write receipts made. Such a release's closing
 *  relay posts the moved-Send reply for a Send it never handed over, so the reply alone tells
 *  nothing of whether the host has the Send. Both guards hold for a frame's accept and a recovery
 *  pass alike: a Send a Stop withdrew never runs, and one the host wrote reached it, so either
 *  settles as the answer says. */
function decidedByHostRecord(
  answer: AcceptedDeliveryAnswer,
  key: string,
  withdrawals: UserTurnWithdrawals | undefined,
  reservations: Pick<UserTurnReservations, "nativeWritten"> | undefined
): boolean {
  return (
    answer.write_receipt == null &&
    answer.accepted_as === "user_turn" &&
    answer.reply_id != null &&
    !isWithdrawn(withdrawals, key) &&
    reservations?.nativeWritten(key) !== true
  );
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

/** Whether Dispatch itself refused an accept as stale (`ACCEPT_STALE`): the attempt is the
 *  message's latest, a person asked for it, it did not fail, and no attempt of the message is
 *  accepted, but it was asked for more than a minute ago. Dispatch answers an acceptance this
 *  session already holds before it judges the minute, and no later accept of the attempt can
 *  commit, so the refusal proves no session ever holds the attempt accepted. Every other final
 *  refusal names another owner, a settled outcome or a message this session may not take. */
function isStaleRefusal(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    error.status === 409 &&
    error.code === "ACCEPT_STALE"
  );
}

/** Whether Dispatch itself refused a request of a frame of a handled attempt (`operation`, as in
 *  `isFinalUserTurnRefusal`) because the Send's outcome lies elsewhere, so it runs in no form here.
 *  Of an accept: the attempt failed, which the person was told (`ACCEPT_FAILED`), another attempt
 *  of the message is accepted (`ACCEPT_ALREADY_ACCEPTED`), or a newer attempt superseded this one
 *  (`ACCEPT_SUPERSEDED`), and that attempt runs the Send. Of a recovery: another attempt is
 *  accepted, or the message does not exist (`MESSAGE_NOT_FOUND`), which the recovery route alone
 *  tells apart from a failed read. */
function refusalSettles(error: unknown, operation: "accept" | "recover"): boolean {
  if (!(error instanceof DispatchServiceError) || !error.fromDispatch) return false;
  if (error.status === 404) return operation === "recover" && error.code === "MESSAGE_NOT_FOUND";
  if (error.status !== 409) return false;
  return (
    error.code === "ACCEPT_ALREADY_ACCEPTED" ||
    (operation === "accept" &&
      (error.code === "ACCEPT_FAILED" || error.code === "ACCEPT_SUPERSEDED"))
  );
}

/**
 * The owner of each attempt of a person's Send or Aside in this process, by attempt key
 * (`handledAttemptKey`): the actions queued on the attempt, the one running first. Every path that
 * acts on such an attempt takes it: a frame's accept, fresh or recovered; a recovery pass's step
 * (`/recover`, the unaccepted path's accept, the settle, the handoff to the host); each refusal
 * and reply posted on the attempt, but the posts named below; and the host's handoff. Under it the
 * path reads the attempt's state and acts on that state only, so two paths never act on one
 * attempt at once, and a path that finds the attempt settled by another leaves it alone. A Stop
 * records its withdrawal without taking the owner, since the record only ever adds the
 * withdrawal; every path that would hand the Send to the host, settle its replay or show it as a
 * card reads that record as its action on the attempt (`UserTurnWithdrawals`). These posts do not
 * take it: a BTW's reply, which answers an attempt no accept, recovery or handoff acts on; Oh My
 * Pi's moved-Send reply (`replyToMovedSend`), which goes out as a relay closes and must not hold
 * up the returned copies of its frame. The owner covers one action at a time, never a wait for
 * something that needs the same attempt (a host's queue, a Stop, a picture, the person): between
 * a frame's accept and its frame's end the frame's claim (`frameHandoffs`) says the handoff is
 * that frame's, while the owner is free. Each host process bundles one copy of this module, so the
 * owner is module state and lives for this process only: after a restart the durable state and
 * Dispatch decide.
 */
const attemptQueues = new Map<string, (() => void)[]>();

/** The attempts whose handoff a frame accepted here still owns, each until that frame ends
 *  (`UserTurnAcceptOptions.handoffEnds`) and with the claim's own token, so that a claim that
 *  ends after a later frame claimed the attempt ends nothing of that frame's. */
const frameHandoffs = new Map<string, symbol>();

/** An action queued on an attempt's owner (`queueOnAttempt`). */
interface AttemptAction<T> {
  /** Whether the action waits behind another that holds the attempt. */
  readonly queued: boolean;
  /** The action's result, once its turn came and it ended. */
  readonly done: Promise<T>;
}

/** Queues `act` on the owner of the attempt `key` names: it starts at once when nothing holds the
 *  attempt, and otherwise once every action queued before it has ended. */
function queueOnAttempt<T>(key: string, act: () => T | Promise<T>): AttemptAction<T> {
  const waiting = attemptQueues.get(key);
  if (waiting === undefined) {
    attemptQueues.set(key, []);
    return { queued: false, done: holdAttempt(key, act) };
  }
  const turn = Promise.withResolvers<void>();
  waiting.push(turn.resolve);
  return { queued: true, done: turn.promise.then(() => holdAttempt(key, act)) };
}

/** Runs `act` as the one action on the attempt `key` names (`queueOnAttempt`), waiting its turn. */
export function actOnAttempt<T>(key: string, act: () => T | Promise<T>): Promise<T> {
  return queueOnAttempt(key, act).done;
}

/** Runs `act`, which holds the attempt `key` names, and hands the attempt to the next action. */
async function holdAttempt<T>(key: string, act: () => T | Promise<T>): Promise<T> {
  try {
    return await act();
  } finally {
    const next = attemptQueues.get(key)?.shift();
    if (next !== undefined) next();
    else attemptQueues.delete(key);
  }
}

/** Records that the frame just accepted owns the handoff of the attempt `key` names, until the
 *  frame ends (`ends`). */
function claimFrameHandoff(key: string, ends: Promise<unknown>): void {
  const token = Symbol(key);
  frameHandoffs.set(key, token);
  const end = (): void => {
    if (frameHandoffs.get(key) === token) frameHandoffs.delete(key);
  };
  void ends.then(end, end);
}

/** Whether a frame accepted in this process still owns the handoff of the attempt `key` names
 *  (`frameHandoffs`). A read only: it takes no owner and changes no claim, so its answer can
 *  change at the next await. A host's Stop reads it before it records the withdrawal of an
 *  attempt that no frame it captured holds: such a frame settles the attempt itself. */
export function frameOwnsHandoff(key: string): boolean {
  return frameHandoffs.has(key);
}

/** The attempts whose unaccepted path this process took and settled: the ordinary accept made
 *  after "no acceptance" answered 200 and that answer was handled, or Dispatch refused it for
 *  good. Recovery asks Dispatch to recover none of them again. It lives for this process only:
 *  after a restart, recovery reads Dispatch again. */
const unacceptedPathsTaken = new Set<string>();

/** The attempts a recovery step waits behind another action on (`recoverOnAttempt`), from the
 *  pass that queued it until the step starts: no pass queues a second step for one of them, since
 *  the step reads the attempt's state when its turn comes. */
const queuedRecoveries = new Set<string>();

/** Test seam: `bun test` runs every file in one process, and these records are process-wide. */
export function resetUserTurnAcceptsForTests(): void {
  attemptQueues.clear();
  frameHandoffs.clear();
  unacceptedPathsTaken.clear();
  queuedRecoveries.clear();
}

function acceptedDelivery(
  answer: AcceptedDeliveryAnswer,
  delivery: DispatchDelivery,
  dispatch: () => Promise<DispatchClient | undefined>,
  actorId: string
): AcceptedUserTurnDelivery | undefined {
  const turn = turnFromAccept(answer);
  if (turn === undefined || turn.messageId !== delivery.id) return undefined;
  const receipt = classifyUserTurnReceipt(answer);
  if (receipt === "legacy" || receipt === "written") return { delivery, turn, receipt };
  const confirm = () => confirmWrite(dispatch, actorId, delivery.id, delivery.attempt);
  if (receipt === "settled") return { delivery, turn, receipt, confirmWrite: confirm };
  return {
    delivery,
    turn,
    receipt,
    confirmWrite: confirm,
    ...(answer.handoff === "pending" ? { handoffPending: true as const } : {}),
  };
}

/** The durable receipt operations shared hosts expose, without any host or filesystem types. */
export interface UserTurnReservations {
  receiptAttempts(): readonly string[];
  /** Drops the reservation of the attempt `key` names, which leaves no receipt to recover. */
  retireReservation(key: string): void | Promise<void>;
  /** The reason the first accept of the reserved attempt `key` names stated for coming late,
   *  saved with the reservation (`UserTurnAcceptOptions.handle`), which the unaccepted path's
   *  accept states again (`recoverAttempt`). A host whose frames state none saves none. */
  lateAccept?(key: string): LateAcceptReason | undefined;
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
  | { readonly outcome: "recovered"; readonly answer: AcceptedDeliveryAnswer }
  /** The unaccepted path's ordinary accept answered. Its caller adds the attempt to
   *  `unacceptedPathsTaken` once it has handled the answer. */
  | { readonly outcome: "unaccepted"; readonly answer: AcceptedDeliveryAnswer }
  /** Dispatch refused the recovery or the unaccepted path's accept for good (`error`), and the
   *  reservation is retired, or `retireFailure` says why it could not be: the refusal stays final
   *  either way, so a frame keeps its card, or settles as withdrawn where a Stop withdrew the
   *  attempt, and a pass reports the failure. */
  | { readonly outcome: "retired"; readonly error: unknown; readonly retireFailure?: unknown }
  /** Dispatch refused the unaccepted path's accept of an attempt a Stop withdrew as stale
   *  (`ACCEPT_STALE`, `isStaleRefusal`). The reservation stays: Dispatch shows the Send as it last
   *  did, and the caller posts the Stop's error reply once the withdrawal's answer is owed
   *  (`refuseStaleWithdrawal`). */
  | { readonly outcome: "stale-withdrawal" };

/**
 * The recovery of one reserved attempt, which both a frame of it (`recoveredUserTurn`) and a
 * recovery pass (`recoverReservations`) run as their action on the attempt (`actOnAttempt`), so
 * no accept of the attempt is open in this process meanwhile. It asks Dispatch to recover this
 * session's acceptance; on Dispatch's "no acceptance" it takes the unaccepted path: one ordinary
 * accept, whose 200 is handled as a recovery's. Dispatch serializes it with an earlier process's
 * accept on the message's lock. The accepts are idempotent for this session, whichever acquires
 * the lock first. An attempt a Stop withdrew takes this path too: an accept the dead process sent
 * can commit after "no acceptance", and this accept's answer tells the caller whether Dispatch
 * holds the attempt accepted. The caller then answers the
 * withdrawal where its answer is owed (`finishWithdrawal`), and hands the Send to the host in no
 * case. An attempt whose unaccepted path this process already settled is never recovered again:
 * a frame of it makes that accept directly, and so does a pass for one whose withdrawal's answer
 * is owed, which asks Dispatch nothing else of it. A final refusal of either request retires the
 * reservation, and a final refusal of the accept also settles the path; a failure to retire
 * leaves the refusal final. The one exception is the accept's stale refusal of an attempt a Stop
 * withdrew (`withdrawn`), which settles the path and keeps the reservation (`stale-withdrawal`):
 * Dispatch judges an accept stale only once it found no acceptance of the attempt, and no later
 * accept of it can commit, so no answer of the Stop's reaches Dispatch unless this session posts
 * it. Any other failure throws, leaving the reservation to the next frame or pass.
 * `beforeFirstSend` is a frame's recipient check, run before each request's first POST. The accept
 * states the reason the attempt's first accept stated for coming late, which the host saved with
 * the reservation (`lateAccept`): that accept may have failed without committing, and Dispatch
 * takes this one past its minute for the same reason.
 */
async function recoverAttempt(
  reservations: Pick<UserTurnReservations, "retireReservation" | "lateAccept">,
  request: {
    readonly client: DispatchClient;
    readonly key: string;
    readonly messageId: string;
    readonly attempt: number;
    readonly actorId: string;
    readonly beforeFirstSend?: () => void;
    /** Whether a Stop withdrew the attempt, read when Dispatch refuses its accept. */
    readonly withdrawn: () => boolean;
    /** Whether the host records its handoffs (`UserTurnAcceptOptions.recordsHandoff`). */
    readonly recordsHandoff?: (() => boolean) | undefined;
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
    }
  }
  const late = reservations.lateAccept?.(key);
  try {
    const answer = await client.acceptMessageDelivery(messageId, attempt, actor, {
      beforeFirstSend,
      writeReceipt: "required",
      ...(request.recordsHandoff?.() === true ? { handoff: "required" as const } : {}),
      ...(late === undefined ? {} : { handled: late }),
    });
    return { outcome: "unaccepted", answer };
  } catch (error) {
    // Never unwrap a keyed-write error: even a token refusal can follow a possible commit.
    if (writeOutcomeUnknown(error) || !isFinalUserTurnRefusal(error, "accept")) throw error;
    unacceptedPathsTaken.add(key);
    if (isStaleRefusal(error) && request.withdrawn()) return { outcome: "stale-withdrawal" };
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

/** A recovery step that waits behind another action on its attempt (`recoverOnAttempt`). */
export interface QueuedRecovery {
  readonly key: string;
  /** Settles once the step has had its turn and ended. */
  readonly ended: Promise<void>;
}

/** Queues `step` as one action on the owner of the attempt `key` names (`queueOnAttempt`). A step
 *  that starts at once is awaited; one that waits behind another action on the attempt is not,
 *  and `queued` hears of it. While such a step waits, no other is queued for its attempt
 *  (`queuedRecoveries`): the step reads the attempt's state when its turn comes. */
export async function recoverOnAttempt(
  key: string,
  step: () => Promise<void>,
  queued: ((step: QueuedRecovery) => void) | undefined
): Promise<void> {
  if (queuedRecoveries.has(key)) return;
  const action = queueOnAttempt(key, () => {
    queuedRecoveries.delete(key);
    return step();
  });
  if (!action.queued) {
    await action.done;
    return;
  }
  queuedRecoveries.add(key);
  queued?.({ key, ended: action.done });
}

/** Reconciles existing reservations only, each through `recoverAttempt`. Each attempt's step is
 *  one action on the attempt's owner (`recoverOnAttempt`). A step whose attempt another path holds
 *  waits its turn without holding up the pass: the pass goes on to the next attempt and returns,
 *  `queued` hears of the step, and the step reads the attempt's state when its turn comes. A step
 *  leaves alone an attempt that is no longer reserved, whose handoff a frame accepted here still
 *  owns, or that the host still holds unwritten (`hostHolds`). Once an attempt's unaccepted path
 *  is settled no pass asks for its recovery again: its native write, once seen, is confirmed
 *  directly. An attempt a Stop withdrew is never handed to the host, also where Dispatch finds no
 *  acceptance of it and the unaccepted path's accept answers. One whose withdrawal's answer is
 *  owed (`stopAnswerOwed`) is finished (`finishWithdrawal`), from the unaccepted path's accept
 *  where Dispatch holds no acceptance of it or that path is settled, and refused with the Stop's
 *  error reply where Dispatch refuses that accept as stale (`refuseStaleWithdrawal`). One whose
 *  answer is not owed yet waits for a later step. Only a final refusal, of the recovery or of the
 *  unaccepted path's accept, retires a reservation, but for that stale refusal of a withdrawn
 *  attempt; configuration, persistence, confirmation and handoff failures leave it recoverable.
 *  Where the host records attempts handled before receipts (`recordBeforeReceipts`), a step whose
 *  answer leaves the attempt to the host's record (`decidedByHostRecord`) records the attempt so,
 *  retires its reservation and hands nothing over, also where the host asks for a handoff: the
 *  attempt's frame decides it, which the record sends through Dispatch's thread and the host's
 *  record of the words (`handledTurn`). Claude Code, the one host that keeps that record, hands no
 *  Send over from a pass, and Codex, whose pass hands over a Send Dispatch holds accepted and
 *  unwritten, keeps none. Every failure of a step goes to `warn`. */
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
  /** The host's record of its Stops' withdrawals; a host with no Stop has none. */
  readonly withdrawals?: UserTurnWithdrawals;
  /** Whether the host records its handoffs (`UserTurnAcceptOptions.recordsHandoff`), so a
   *  recovery's accept asks `handoff: "required"` as the frame's would. */
  readonly recordsHandoff?: () => boolean;
  /** Whether a live command holds this attempt. Read only inside its owned recovery step, so a
   *  command that started while the step waited is left to its running frame too. */
  readonly commandRunning: (key: string) => boolean;
  /** Whether the host still holds the attempt's Send, which this process handed it and the host
   *  has not written yet, so the Send's native write confirms it and the step asks
   *  Dispatch nothing. Read only inside its owned recovery step, as `commandRunning` is. A host
   *  that gives none holds no Send this way. */
  readonly hostHolds?: (key: string) => boolean;
  /** Records an attempt handled by a release before write receipts, where the host decides a frame
   *  of one (`HandledSendRecovery.recordBeforeReceipts`). A host that gives none settles a
   *  recovery that names a reply on such a release's acceptance as any other reply. */
  readonly recordBeforeReceipts?: HandledSendRecovery["recordBeforeReceipts"];
  readonly warn: (messageId: string, error: unknown) => void;
  /** Hears of each step that waits behind another action on its attempt. */
  readonly queued?: (step: QueuedRecovery) => void;
}): Promise<void> {
  for (const key of options.state.receiptAttempts()) {
    const parsed = parseAttemptKey(key);
    if (parsed === undefined) continue;
    const { messageId, attempt } = parsed;
    await recoverOnAttempt(
      key,
      () => recoveryStep(options, key, messageId, attempt),
      options.queued
    );
  }
}

/** Finishes the withdrawal of the attempt `key` names whose Stop answer is owed
 *  (`stopAnswerOwed`), from Dispatch's answer `accepted`: an attempt Dispatch holds accepted and
 *  not settled gets the Stop's error reply, and one Dispatch settled, by the Stop's own answer
 *  among others, gets nothing. Either way no answer is owed after it. Its caller holds the
 *  attempt's owner. */
async function finishWithdrawal(
  withdrawals: UserTurnWithdrawals,
  key: string,
  accepted: AcceptedUserTurnDelivery
): Promise<void> {
  if (accepted.receipt === "unwritten" || accepted.receipt === "legacy") {
    await withdrawals.answer(accepted.delivery);
  }
  await withdrawals.answered(key);
}

/** Finishes the withdrawal of the attempt `key` names whose unaccepted path's accept Dispatch
 *  refused as stale (`stale-withdrawal`), once its Stop answer is owed (`stopAnswerOwed`): no
 *  session holds the attempt accepted and none can, and Dispatch never recorded the Stop's
 *  answer, so the Stop's error reply goes out on `target`, and no answer is owed after it. A
 *  reply that cannot be posted rejects and leaves the reservation to the next frame or pass. Its
 *  caller holds the attempt's owner. */
async function refuseStaleWithdrawal(
  withdrawals: UserTurnWithdrawals,
  key: string,
  target: DeliveryReplyTarget
): Promise<void> {
  await withdrawals.answer(target);
  await withdrawals.answered(key);
}

/** One attempt's step of a recovery pass (`recoverReservations`), holding the attempt. It never
 *  rejects: a failure goes to `warn`. */
async function recoveryStep(
  options: Parameters<typeof recoverReservations>[0],
  key: string,
  messageId: string,
  attempt: number
): Promise<void> {
  const { state, actorId, dispatch, withdrawals } = options;
  const withdrawn = (): boolean => isWithdrawn(withdrawals, key);
  // Another path may have settled the attempt, or accepted it for a frame still on its way, or
  // the host may hold it unwritten from an earlier handoff, whose native write confirms it.
  if (
    (frameHandoffs.has(key) && !withdrawn()) ||
    options.commandRunning(key) ||
    options.hostHolds?.(key) === true ||
    !state.receiptAttempts().includes(key)
  )
    return;
  // An attempt whose unaccepted path this process settled is asked of no more, but for a
  // withdrawal whose answer is owed: its step makes that path's accept, as a frame of it does.
  if (
    unacceptedPathsTaken.has(key) &&
    (withdrawals === undefined ||
      !stopAnswerOwed(withdrawals.stopAnswerDue(key), withdrawals.now()))
  ) {
    if (state.nativeWritten(key))
      await state
        .settleNativeWrite(key, () => confirmWrite(dispatch, actorId, messageId, attempt))
        .catch((error: unknown) => options.warn(messageId, error));
    return;
  }
  try {
    const client = await dispatch();
    if (client === undefined) return;
    const asked = withdrawals?.now();
    const recovery = await recoverAttempt(state, {
      client,
      key,
      messageId,
      attempt,
      actorId,
      withdrawn,
      recordsHandoff: options.recordsHandoff,
    });
    if (recovery.outcome === "retired") {
      if (recovery.retireFailure !== undefined) options.warn(messageId, recovery.retireFailure);
      return;
    }
    if (recovery.outcome === "stale-withdrawal") {
      if (
        asked !== undefined &&
        withdrawals !== undefined &&
        stopAnswerOwed(withdrawals.stopAnswerDue(key), asked)
      ) {
        await refuseStaleWithdrawal(
          withdrawals,
          key,
          messageReplyTarget({ id: messageId, attempt })
        );
      }
      return;
    }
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
    if (
      asked !== undefined &&
      withdrawals !== undefined &&
      stopAnswerOwed(withdrawals.stopAnswerDue(key), asked)
    ) {
      await finishWithdrawal(withdrawals, key, accepted);
      return;
    }
    if (
      options.recordBeforeReceipts !== undefined &&
      decidedByHostRecord(answer, key, withdrawals, state)
    ) {
      await options.recordBeforeReceipts(key);
      await state.retireReservation(key);
      return;
    }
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
        else if (options.recovery.kind === "handoff" && !withdrawn())
          await options.recovery.handoff(accepted);
    }
    if (recovery.outcome === "unaccepted") unacceptedPathsTaken.add(key);
  } catch (error) {
    options.warn(messageId, error);
  }
}

/**
 * The stored turn, undefined for a frame that keeps its card, or "taken" for a frame whose saved
 * outcome Dispatch already holds, no request, card or handoff, or one of an attempt a release
 * before write receipts handled whose Send the host recorded delivered (`handledTurn`). A frame
 * of an attempt a Stop withdrew that holds no delivery Dispatch accepted returns "withdrawn": no
 * handoff or card.
 * A withdrawn attempt that Dispatch answered accepted comes back as that delivery, and the host
 * reads the withdrawal itself before any handoff. A frame of an attempt a release before write
 * receipts handled, whose words a row of the host's record holds or whose attempt Dispatch holds
 * answered with the cannot-tell reason, returns "cannot-tell": whether the host has the Send
 * cannot be told, so no turn, card or handoff follows, and the host answers the attempt with its
 * cannot-tell reply (`handledTurn`). So does a frame whose accept or recovery Dispatch answers
 * with such a release's acceptance naming a reply, which the host's record may no longer show
 * handled (`legacyReplyTurn`). One whose outcome Dispatch shows already reached the person
 * or lies elsewhere, with another attempt or with no message at all, or whose attempt Dispatch
 * holds as another session's, returns "settled": no turn, card or handoff, and nothing posted. One
 * of which Dispatch or the host's record cannot tell whether the Send reached the host rejects
 * with UserTurnUndecidedError, a kind of unresolved acceptance, and one whose recipient check
 * fails rejects with that check's error. Unresolved acceptance rejects with
 * UserTurnAcceptanceUnresolvedError: no card or native action, and no wait beyond this call but
 * the attempt's turn at its owner (`actOnAttempt`), which the accept holds throughout. A frame
 * of an attempt this session holds a reservation of recovers it (`recoveredUserTurn`); any other
 * frame of an attempt not yet handled makes a fresh accept (`freshUserTurn`), which states the
 * host's bridge's hold where that hold covers the frame's wait (`waitedBehindBridge`). An accepted
 * turn comes with the frame's claim on the attempt's handoff, taken before the owner lets go, which
 * ends with the frame (`handoffEnds`); a frame whose turn finds another frame's claim leaves the
 * attempt to that frame and rejects as unresolved, saying nothing, so the listener sends it again
 * once that frame is done.
 */
export function acceptUserTurn(
  options: UserTurnAcceptOptions & {
    readonly receiptConfirmed?: undefined;
    readonly withdrawals?: undefined;
    readonly handledSends?: undefined;
  }
): Promise<AcceptedUserTurnDelivery | undefined>;
export function acceptUserTurn(
  options: UserTurnAcceptOptions & {
    readonly receiptConfirmed?: undefined;
    readonly withdrawals: UserTurnWithdrawals;
    readonly handledSends?: undefined;
  }
): Promise<AcceptedUserTurnDelivery | "withdrawn" | undefined>;
export function acceptUserTurn(
  options: UserTurnAcceptOptions & {
    readonly withdrawals: UserTurnWithdrawals;
    readonly handledSends?: undefined;
  }
): Promise<AcceptedUserTurnDelivery | "taken" | "withdrawn" | undefined>;
export function acceptUserTurn(
  options: UserTurnAcceptOptions & {
    readonly withdrawals?: undefined;
    readonly handledSends?: undefined;
  }
): Promise<AcceptedUserTurnDelivery | "taken" | undefined>;
export function acceptUserTurn(
  options: UserTurnAcceptOptions & { readonly handledSends: HandledSendRecovery }
): Promise<
  AcceptedUserTurnDelivery | "taken" | "withdrawn" | "cannot-tell" | "settled" | undefined
>;
export function acceptUserTurn(
  options: UserTurnAcceptOptions
): Promise<
  AcceptedUserTurnDelivery | "taken" | "withdrawn" | "cannot-tell" | "settled" | undefined
> {
  const { rendered } = options;
  if (!isUserTurnCandidate(rendered)) return Promise.resolve(undefined);
  const { delivery } = rendered;
  const key = handledAttemptKey(delivery.id, delivery.attempt);
  return actOnAttempt(key, async () => {
    const accepted = await frameAccept(options, delivery, key);
    if (typeof accepted === "object" && !isWithdrawn(options.withdrawals, key))
      claimFrameHandoff(key, options.handoffEnds);
    return accepted;
  });
}

/** A frame's accept of the attempt `key` names, holding the attempt (`acceptUserTurn`). A frame
 *  that would recover an attempt whose handoff another frame still owns leaves it to that frame:
 *  it rejects as unresolved, saying nothing. A frame of an attempt already handled and holding no
 *  reservation keeps its card, but where a release before write receipts handled the attempt:
 *  there Dispatch and the host's read decide (`handledTurn`), and a frame neither can decide yet
 *  stays unresolved. The host's record of its Stops' withdrawals is read before a fresh accept and
 *  again once Dispatch answered: a frame of an attempt a Stop withdrew makes no fresh accept and
 *  keeps no card, and one whose withdrawal's answer was owed when its request started finishes it
 *  (`finishWithdrawal`), or refuses it where Dispatch refused the unaccepted path's accept as
 *  stale (`refuseStaleWithdrawal`), before the host reads the withdrawal again. */
async function frameAccept(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string
): Promise<
  AcceptedUserTurnDelivery | "taken" | "withdrawn" | "cannot-tell" | "settled" | undefined
> {
  const { withdrawals } = options;
  const withdrawn = (): boolean => isWithdrawn(withdrawals, key);
  // A confirmed outcome needs no request or handoff, including a confirmed withdrawal.
  if (options.receiptConfirmed?.(key)) return "taken";
  const alreadyHandled = options.handled(key);
  const asked = withdrawals?.now();
  let accepted: AcceptedUserTurnDelivery | undefined;
  // Reservations outlive bounded handled-marker histories. They authorize no fresh accept but
  // the unaccepted path's.
  if (options.canRecover(key)) {
    if (frameHandoffs.has(key) && !withdrawn()) {
      throw new UserTurnAcceptanceUnresolvedError(
        delivery,
        new Error("another frame of this attempt holds its handoff")
      );
    }
    const recovered = await recoveredUserTurn(options, delivery, key, alreadyHandled, asked);
    if (recovered === "cannot-tell") return recovered;
    accepted = recovered;
  } else if (withdrawn()) {
    return "withdrawn";
  } else if (alreadyHandled) {
    const { handledSends } = options;
    const handled =
      handledSends?.handledBeforeReceipts(key) === true
        ? await handledTurn(options, handledSends, delivery, key)
        : undefined;
    if (handled === "cannot-tell" || handled === "settled" || handled === "taken") return handled;
    if (handled === "card") return undefined;
    if (handled === undefined) {
      options.warn({ delivery, reason: "handled" });
      return undefined;
    }
    accepted = handled;
  } else {
    const fresh = await freshUserTurn(options, delivery, key);
    if (fresh === "cannot-tell") return fresh;
    accepted = fresh;
  }
  if (
    options.reservations !== undefined &&
    (accepted?.receipt === "settled" || accepted?.receipt === "written")
  ) {
    try {
      await settleReservation(options.reservations, key, accepted);
    } catch (error) {
      return unresolved(options, delivery, error);
    }
  }
  if (withdrawals === undefined || asked === undefined || !withdrawn()) return accepted;
  if (accepted === undefined) return "withdrawn";
  if (stopAnswerOwed(withdrawals.stopAnswerDue(key), asked)) {
    try {
      await finishWithdrawal(withdrawals, key, accepted);
    } catch (error) {
      return unresolved(options, delivery, error);
    }
  }
  return accepted;
}

/**
 * Whether the frame's first accept, at `now` on the host's clock, comes after a wait behind the
 * hold of the host's bridge, which held this session's lines unanswered, as the host's record of
 * that hold shows it (`bridgeHeld`), so the accept states it (`handled: "behind_bridge_hold"`).
 * Either the frame is on its first delivery (`delivered` 1) and the hold ran without a break from
 * the time Envoy's stream stored it to its receipt here, so the listener kept it back behind the
 * session's window of frames those held lines fill, and no host had it before; or the host
 * received it within Dispatch's minute of that store and the hold ran from that receipt until
 * now. A copy delivered before and received past the minute, or one whose wait the hold does not
 * cover without a gap, may have reached a host already or waited for another cause, so its late
 * accept stays refused. The store time is the NATS server's clock (`ConsumerFrame.storedAtMs`),
 * and the hold's and the receipt's are the host's.
 */
function waitedBehindBridge(options: UserTurnAcceptOptions, now: number): boolean {
  const { frame, bridgeHeld } = options;
  if (frame === undefined || bridgeHeld === undefined) return false;
  const received = now - (performance.now() - frame.receivedAtMonotonicMs);
  if (frame.delivered === 1 && bridgeHeld(frame.storedAtMs, received)) return true;
  return received - frame.storedAtMs <= DELIVERY_ACCEPT_WINDOW_MS && bridgeHeld(received, now);
}

/**
 * A frame's first accept of an attempt: it records the attempt, then asks Dispatch to accept it
 * once. A failure before any request can have reached Dispatch, and Dispatch's final refusal,
 * keep the frame's card and retire its reservation; any other failure leaves it unresolved.
 * `handledBefore` is the client a frame of an attempt a release before write receipts recorded
 * handled and never accepted read Dispatch with (`unacceptedHandledTurn`): the accept is made with
 * it and says the attempt was handled so, so Dispatch takes it past its minute, and a refusal that
 * shows the Send's outcome lies elsewhere makes it run in no form ("settled", `refusalSettles`).
 * Any other frame whose wait the host's bridge held throughout says that instead
 * (`waitedBehindBridge`). The record saves the reason the accept states, so an unresolved accept's
 * retry, which the unaccepted path makes (`recoverAttempt`), states it again. Dispatch's answer
 * becomes the frame's turn as a recovery's does (`answeredTurn`).
 */
async function freshUserTurn(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string
): Promise<AcceptedUserTurnDelivery | "cannot-tell" | undefined>;
async function freshUserTurn(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string,
  handledBefore: DispatchClient
): Promise<AcceptedUserTurnDelivery | "cannot-tell" | "settled" | undefined>;
async function freshUserTurn(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string,
  handledBefore?: DispatchClient
): Promise<AcceptedUserTurnDelivery | "cannot-tell" | "settled" | undefined> {
  const handled: LateAcceptReason | undefined =
    handledBefore !== undefined
      ? "before_receipts"
      : waitedBehindBridge(options, Date.now())
        ? "behind_bridge_hold"
        : undefined;
  await options.handle(key, delivery, handled);
  let client = handledBefore;
  try {
    options.checkRecipient();
    client ??= await options.dispatch();
    if (client !== undefined) options.checkRecipient();
  } catch (error) {
    return keptCard(options, delivery, key, error);
  }
  // A session with no Dispatch has nothing to accept with, and says nothing.
  if (client === undefined) return keptCard(options, delivery, key);
  let recipientMoved = false;
  let answer: AcceptedDeliveryAnswer;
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
        ...(options.recordsHandoff?.() === true ? { handoff: "required" as const } : {}),
        ...(handled === undefined ? {} : { handled }),
        timing,
      }
    );
  } catch (error) {
    // Never unwrap a keyed-write error: even a token refusal can follow a possible commit.
    if (
      !writeOutcomeUnknown(error) &&
      (recipientMoved || isFinalUserTurnRefusal(error, "fresh-accept"))
    ) {
      const kept = await keptCard(options, delivery, key, error);
      return handledBefore !== undefined && refusalSettles(error, "accept") ? "settled" : kept;
    }
    return unresolved(options, delivery, error);
  }
  return answeredTurn(options, client, delivery, key, answer);
}

/**
 * A frame of an attempt a release before write receipts handled, of which this session holds no
 * reservation. Such a release, whose bridge kept no journal, records each attempt handled before it
 * asks Dispatch, so the frame a restart brings back may be of a Send it accepted and then never
 * handed over, or of one a stop ended it on before it accepted it. Where Dispatch holds this
 * session's acceptance of the attempt made without a write receipt, which only such a release
 * makes, Dispatch's thread and the host's record of the words decide (`handledSendOutcome`). An
 * acceptance with a write receipt is one a release with write receipts made, which may have
 * written the Send, so it runs in no form ("settled"), and an acceptance Dispatch records as no
 * user turn keeps the card. A Send the host recorded delivered already reached it, so it is taken
 * as it stands ("taken"): no turn, card or handoff, and nothing posted, so a frame that comes back
 * after the Send ran, as its turn or as its card, runs it no second time and says nothing of it
 * that is not so. Where Dispatch holds no acceptance of it, the unaccepted path decides
 * (`unacceptedHandledTurn`). A refusal of the recovery that shows the Send's outcome lies
 * elsewhere runs it in no form ("settled", `refusalSettles`), and the host is told it. A Dispatch
 * that cannot be read, refuses the recovery otherwise or answers nothing of this message leaves
 * the frame undecided (`UserTurnUndecidedError`), and each redelivery reads again: a card could
 * show the Send a second time. A recipient check that fails runs the frame in no form here
 * (`ensureRecipient`). The Send becomes the turn however long ago Dispatch opened its attempt: the
 * listener's stream brings a frame back only within its duplicate window
 * (`DELIVERY_DUPLICATE_WINDOW_MS` in `@legion/contracts`), and the host holds it to no bound of its
 * own.
 */
async function handledTurn(
  options: UserTurnAcceptOptions,
  recovery: HandledSendRecovery,
  delivery: DispatchDelivery,
  key: string
): Promise<AcceptedUserTurnDelivery | "taken" | "cannot-tell" | "settled" | "card" | undefined> {
  let client: DispatchClient | undefined;
  let answer: AcceptedDeliveryAnswer;
  try {
    options.checkRecipient();
    client = await options.dispatch();
    // A session with no Dispatch has no read that could ever decide the frame: kept undecided, it
    // would come back until Envoy's stream drops it at its duplicate window, and the Send would
    // never run. Such a session accepts no Send, so it shows each one as its card.
    if (client === undefined) return undefined;
    options.checkRecipient();
    answer = await client.recoverMessageDelivery(
      delivery.id,
      delivery.attempt,
      { actor: { id: options.actorId, kind: "session" } },
      { beforeFirstSend: options.checkRecipient }
    );
  } catch (error) {
    ensureRecipient(options, delivery);
    if (client !== undefined && isNoAcceptance(error)) {
      return unacceptedHandledTurn(options, recovery, client, delivery, key);
    }
    if (refusalSettles(error, "recover")) {
      warnUnaccepted(options, delivery, error);
      return "settled";
    }
    throw new UserTurnUndecidedError(delivery, error);
  }
  try {
    const turn = turnFromAccept(answer);
    if (turn === undefined || turn.messageId !== delivery.id) {
      throw new Error("recovery answered without this message's stored body and mode");
    }
    // Any write_receipt here (pending, written, unconfirmed, taken) is a receipts-taking plugin's
    // accept, not an earlier release's, so it never runs again. Dispatch expires a pending one only
    // once its session is gone, and never where its handoff is recorded.
    if (answer.write_receipt != null) return "settled";
    if (answer.accepted_as !== "user_turn") return undefined;
    const thread = await client.getMessageThread(delivery.id, options.actorId);
    const outcome = await handledSendOutcome(
      thread,
      delivery,
      options.actorId,
      turn.body,
      recovery
    );
    if (outcome === "turn") return { delivery, turn, receipt: "legacy" };
    return outcome;
  } catch (error) {
    throw error instanceof UserTurnUndecidedError
      ? error
      : new UserTurnUndecidedError(delivery, error);
  }
}

/** Throws the error of the host's recipient check where that check fails for the frame of
 *  `delivery`, and tells the host why. A failed check proves the frame is no longer this session's
 *  to hand over, its relay closed or the session moved, so the frame runs in no form here, and the
 *  check's own error returns it to whoever takes it next. */
function ensureRecipient(options: UserTurnAcceptOptions, delivery: DispatchDelivery): void {
  try {
    options.checkRecipient();
  } catch (error) {
    warnUnaccepted(options, delivery, error);
    throw error;
  }
}

/**
 * A frame of an attempt a release before write receipts recorded handled, of which Dispatch holds
 * no acceptance by this session (`handledTurn`, on its "no acceptance"). Such a release records an
 * attempt handled before it accepts it, so a stop between the two leaves a Send it never accepted
 * and never showed; but it also kept as a card an attempt whose accept failed, or that it had no
 * Dispatch to accept with. So where Dispatch's thread shows the attempt this session's, never
 * accepted, not withdrawn, not failed and unanswered, the host's record of the Send's words
 * decides, as for an accepted attempt (`handledSendOutcome`): no row of them, a card's row that
 * names the message among them, makes the one accept such an attempt gets (`freshUserTurn`), made
 * with `client`, which states that the earlier release recorded it handled, so Dispatch takes it
 * past its minute; a row of them makes it one that cannot be told, as does an answer that gave the
 * cannot-tell reason. An attempt the thread shows withdrawn, failed or otherwise answered runs in
 * no form ("settled"), and so does one it shows another session's, which the host is told of.
 * Where the record or the thread cannot be read, or the thread shows no such attempt, one accepted
 * since recovery asked, or no time of the message, the frame stays unresolved
 * (`UserTurnUndecidedError`), and each redelivery reads again: a card could show the Send a second
 * time, and nothing yet tells whether it never ran. A Send the record can match nothing of keeps
 * its card. "card" is the accept's own final refusal, which keeps the card and has said why, but
 * for one that shows the Send's outcome lies elsewhere, which runs it in no form ("settled"); an
 * accept whose recipient check failed rejects with that check's error.
 */
async function unacceptedHandledTurn(
  options: UserTurnAcceptOptions,
  recovery: HandledSendRecovery,
  client: DispatchClient,
  delivery: DispatchDelivery,
  key: string
): Promise<AcceptedUserTurnDelivery | "cannot-tell" | "settled" | "card" | undefined> {
  let words: HandledSendWords;
  try {
    const thread = await client.getMessageThread(delivery.id, options.actorId);
    const message =
      thread.message.id === delivery.id
        ? thread.message
        : thread.replies?.find((reply) => reply.id === delivery.id);
    const attempt = message?.deliveries?.find((each) => each.attempt === delivery.attempt);
    if (message === undefined || attempt === undefined) {
      throw new Error("Dispatch's thread shows no such attempt");
    }
    if (attempt.session_id !== options.actorId) {
      warnUnaccepted(
        options,
        delivery,
        new Error(`Dispatch holds this attempt as session ${attempt.session_id}'s`)
      );
      return "settled";
    }
    // An accept an earlier process sent can commit after recovery answered that there was none:
    // the next frame's recovery finds it.
    if (attempt.accepted_at != null) {
      throw new Error("Dispatch holds the attempt accepted since recovery asked");
    }
    if (attempt.withdrawn_at != null || attempt.state === "failed" || attempt.reply_id != null)
      return "settled";
    if (attempt.reply_reason === "transcript_unread") return "cannot-tell";
    if (attempt.reply_reason != null) return "settled";
    const createdAt = Date.parse(message.created_at);
    if (!Number.isFinite(createdAt)) throw new Error("Dispatch's thread gives the message no time");
    words = await recovery.words(message.body, createdAt, delivery.id);
  } catch (error) {
    throw new UserTurnUndecidedError(delivery, error);
  }
  switch (words) {
    case "absent": {
      const accepted = await freshUserTurn(options, delivery, key, client);
      if (accepted !== undefined) return accepted;
      // A frame no longer this session's shows nothing. Otherwise Dispatch refused the accept for
      // good, and the words check found no row and no card of the Send in the host's record, so its
      // card runs it once and repeats nothing: a message ACCEPT_NOT_* or ACCEPT_WRITTEN_BY_AGENT
      // names is a card by nature, and one refused as stale, forbidden or unauthenticated goes the
      // ordinary way of a Send Dispatch did not accept.
      options.checkRecipient();
      return "card";
    }
    case "row":
    case "delivered":
      return "cannot-tell";
    case "unread":
      throw wordsUnread(delivery);
    case "unmatchable":
      return undefined;
  }
}

/**
 * Whether `reply`, the answer Dispatch's record names on an attempt, is the moved-Send reply
 * (`MOVED_ACCEPTED_SEND_REPLY`) the session `actorId` posted itself: the one answer that says only
 * that the session's relay closed before its host had the Send. `attemptRecord` reads an attempt so
 * answered as one that never reached the host, and claude-envoy's router lets the session's
 * cannot-tell reply replace it (`answeredByOwnMovedReply`, `packages/claude-envoy/src/user-turn-router.ts`).
 */
export function isOwnMovedReply(
  reply: Pick<MessageRead["message"], "author" | "body">,
  actorId: string
): boolean {
  return (
    reply.author.kind === "session" &&
    reply.author.id === actorId &&
    reply.body === MOVED_ACCEPTED_SEND_REPLY
  );
}

/**
 * What Dispatch's `thread` of the Send `delivery` names shows of its attempt, before the host's
 * record of its words is read: the message's time where Dispatch's record leaves the attempt one
 * that never reached the host, "cannot-tell" where Dispatch holds it answered with the cannot-tell
 * reason, "settled" where its outcome already reached the person, and undefined where the thread
 * cannot tell: it shows no such attempt, no reply the attempt names, or no time of the message. An
 * attempt whose one answer is the moved-Send reply this session posted never reached the host when
 * that reply went out: a closing relay posts it only for a frame whose handoff never started. Any
 * other answer, a withdrawal or a failure settled the attempt with something the person has read.
 */
function attemptRecord(
  thread: MessageRead,
  delivery: Pick<DispatchDelivery, "id" | "attempt">,
  actorId: string
): { readonly createdAt: number } | "cannot-tell" | "settled" | undefined {
  const message =
    thread.message.id === delivery.id
      ? thread.message
      : thread.replies?.find((reply) => reply.id === delivery.id);
  const attempt = message?.deliveries?.find((each) => each.attempt === delivery.attempt);
  if (message === undefined || attempt === undefined) return undefined;
  if (attempt.withdrawn_at != null || attempt.state === "failed") return "settled";
  if (attempt.reply_reason === "transcript_unread") return "cannot-tell";
  if (attempt.reply_reason != null) return "settled";
  if (attempt.reply_id != null) {
    const reply = thread.replies?.find((each) => each.id === attempt.reply_id);
    if (reply === undefined) return undefined;
    if (!isOwnMovedReply(reply, actorId)) return "settled";
  }
  const createdAt = Date.parse(message.created_at);
  return Number.isFinite(createdAt) ? { createdAt } : undefined;
}

/**
 * What Dispatch's `thread` of the Send `delivery` names shows of its attempt (`attemptRecord`):
 * "turn" where Dispatch's record leaves the attempt one that never reached the host,
 * "cannot-tell" where Dispatch holds it answered with the cannot-tell reason, and undefined
 * otherwise. The Claude Code bridge copies this rule (`unreached`), held to it by
 * `packages/contracts/fixtures/handled-send-replies.json`.
 */
export function handledAttemptOutcome(
  thread: MessageRead,
  delivery: Pick<DispatchDelivery, "id" | "attempt">,
  actorId: string
): "turn" | "cannot-tell" | undefined {
  const record = attemptRecord(thread, delivery, actorId);
  if (typeof record === "object") return "turn";
  return record === "cannot-tell" ? record : undefined;
}

/**
 * What Dispatch's record of the Send `delivery` (`attemptRecord`) and the host's record of its
 * words show of its attempt: "turn" where it never reached the host, "taken" where the host
 * recorded it delivered, "cannot-tell" where whether it did cannot be told, "settled" where its
 * outcome already reached the person, so it runs in no form, and undefined where the frame keeps
 * its card. A later process of that release may still have shown the frame as a card since the
 * moved-Send reply, an attempt with no answer at all may have reached the host before its process
 * died, and a frame can come back once the Send ran, so for each the host's own record decides
 * (`HandledSendRecovery.words`): no row of the words makes the turn, a row the host recorded
 * delivered as the message takes the Send as it stands, and a row of the words that nothing but
 * the words ties to the Send makes it one that cannot be told. A thread that cannot tell, or a
 * record that cannot be read, leaves the frame unresolved (`UserTurnUndecidedError`), as on the
 * unaccepted path: a card could show the Send a second time, and nothing yet tells whether it
 * never reached the host, so each redelivery reads again until a read decides it. A Send the
 * record can match nothing of keeps the card.
 */
async function handledSendOutcome(
  thread: MessageRead,
  delivery: DispatchDelivery,
  actorId: string,
  body: string,
  recovery: HandledSendRecovery
): Promise<"turn" | "taken" | "cannot-tell" | "settled" | undefined> {
  const record = attemptRecord(thread, delivery, actorId);
  if (record === undefined) {
    throw new UserTurnUndecidedError(
      delivery,
      new Error("Dispatch's thread cannot tell what became of the attempt")
    );
  }
  if (typeof record !== "object") return record;
  switch (await recovery.words(body, record.createdAt, delivery.id)) {
    case "absent":
      return "turn";
    case "delivered":
      return "taken";
    case "row":
      return "cannot-tell";
    case "unread":
      throw wordsUnread(delivery);
    case "unmatchable":
      return undefined;
  }
}

/** The frame of `delivery` stays undecided: the host's record of the Send's words cannot be read
 *  (`HandledSendWords`, "unread"). */
function wordsUnread(delivery: DispatchDelivery): UserTurnUndecidedError {
  return new UserTurnUndecidedError(
    delivery,
    new Error("this session's record of the Send's words cannot be read")
  );
}

/**
 * A frame of an attempt this session holds a reservation of: it runs `recoverAttempt`, including
 * the ordinary accept after `RECOVER_NO_ACCEPTANCE`. An attempt whose handled marker the bounded
 * history dropped is recorded again first. Anything short of an answer or a final refusal leaves
 * the frame unresolved. A stale refusal of a withdrawn attempt's accept (`stale-withdrawal`)
 * answers undefined, after the Stop's error reply on the frame's delivery where the withdrawal's
 * answer was owed at `asked`, the host's clock when the frame's request started.
 */
async function recoveredUserTurn(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string,
  alreadyHandled: boolean,
  asked: number | undefined
): Promise<AcceptedUserTurnDelivery | "cannot-tell" | undefined> {
  if (!alreadyHandled) await options.handle(key, delivery);
  let client: DispatchClient | undefined;
  let recovery: AttemptRecovery;
  try {
    options.checkRecipient();
    client = await options.dispatch();
    if (client === undefined) throw new Error("Dispatch is not configured for acceptance recovery");
    options.checkRecipient();
    recovery = await recoverAttempt(options, {
      client,
      key,
      messageId: delivery.id,
      attempt: delivery.attempt,
      actorId: options.actorId,
      beforeFirstSend: options.checkRecipient,
      withdrawn: () => isWithdrawn(options.withdrawals, key),
      recordsHandoff: options.recordsHandoff,
    });
  } catch (error) {
    return unresolved(options, delivery, error);
  }
  switch (recovery.outcome) {
    case "retired":
      warnUnaccepted(options, delivery, recovery.retireFailure ?? recovery.error);
      return undefined;
    case "stale-withdrawal": {
      const { withdrawals } = options;
      if (
        withdrawals !== undefined &&
        asked !== undefined &&
        stopAnswerOwed(withdrawals.stopAnswerDue(key), asked)
      ) {
        try {
          await refuseStaleWithdrawal(withdrawals, key, delivery);
        } catch (error) {
          return unresolved(options, delivery, error);
        }
      }
      return undefined;
    }
    case "recovered":
    case "unaccepted": {
      const accepted = await answeredTurn(options, client, delivery, key, recovery.answer);
      if (recovery.outcome === "unaccepted") unacceptedPathsTaken.add(key);
      return accepted;
    }
  }
}

/** The turn an accept's or a recovery's 200, which `client` asked for, says to inject. An answer
 *  without the stored body leaves the frame unresolved; one from a server without write receipts
 *  retires the reservation, since no receipt of it can be recovered. One that names a reply on
 *  such an acceptance, of an attempt no Stop withdrew and whose native write the host holds no
 *  evidence of (`decidedByHostRecord`), is decided by Dispatch's thread and the host's record where
 *  the host reads that record (`legacyReplyTurn`), and the host records the attempt handled before
 *  receipts first (`recordBeforeReceipts`): a frame that comes back after the reservation is
 *  retired, in this process or after a restart, finds that record and is decided the same way
 *  (`handledTurn`). */
async function answeredTurn(
  options: UserTurnAcceptOptions,
  client: DispatchClient,
  delivery: DispatchDelivery,
  key: string,
  answer: AcceptedDeliveryAnswer
): Promise<AcceptedUserTurnDelivery | "cannot-tell" | undefined> {
  const accepted = acceptedDelivery(answer, delivery, options.dispatch, options.actorId);
  if (accepted === undefined) {
    options.warn({ delivery, reason: "no-body" });
    throw new UserTurnAcceptanceUnresolvedError(
      delivery,
      new Error("acceptance answered without this message's stored body and mode")
    );
  }
  const { handledSends } = options;
  const legacyReply =
    handledSends !== undefined &&
    decidedByHostRecord(answer, key, options.withdrawals, options.reservations);
  try {
    if (legacyReply) await handledSends.recordBeforeReceipts(key);
    if (answer.write_receipt == null) await options.retireReservation(key);
  } catch (error) {
    return unresolved(options, delivery, error);
  }
  return legacyReply ? legacyReplyTurn(options, handledSends, client, accepted) : accepted;
}

/**
 * A frame's accept or recovery that Dispatch answered with this session's acceptance made without
 * a write receipt, naming a reply (`decidedByHostRecord`), decided as a frame of an attempt a
 * release before write receipts handled is (`handledTurn`), from Dispatch's thread and the host's
 * record of the Send's words (`handledSendOutcome`): the host's record that such a release handled
 * the attempt can be gone, as a new pod's is with the old pod's disk, and the frame then makes a
 * first accept, which Dispatch answers with that acceptance. This session's own moved-Send reply
 * and no row of the words make the person's turn; a row of them makes one that cannot be told; a
 * Send the record can match nothing of keeps its card; a Send the host recorded delivered, and any
 * other answer, settle the attempt, as the accept's answer says (`accepted`). Where the thread or
 * the record cannot be read, the frame stays undecided (`UserTurnUndecidedError`), and each later
 * frame of the attempt, which the host now holds handled before receipts, reads both again.
 */
async function legacyReplyTurn(
  options: UserTurnAcceptOptions,
  recovery: HandledSendRecovery,
  client: DispatchClient,
  accepted: AcceptedUserTurnDelivery
): Promise<AcceptedUserTurnDelivery | "cannot-tell" | undefined> {
  const { delivery, turn } = accepted;
  let outcome: "turn" | "taken" | "cannot-tell" | "settled" | undefined;
  try {
    const thread = await client.getMessageThread(delivery.id, options.actorId);
    outcome = await handledSendOutcome(thread, delivery, options.actorId, turn.body, recovery);
  } catch (error) {
    throw error instanceof UserTurnUndecidedError
      ? error
      : new UserTurnUndecidedError(delivery, error);
  }
  if (outcome === "turn") return { delivery, turn, receipt: "legacy" };
  return outcome === "settled" || outcome === "taken" ? accepted : outcome;
}

/** Keeps the frame's card only after retiring its reservation; a failed retirement leaves the
 *  frame unresolved so recovery cannot later duplicate the card's work. */
async function keptCard(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string,
  error?: unknown
): Promise<undefined> {
  try {
    await options.retireReservation(key);
  } catch (retiring) {
    return unresolved(options, delivery, retiring);
  }
  if (error !== undefined) warnUnaccepted(options, delivery, error);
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
