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

export {
  type HandoffAttempt,
  type HandoffRecordStep,
  type HandoffRecords,
  handoffRecords,
  type SendHandoffRecord,
} from "./handoff-records";

export type UserTurnRefusal =
  | { readonly reason: "handled"; readonly delivery: DispatchDelivery }
  | { readonly reason: "no-body"; readonly delivery: DispatchDelivery }
  | {
      readonly reason: "landed";
      readonly delivery: DispatchDelivery;
      readonly error: DispatchWriteLandedError;
    }
  | { readonly reason: "failed"; readonly delivery: DispatchDelivery; readonly error: unknown };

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

export class UserTurnUndecidedError extends UserTurnAcceptanceUnresolvedError {}
markClass(UserTurnUndecidedError, "legion.pi-shared.UserTurnUndecidedError");

export type AcceptedUserTurnDelivery = {
  readonly delivery: DispatchDelivery;
  readonly turn: AcceptedUserTurn;
} & (
  | { readonly receipt: "legacy" }
  | { readonly receipt: "written" }
  | {
      readonly receipt: "settled";
      readonly confirmWrite: () => Promise<void>;
    }
  | {
      readonly receipt: "unwritten";
      readonly confirmWrite: () => Promise<void>;
      readonly handoffPending?: true;
    }
);

export const STOP_ANSWER_WINDOW_MS =
  AGENT_STREAM_INTERRUPT_ANSWER_MS + AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS;

export type StopAnswerDue =
  | { readonly owed: "at-once" }
  | { readonly owed: "after-window"; readonly recordedAt: number };

export function stopAnswerOwed(due: StopAnswerDue | undefined, at: number): boolean {
  if (due === undefined) return false;
  return due.owed === "at-once" || due.recordedAt + STOP_ANSWER_WINDOW_MS <= at;
}

export interface UserTurnWithdrawals {
  withdrawn(key: string): boolean;
  now(): number;
  stopAnswerDue(key: string): StopAnswerDue | undefined;
  answer(target: DeliveryReplyTarget): Promise<void>;
  answered(key: string): Promise<void>;
}

function isWithdrawn(withdrawals: UserTurnWithdrawals | undefined, key: string): boolean {
  return withdrawals?.withdrawn(key) === true;
}

export interface SavedSendFacts {
  readonly written: boolean;
  readonly confirmed: boolean;
  readonly held: boolean;
}

export type SavedSendOutcome = keyof SavedSendFacts;

export function savedSendOutcome(facts: SavedSendFacts): SavedSendOutcome | undefined {
  if (facts.written) return "written";
  if (facts.confirmed) return "confirmed";
  if (facts.held) return "held";
  return undefined;
}

export type UserTurnAcceptFrame = Pick<
  ConsumerFrame,
  "storedAt" | "storedAtMs" | "delivered" | "receivedAtMonotonicMs" | "claimFirstHandling"
>;

export type LateAcceptReason = "before_receipts" | "behind_bridge_hold";

export interface UserTurnAcceptOptions {
  readonly rendered: RenderInboundResult;
  readonly frame?: UserTurnAcceptFrame | undefined;
  readonly handled: (key: string) => boolean;
  readonly handle: (
    key: string,
    delivery: DispatchDelivery,
    late?: LateAcceptReason
  ) => void | Promise<void>;
  readonly lateAccept?: (key: string) => LateAcceptReason | undefined;
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  readonly actorId: string;
  readonly checkRecipient: () => void;
  readonly warn: (refusal: UserTurnRefusal) => void;
  readonly canRecover: (key: string) => boolean;
  readonly receiptConfirmed?: (key: string) => boolean;
  readonly reservations?: Pick<
    UserTurnReservations,
    "confirmReceipt" | "nativeWritten" | "settleNativeWrite"
  >;
  readonly retireReservation: (key: string) => void | Promise<void>;
  readonly handoffEnds: Promise<unknown>;
  readonly withdrawals?: UserTurnWithdrawals | undefined;
  readonly handledSends?: HandledSendRecovery | undefined;
  readonly recordsHandoff?: () => boolean;
  readonly acceptedPending?: () => void;
  readonly bridgeHeld?: ((from: number, to: number) => boolean) | undefined;
}

export type HandledSendWords = "absent" | "row" | "delivered" | "unread" | "unmatchable";

export interface HandledSendRecovery {
  readonly handledBeforeReceipts: (key: string) => boolean;
  readonly recordBeforeReceipts: (key: string) => Promise<void>;
  readonly words: (body: string, createdAt: number, messageId: string) => Promise<HandledSendWords>;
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

const AcceptedDeliverySchema = z.object({
  message_id: z.string(),
  body: z.string(),
  delivery: z.enum(["aside", "steer"]),
});

function turnFromAccept(accepted: unknown): AcceptedUserTurn | undefined {
  const parsed = AcceptedDeliverySchema.safeParse(accepted);
  if (!parsed.success) return undefined;
  return { body: parsed.data.body, messageId: parsed.data.message_id, mode: parsed.data.delivery };
}

function classifyUserTurnReceipt(
  answer: AcceptedDeliveryAnswer
): AcceptedUserTurnDelivery["receipt"] {
  if (answer.answered === true || answer.reply_id != null || answer.write_receipt === "taken")
    return "settled";
  if (answer.write_receipt == null) return "legacy";
  return answer.write_receipt === "written" ? "written" : "unwritten";
}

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

function isFinalUserTurnRefusal(
  error: unknown,
  operation: "fresh-accept" | "accept" | "recover"
): boolean {
  if (!(error instanceof DispatchServiceError) || !error.fromDispatch) return false;
  if (error.status === 401)
    return (
      operation === "fresh-accept" &&
      (error.code === "UNAUTHORIZED" || error.code === "UNAUTHENTICATED")
    );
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

function isNoAcceptance(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    error.status === 409 &&
    error.code === "RECOVER_NO_ACCEPTANCE"
  );
}

function isStaleRefusal(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    error.status === 409 &&
    error.code === "ACCEPT_STALE"
  );
}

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

const attemptQueues = new Map<string, (() => void)[]>();

const frameHandoffs = new Map<string, symbol>();

interface AttemptAction<T> {
  readonly queued: boolean;
  readonly done: Promise<T>;
}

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

export function actOnAttempt<T>(key: string, act: () => T | Promise<T>): Promise<T> {
  return queueOnAttempt(key, act).done;
}

async function holdAttempt<T>(key: string, act: () => T | Promise<T>): Promise<T> {
  try {
    return await act();
  } finally {
    const next = attemptQueues.get(key)?.shift();
    if (next !== undefined) next();
    else attemptQueues.delete(key);
  }
}

function claimFrameHandoff(key: string, ends: Promise<unknown>): void {
  const token = Symbol(key);
  frameHandoffs.set(key, token);
  const end = (): void => {
    if (frameHandoffs.get(key) === token) frameHandoffs.delete(key);
  };
  void ends.then(end, end);
}

export function frameOwnsHandoff(key: string): boolean {
  return frameHandoffs.has(key);
}

const unacceptedPathsTaken = new Set<string>();

const queuedRecoveries = new Set<string>();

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

export interface UserTurnReservations {
  receiptAttempts(): readonly string[];
  retireReservation(key: string): void | Promise<void>;
  lateAccept?(key: string): LateAcceptReason | undefined;
  confirmReceipt(key: string): Promise<void>;
  nativeWritten(key: string): boolean;
  settleNativeWrite(key: string, confirm: () => Promise<void>): Promise<void>;
}

export async function settleReservation(
  state: Pick<UserTurnReservations, "confirmReceipt" | "nativeWritten" | "settleNativeWrite">,
  key: string,
  accepted: Extract<AcceptedUserTurnDelivery, { receipt: "settled" | "written" }>
): Promise<void> {
  if (accepted.receipt === "settled" && state.nativeWritten(key))
    await state.settleNativeWrite(key, accepted.confirmWrite);
  else await state.confirmReceipt(key);
}

type AttemptRecovery =
  | { readonly outcome: "recovered"; readonly answer: AcceptedDeliveryAnswer }
  | { readonly outcome: "unaccepted"; readonly answer: AcceptedDeliveryAnswer }
  | { readonly outcome: "retired"; readonly error: unknown; readonly retireFailure?: unknown }
  | { readonly outcome: "stale-withdrawal" };

async function recoverAttempt(
  reservations: Pick<UserTurnReservations, "retireReservation" | "lateAccept">,
  request: {
    readonly client: DispatchClient;
    readonly key: string;
    readonly messageId: string;
    readonly attempt: number;
    readonly actorId: string;
    readonly beforeFirstSend?: () => void;
    readonly withdrawn: () => boolean;
    readonly recordsHandoff?: (() => boolean) | undefined;
    readonly acceptedPending?: (() => void) | undefined;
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
    if (answer.handoff === "pending") request.acceptedPending?.();
    return { outcome: "unaccepted", answer };
  } catch (error) {
    if (writeOutcomeUnknown(error) || !isFinalUserTurnRefusal(error, "accept")) throw error;
    unacceptedPathsTaken.add(key);
    if (isStaleRefusal(error) && request.withdrawn()) return { outcome: "stale-withdrawal" };
    return retiredAfter(reservations, key, error);
  }
}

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

export interface QueuedRecovery {
  readonly key: string;
  readonly ended: Promise<void>;
}

export async function recoverOnAttempt(
  key: string,
  step: () => Promise<void>,
  queued: ((step: QueuedRecovery) => void) | undefined,
  ordered = false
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
  if (ordered) await action.done;
}

export async function recoverReservations(options: {
  readonly state: UserTurnReservations;
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  readonly actorId: string;
  readonly recovery:
    | { readonly kind: "native-only" }
    | {
        readonly kind: "handoff";
        readonly ordered?: boolean;
        readonly handoff: (
          accepted: Extract<AcceptedUserTurnDelivery, { receipt: "unwritten" }>
        ) => Promise<void>;
      };
  readonly withdrawals?: UserTurnWithdrawals;
  readonly recordsHandoff?: () => boolean;
  readonly acceptedPending?: () => void;
  readonly commandRunning: (key: string) => boolean;
  readonly hostHolds?: (key: string) => boolean;
  readonly recordBeforeReceipts?: HandledSendRecovery["recordBeforeReceipts"];
  readonly warn: (messageId: string, error: unknown) => void;
  readonly queued?: (step: QueuedRecovery) => void;
}): Promise<void> {
  for (const key of options.state.receiptAttempts()) {
    const parsed = parseAttemptKey(key);
    if (parsed === undefined) continue;
    const { messageId, attempt } = parsed;
    await recoverOnAttempt(
      key,
      () => recoveryStep(options, key, messageId, attempt),
      options.queued,
      options.recovery.kind === "handoff" && options.recovery.ordered
    );
  }
}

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

async function refuseStaleWithdrawal(
  withdrawals: UserTurnWithdrawals,
  key: string,
  target: DeliveryReplyTarget
): Promise<void> {
  await withdrawals.answer(target);
  await withdrawals.answered(key);
}

async function recoveryStep(
  options: Parameters<typeof recoverReservations>[0],
  key: string,
  messageId: string,
  attempt: number
): Promise<void> {
  const { state, actorId, dispatch, withdrawals } = options;
  const withdrawn = (): boolean => isWithdrawn(withdrawals, key);
  if (
    (frameHandoffs.has(key) && !withdrawn()) ||
    options.commandRunning(key) ||
    options.hostHolds?.(key) === true ||
    !state.receiptAttempts().includes(key)
  )
    return;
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
      acceptedPending: options.acceptedPending,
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

async function frameAccept(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  key: string
): Promise<
  AcceptedUserTurnDelivery | "taken" | "withdrawn" | "cannot-tell" | "settled" | undefined
> {
  const { withdrawals } = options;
  const withdrawn = (): boolean => isWithdrawn(withdrawals, key);
  if (options.receiptConfirmed?.(key)) return "taken";
  const alreadyHandled = options.handled(key);
  const asked = withdrawals?.now();
  let accepted: AcceptedUserTurnDelivery | undefined;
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

function waitedBehindBridge(options: UserTurnAcceptOptions, now: number): boolean {
  const { frame, bridgeHeld } = options;
  if (frame === undefined || bridgeHeld === undefined) return false;
  const received = now - (performance.now() - frame.receivedAtMonotonicMs);
  if (frame.delivered === 1 && bridgeHeld(frame.storedAtMs, received)) return true;
  return received - frame.storedAtMs <= DELIVERY_ACCEPT_WINDOW_MS && bridgeHeld(received, now);
}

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
  const firstHandling = frame?.claimFirstHandling?.();
  try {
    answer = await client.acceptMessageDelivery(
      delivery.id,
      delivery.attempt,
      {
        actor: { id: options.actorId, kind: "session" },
        ...(firstHandling === undefined ? {} : { firstHandling }),
      },
      {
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
    if (
      !writeOutcomeUnknown(error) &&
      (recipientMoved || isFinalUserTurnRefusal(error, "fresh-accept"))
    ) {
      const kept = await keptCard(options, delivery, key, error);
      return handledBefore !== undefined && refusalSettles(error, "accept") ? "settled" : kept;
    }
    return unresolved(options, delivery, error);
  }
  if (answer.handoff === "pending") options.acceptedPending?.();
  return answeredTurn(options, client, delivery, key, answer);
}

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

function ensureRecipient(options: UserTurnAcceptOptions, delivery: DispatchDelivery): void {
  try {
    options.checkRecipient();
  } catch (error) {
    warnUnaccepted(options, delivery, error);
    throw error;
  }
}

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

export function handledAttemptOutcome(
  thread: MessageRead,
  delivery: Pick<DispatchDelivery, "id" | "attempt">,
  actorId: string
): "turn" | "cannot-tell" | undefined {
  const record = attemptRecord(thread, delivery, actorId);
  if (typeof record === "object") return "turn";
  return record === "cannot-tell" ? record : undefined;
}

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

function wordsUnread(delivery: DispatchDelivery): UserTurnUndecidedError {
  return new UserTurnUndecidedError(
    delivery,
    new Error("this session's record of the Send's words cannot be read")
  );
}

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
      acceptedPending: options.acceptedPending,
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

function unresolved(
  options: UserTurnAcceptOptions,
  delivery: DispatchDelivery,
  error: unknown
): never {
  warnUnaccepted(options, delivery, error);
  throw new UserTurnAcceptanceUnresolvedError(delivery, error);
}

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
