import { DELIVERY_DUPLICATE_WINDOW_MS, type MessageRead } from "@legion/contracts";
import { outage } from "@legion/contracts/http-status";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import { DispatchNoRouteError, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { attemptKey, type HandledIdentity } from "@legion/envoy-client/host/identity";
import type { NoDisplayOutcome, RecordView } from "@legion/envoy-client/host/records";
import {
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  type UserTurnAcceptOptions,
  type UserTurnRefusal,
} from "./accept-user-turn";

export const OMP_STOP_NOT_KNOWN =
  "Oh My Pi already had this message when it was stopped. Its outcome is not known. Send a new attempt to try again.";

export const CLAUDE_STOP_NOT_KNOWN =
  "Claude Code already had this message when stopped. Its outcome is not known. Send a new attempt to try again.";

export const STOP_NOT_SAVED =
  "This session could not save in time what the Stop did to this message. Its outcome is not known, and the session does not run it by itself. Send a new attempt to run it.";

/** A later attempt of a command whose start is on record never runs, so a command goes as a new message. */
export const STOP_NOT_SAVED_COMMAND =
  "This session could not save in time what the Stop did to this message. Its outcome is not known, and the session does not run it by itself. Send it as a new message to run it.";

/**
 * Every text that a plugin has sent to a person at a Stop. Dispatch keeps the text with the attempt,
 * and a session can come back under a later build, which knows an earlier build's notice only by its
 * words. So a changed wording adds an entry here and replaces none.
 */
export const STOP_NOTICES: readonly string[] = [
  OMP_STOP_NOT_KNOWN,
  CLAUDE_STOP_NOT_KNOWN,
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
];

/** What a host saves of a message whose person was told of a Stop. It neither runs nor shows. */
export type StopOutcome =
  | (Extract<NoDisplayOutcome, { reason: string }> & { readonly kind: "withdrawn" })
  | Extract<NoDisplayOutcome, { kind: "stop-not-known" }>;

/** Dispatch did not say what its person was told, so the message neither runs nor shows until it does. */
export class StopUnreadError extends Error {
  override readonly name = "StopUnreadError";

  constructor(cause: unknown) {
    super(`Dispatch did not say whether a Stop ended this message: ${messageFor(cause)}`, {
      cause,
    });
  }
}

type DispatchSource = UserTurnAcceptOptions["dispatch"];
type Attempt = Pick<DispatchDelivery, "id" | "attempt" | "mode">;

interface ShownAttempt {
  readonly body: string;
  readonly delivery: NonNullable<MessageRead["message"]["deliveries"]>[number];
}

function refusedForGood(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    !(error instanceof DispatchNoRouteError) &&
    error.status !== 401 &&
    !outage(error.status)
  );
}

async function readAttempt(
  dispatch: DispatchSource,
  sessionId: string,
  { id, attempt }: Attempt
): Promise<ShownAttempt | undefined> {
  try {
    const client = await dispatch();
    if (client === undefined) return undefined;
    const thread = await client.getMessageThread(id, sessionId);
    const message = [thread.message, ...(thread.replies ?? [])].find((post) => post.id === id);
    const delivery = message?.deliveries?.find(
      (sent) => sent.attempt === attempt && sent.session_id === sessionId
    );
    return message === undefined || delivery === undefined
      ? undefined
      : { body: message.body, delivery };
  } catch (error) {
    if (refusedForGood(error)) return undefined;
    throw new StopUnreadError(error);
  }
}

const notKnown = (sessionId: string, { id, attempt, mode }: Attempt): StopOutcome => ({
  kind: "stop-not-known",
  shown: false,
  answer: {
    kind: "dispatch-answer",
    resource: "message",
    id,
    attempt,
    mode,
    target: `session:${sessionId}`,
    confirmedAt: Date.now(),
  },
});

function stopOutcome(
  { delivery }: ShownAttempt,
  sessionId: string,
  attempt: Attempt
): StopOutcome | undefined {
  if (delivery.withdrawn_at != null) {
    return {
      kind: "withdrawn",
      shown: false,
      reason: "Dispatch shows that a Stop withdrew the message",
    };
  }
  if (delivery.state !== "failed") return undefined;
  // Dispatch itself fails only an attempt that no session accepted, and of such a one the text tells
  // who failed it.
  return delivery.accepted_at != null || STOP_NOTICES.includes(delivery.error ?? "")
    ? notKnown(sessionId, attempt)
    : undefined;
}

/**
 * What Dispatch shows that this session told the person of one attempt at a Stop, or undefined if it
 * shows nothing of a Stop. A host asks before it goes on with an attempt that its records say was
 * begun here and that has no completion. Rejects with `StopUnreadError` if Dispatch does not answer.
 */
export async function readStopOutcome(
  dispatch: DispatchSource,
  sessionId: string,
  attempt: Attempt
): Promise<StopOutcome | undefined> {
  const shown = await readAttempt(dispatch, sessionId, attempt);
  return shown === undefined ? undefined : stopOutcome(shown, sessionId, attempt);
}

/**
 * The refusals behind which a Stop's notice can stand. Dispatch looks for a later attempt before it
 * looks at the state of this one, so a Retry that the notice asked for hides `ACCEPT_FAILED`.
 */
const MAY_HIDE_A_STOP: Readonly<Record<string, true>> = {
  ACCEPT_ALREADY_ACCEPTED: true,
  ACCEPT_FAILED: true,
  ACCEPT_SUPERSEDED: true,
};

function mayHideAStop(refusal: UserTurnRefusal): boolean {
  return (
    refusal.reason === "failed" &&
    refusal.error instanceof DispatchServiceError &&
    refusal.error.fromDispatch &&
    Object.hasOwn(MAY_HIDE_A_STOP, refusal.error.code)
  );
}

export interface StoppedUserTurn {
  readonly stopped: StopOutcome;
}

/**
 * `acceptUserTurn` for a host that has a Stop. It asks Dispatch for nothing more unless the accept is
 * refused, and rejects with `StopUnreadError` if Dispatch then does not answer.
 */
export async function acceptUnlessStopped(
  options: UserTurnAcceptOptions
): Promise<AcceptedUserTurnDelivery | StoppedUserTurn | undefined> {
  let refused: UserTurnRefusal | undefined;
  const accepted = await acceptUserTurn({
    ...options,
    warn: (refusal) => {
      if (mayHideAStop(refusal)) refused = refusal;
      else options.warn(refusal);
    },
  });
  if (refused === undefined) return accepted;
  const stopped = await readStopOutcome(options.dispatch, options.actorId, refused.delivery);
  if (stopped !== undefined) return { stopped };
  options.warn(refused);
  return undefined;
}

export interface UntoldWithdrawalsHost {
  readonly sessionId: string;
  readonly dispatch: DispatchSource;
  readonly isCommand: (body: string) => boolean;
  /** Resolves once Dispatch has the notice. */
  readonly tell: (delivery: DispatchDelivery, notice: string) => Promise<void>;
  readonly save: (identity: HandledIdentity, outcome: StopOutcome) => Promise<void>;
  readonly failed: (messageId: string, error: unknown) => void;
}

/**
 * The withdrawals in a session's records whose person may have heard nothing, since a process can end
 * between the save and the telling. Make it at the session's start. Each call then settles the ones
 * that are still open, and one that Dispatch or the records did not answer for waits for the next call.
 */
export function untoldWithdrawals(
  view: RecordView,
  now: number,
  host: UntoldWithdrawalsHost
): () => Promise<void> {
  const { sessionId } = host;
  const open = new Set(
    view.completions.flatMap((saved) => {
      const { person } = saved.identity;
      const key = attemptKey(saved.identity);
      return saved.outcome.kind === "withdrawn" &&
        now - saved.recordedAt < DELIVERY_DUPLICATE_WINDOW_MS &&
        person?.resource === "message" &&
        key !== undefined &&
        view.handledByIdentity.get(key) === saved
        ? [{ identity: saved.identity, person }]
        : [];
    })
  );

  const settle = async ({
    identity,
    person,
  }: {
    readonly identity: HandledIdentity;
    readonly person: Attempt;
  }): Promise<void> => {
    const shown = await readAttempt(host.dispatch, sessionId, person);
    if (shown === undefined) return;
    const { body, delivery } = shown;
    let outcome = stopOutcome(shown, sessionId, person);
    if (outcome?.kind === "withdrawn") return;
    if (outcome === undefined) {
      if (delivery.state === "failed" || delivery.reply_id != null) return;
      const { id, attempt, mode } = person;
      await host.tell(
        {
          resource: "message",
          id,
          attempt,
          mode,
          body,
          issueKey: null,
          replyPath: `/api/v1/messages/${encodeURIComponent(id)}/reply`,
          replyFields: {},
        },
        host.isCommand(body) ? STOP_NOT_SAVED_COMMAND : STOP_NOT_SAVED
      );
      outcome = notKnown(sessionId, person);
    }
    await host.save(identity, outcome);
  };

  let running: Promise<void> | undefined;
  return () => {
    running ??= (async () => {
      for (const withdrawal of open) {
        try {
          await settle(withdrawal);
          open.delete(withdrawal);
        } catch (error) {
          if (refusedForGood(error)) open.delete(withdrawal);
          host.failed(withdrawal.person.id, error);
        }
      }
    })().finally(() => {
      running = undefined;
    });
    return running;
  };
}
