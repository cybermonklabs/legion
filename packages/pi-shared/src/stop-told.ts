import {
  DELIVERY_DUPLICATE_WINDOW_MS,
  IDEMPOTENCY_KEY_REUSED,
  USER_TURN_ACCEPT_TIMEOUT_MS,
} from "@legion/contracts";
import { AGENT_STREAM_LIMITS } from "@legion/contracts/agent-stream";
import { lazySchema } from "@legion/contracts/lazy-schema";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  refusedForGood,
} from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "@legion/envoy-client/host/follows";
import {
  type HandledIdentity,
  type PersonIdentity,
  wordsKey,
} from "@legion/envoy-client/host/identity";
import type {
  ConfirmedOutcome,
  DispatchAnswer,
  NoDisplayOutcome,
  RecordView,
} from "@legion/envoy-client/host/records";
import type { StoppedMessage } from "@legion/envoy-client/host/session-mail-host";
import { z } from "zod";
import {
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  isUserTurnCandidate,
  takeRefusal,
  type UserTurnAcceptFrame,
  type UserTurnAcceptOptions,
  type UserTurnRefusal,
} from "./accept-user-turn";
import { handledAttemptKey, isTargetedPost } from "./dispatch-user-turn";

export const OMP_STOP_NOT_KNOWN =
  "Oh My Pi already had this message when it was stopped. Its outcome is not known. Send a new attempt to try again.";

export const CLAUDE_STOP_NOT_KNOWN =
  "Claude Code already had this message when stopped. Its outcome is not known. Send a new attempt to try again.";

export const CODEX_STOP_NOT_KNOWN =
  "Codex already had this message when it was stopped. Its outcome is not known. Send a new attempt to try again.";

export const STOP_NOT_SAVED =
  "This session could not save in time what the Stop did to this message. Its outcome is not known, and the session does not run it by itself. Send a new attempt to run it.";

export const STOP_NOT_SAVED_COMMAND =
  "This session could not save in time what the Stop did to this message. Its outcome is not known, and the session does not run it by itself. Send it as a new message to run it.";

export const STOP_WITHDREW = "A stop withdrew this attempt before it ran.";

export const STOP_NOTICES: readonly string[] = [
  OMP_STOP_NOT_KNOWN,
  CLAUDE_STOP_NOT_KNOWN,
  CODEX_STOP_NOT_KNOWN,
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
];

export type StopOutcome =
  | (Extract<NoDisplayOutcome, { reason: string }> & { readonly kind: "withdrawn" })
  | Extract<NoDisplayOutcome, { kind: "stop-not-known" }>;

export class StopUnreadError extends Error {
  override readonly name = "StopUnreadError";
  readonly refused: boolean;

  constructor(cause: unknown) {
    super(`Dispatch did not say what became of this message: ${messageFor(cause)}`, { cause });
    this.refused = refusedForGood(cause);
  }
}

function causeKind(cause: Error): string {
  return cause instanceof DispatchServiceError ? `${cause.status} ${cause.code}` : cause.name;
}

export function returnsLog(log: (line: string) => void): (sessionId: string, error: Error) => void {
  const logged = new Set<string>();
  return (sessionId, error) => {
    const { cause } = error;
    const [kind, why] =
      cause instanceof Error
        ? [causeKind(cause), `Dispatch did not answer: ${messageFor(cause)}`]
        : [error.name, error.message];
    const key = JSON.stringify([sessionId, kind]);
    if (logged.has(key)) return;
    logged.add(key);
    log(
      `a person's message of session ${sessionId} went back to the listener, since ${why}. ` +
        "Later messages that go back for this cause get no line."
    );
  };
}

type DispatchSource = UserTurnAcceptOptions["dispatch"];
type Attempt = Pick<DispatchDelivery, "resource" | "id" | "attempt" | "mode">;

const READ_TIMEOUT_MS = USER_TURN_ACCEPT_TIMEOUT_MS.message;

const ShownDeliverySchema = /* @__PURE__ */ lazySchema("StopShownDeliverySchema", () =>
  z.object({
    state: z.string(),
    error: z.string().nullish(),
    reply_id: z.string().nullish(),
    accepted_at: z.string().nullish(),
    withdrawn_at: z.string().nullish(),
  })
);

export interface ShownAttempt {
  readonly body: string;
  readonly delivery: z.infer<typeof ShownDeliverySchema>;
  readonly isRetried: boolean;
  readonly accepted: readonly number[];
}

async function readPosts(client: DispatchClient, sessionId: string, { resource, id }: Attempt) {
  if (resource === "message") {
    const { message, replies } = await client.getMessageThread(id, sessionId);
    return [message, ...(replies ?? [])];
  }
  const { comment, replies } = await client.getComment(id, {}, undefined, sessionId);
  return [comment, ...(replies ?? [])];
}

export async function readAttempt(
  dispatch: DispatchSource,
  sessionId: string,
  post: Attempt
): Promise<ShownAttempt | undefined> {
  try {
    const client = await dispatch(READ_TIMEOUT_MS);
    if (client === undefined) return undefined;
    const stored = (await readPosts(client, sessionId, post)).find(({ id }) => id === post.id);
    const sent = stored?.deliveries ?? [];
    const own = sent.filter(({ session_id }) => session_id === sessionId);
    const delivery = own.find(({ attempt }) => attempt === post.attempt);
    if (stored === undefined || delivery === undefined) return undefined;
    return {
      body: stored.body,
      delivery: ShownDeliverySchema.parse(delivery),
      isRetried: sent.some(({ attempt }) => attempt > post.attempt),
      accepted: own.flatMap((each) =>
        ShownDeliverySchema.parse(each).accepted_at == null ? [] : [each.attempt]
      ),
    };
  } catch (error) {
    throw new StopUnreadError(error);
  }
}

export async function attemptShown(
  dispatch: DispatchSource,
  sessionId: string,
  post: Attempt
): Promise<ShownAttempt | undefined> {
  try {
    return await readAttempt(dispatch, sessionId, post);
  } catch (error) {
    if (error instanceof StopUnreadError && error.refused) return undefined;
    throw error;
  }
}

export const WITHDRAWN_AT_DISPATCH: StopOutcome = {
  kind: "withdrawn",
  shown: false,
  reason: "Dispatch shows that a Stop withdrew the message",
  knownToDispatch: true,
};

const notKnown = (sessionId: string, { resource, id, attempt, mode }: Attempt): StopOutcome => ({
  kind: "stop-not-known",
  shown: false,
  answer: {
    kind: "dispatch-answer",
    resource,
    id,
    attempt,
    mode,
    target: `session:${sessionId}`,
    confirmedAt: Date.now(),
  },
});

export function stopOutcome(
  { delivery }: ShownAttempt,
  sessionId: string,
  attempt: Attempt
): StopOutcome | undefined {
  if (delivery.withdrawn_at != null || delivery.error === STOP_WITHDREW) {
    return WITHDRAWN_AT_DISPATCH;
  }
  if (delivery.state !== "failed") return undefined;
  return delivery.accepted_at != null || STOP_NOTICES.includes(delivery.error ?? "")
    ? notKnown(sessionId, attempt)
    : undefined;
}

export async function readStopOutcome(
  dispatch: DispatchSource,
  sessionId: string,
  attempt: Attempt
): Promise<StopOutcome | undefined> {
  const shown = await readAttempt(dispatch, sessionId, attempt);
  return shown === undefined ? undefined : stopOutcome(shown, sessionId, attempt);
}

export async function findAnswer(
  dispatch: DispatchSource,
  sessionId: string,
  delivery: DispatchDelivery,
  answered: () => DispatchAnswer
): Promise<ConfirmedOutcome | undefined> {
  const shown = await attemptShown(dispatch, sessionId, delivery);
  if (shown === undefined) return undefined;
  const stopped = stopOutcome(shown, sessionId, delivery);
  if (stopped !== undefined) return stopped;
  if (shown.delivery.reply_id == null) return undefined;
  return { kind: "answered-command", shown: false, answer: answered() };
}

const MAY_HIDE_A_STOP: Readonly<Record<string, true>> = {
  ACCEPT_ALREADY_ACCEPTED: true,
  ACCEPT_FAILED: true,
  ACCEPT_SUPERSEDED: true,
};

export interface StoppedUserTurn {
  readonly stopped: StopOutcome;
}

interface StopAwareAcceptOptions extends UserTurnAcceptOptions {
  readonly frame: (UserTurnAcceptFrame & Pick<ConsumerFrame, "late">) | undefined;
  readonly stoppedAt: () => number | undefined;
  readonly resumesTake?: () => Promise<boolean>;
}

export function isBeforeStop(madeAt: number | undefined, stoppedAt: number | undefined): boolean {
  if (stoppedAt === undefined) return false;
  return madeAt === undefined || madeAt <= stoppedAt + FOLLOW_CLOCK_ALLOWANCE_MS;
}

function mayHideAStop(refusal: UserTurnRefusal, options: StopAwareAcceptOptions): boolean {
  if (refusal.reason === "handled")
    return isBeforeStop(options.rendered.envelope?.issued_at, options.stoppedAt());
  if (refusal.reason === "already-accepted") return true;
  if (refusal.reason !== "failed") return false;
  const { error } = refusal;
  return refusedForGood(error)
    ? error instanceof DispatchServiceError && Object.hasOwn(MAY_HIDE_A_STOP, error.code)
    : options.frame?.late !== false ||
        isBeforeStop(options.rendered.envelope?.issued_at, options.stoppedAt());
}

function needsClient(dispatch: DispatchSource): DispatchSource {
  return async (timeoutMs) => {
    const client = await dispatch(timeoutMs);
    if (client === undefined) throw new Error("the session no longer has Dispatch settings");
    return client;
  };
}

function takenBefore(delivery: DispatchDelivery, { body }: ShownAttempt): AcceptedUserTurnDelivery {
  const mode = delivery.mode === "aside" ? "aside" : "steer";
  return { delivery, turn: { body, messageId: delivery.id, mode } };
}

export async function acceptUnlessStopped(
  options: StopAwareAcceptOptions
): Promise<AcceptedUserTurnDelivery | StoppedUserTurn | undefined> {
  let refused: UserTurnRefusal | undefined;
  const accepted = await acceptUserTurn({
    ...options,
    warn: (refusal) => {
      if (mayHideAStop(refusal, options)) refused = refusal;
      else options.warn(refusal);
    },
  });
  if (accepted === "withdrawn") return { stopped: WITHDRAWN_AT_DISPATCH };
  if (refused === undefined) return accepted;
  const { delivery } = refused;
  const shown = await readAttempt(needsClient(options.dispatch), options.actorId, delivery);
  const stopped = shown && stopOutcome(shown, options.actorId, delivery);
  if (stopped !== undefined) return { stopped };
  if (shown?.delivery.accepted_at != null && (await options.resumesTake?.()) === true) {
    return takenBefore(delivery, shown);
  }
  options.warn(refused);
  return undefined;
}

function keyGivesNoAnswer(error: unknown): boolean {
  return (
    error instanceof DispatchWriteLandedError ||
    (error instanceof DispatchServiceError &&
      error.fromDispatch &&
      error.code === IDEMPOTENCY_KEY_REUSED)
  );
}

export async function acceptOrResume(
  options: UserTurnAcceptOptions
): Promise<AcceptedUserTurnDelivery | "withdrawn" | undefined> {
  const { actorId, rendered, retained, warn } = options;
  try {
    return await acceptUserTurn(options);
  } catch (error) {
    if (!isUserTurnCandidate(rendered) || !keyGivesNoAnswer(error)) throw error;
    const { delivery } = rendered;
    const shown = await attemptShown(needsClient(options.dispatch), actorId, delivery);
    options.checkRecipient();
    const stopped = shown && stopOutcome(shown, actorId, delivery);
    if (shown?.delivery.accepted_at != null && stopped === undefined) {
      return takenBefore(delivery, shown);
    }
    await retained?.forget(delivery);
    if (stopped?.kind === "withdrawn") {
      warn({ delivery, reason: "withdrawn" });
      return "withdrawn";
    }
    warn(takeRefusal(delivery, error));
    return undefined;
  }
}

export interface UntoldWithdrawalsHost {
  readonly sessionId: string;
  readonly dispatch: DispatchSource;
  readonly isCommand: (body: string) => boolean;
  readonly tell: (delivery: DispatchDelivery, notice: string) => Promise<void>;
  readonly save: (identity: HandledIdentity, outcome: StopOutcome) => Promise<void>;
  readonly failed: (messageId: string, error: unknown) => void;
}

export interface WithdrawnAttempts {
  readonly attempts: readonly DispatchDelivery[];
  readonly names: string[];
}

export function withdrawnNatively(messages: readonly StoppedMessage[]): WithdrawnAttempts {
  const isUnsure = (id: string): boolean =>
    messages.some(({ delivery, end }) => delivery.id === id && end === "not-known");
  const attempts = messages.flatMap(({ delivery, end }) =>
    end === "not-run" && !isUnsure(delivery.id) ? [delivery] : []
  );
  const names = [...new Set(attempts.map(({ id }) => id))];
  return { attempts, names: names.slice(0, AGENT_STREAM_LIMITS.withdrawnMessages) };
}

export async function tellUnmarkedWithdrawn(
  host: Pick<UntoldWithdrawalsHost, "tell" | "failed">,
  withdrawn: readonly DispatchDelivery[],
  named: readonly string[]
): Promise<void> {
  const isMarked = ({ id, attempt }: DispatchDelivery): boolean =>
    named.includes(id) && !withdrawn.some((other) => other.id === id && other.attempt > attempt);
  const unmarked = new Map(
    withdrawn
      .filter((delivery) => !isMarked(delivery))
      .map((delivery) => [handledAttemptKey(delivery.id, delivery.attempt), delivery])
  );
  await Promise.all(
    [...unmarked.values()].map(async (delivery) => {
      try {
        await host.tell(delivery, STOP_WITHDREW);
      } catch (error) {
        host.failed(delivery.id, error);
      }
    })
  );
}

interface UntoldStop {
  readonly key: string;
  readonly identity: HandledIdentity;
  readonly person: PersonIdentity;
  readonly recordedAt: number;
  readonly isWithdrawn: boolean;
}

function savedStops(
  view: RecordView,
  now: number,
  isUntold: (stop: Omit<UntoldStop, "key">) => boolean
): readonly UntoldStop[] {
  return view.completions.flatMap((saved) => {
    const { identity, outcome, recordedAt } = saved;
    const { person } = identity;
    const isWithdrawn = outcome.kind === "withdrawn" && outcome.knownToDispatch !== true;
    if (
      (!isWithdrawn && outcome.kind !== "stop-not-known") ||
      !(now - recordedAt < DELIVERY_DUPLICATE_WINDOW_MS) ||
      !isTargetedPost(person)
    ) {
      return [];
    }
    const stop = { identity, person, recordedAt, isWithdrawn };
    if (!isUntold(stop)) return [];
    const key = wordsKey(identity);
    return key !== undefined && view.completionByAttempt.get(key) === saved
      ? [{ ...stop, key }]
      : [];
  });
}

async function tellStop(
  host: UntoldWithdrawalsHost,
  { identity, person, isWithdrawn }: UntoldStop,
  noticeOf: (body: string, isRetried: boolean) => string
): Promise<void> {
  const { sessionId } = host;
  const shown = await readAttempt(host.dispatch, sessionId, person);
  if (shown === undefined) return;
  const { body, delivery, isRetried } = shown;
  const told = stopOutcome(shown, sessionId, person);
  if (told?.kind === "withdrawn") return;
  if (told === undefined) {
    if (delivery.state === "failed" || delivery.reply_id != null) return;
    const { resource, id, attempt, mode, target } = person;
    const direct = resource === "comment";
    await host.tell(
      {
        resource,
        id,
        attempt,
        mode,
        body,
        issueKey: null,
        ...(direct ? { direct, replyFields: { target } } : { replyFields: {} }),
      },
      noticeOf(body, isRetried)
    );
    if (isRetried) return;
  }
  if (isWithdrawn) await host.save(identity, told ?? notKnown(sessionId, person));
}

export type UntoldWithdrawals = (() => Promise<void>) & { readonly untold: () => boolean };

function tellInTurn(
  host: UntoldWithdrawalsHost,
  saved: readonly UntoldStop[],
  read: () => Promise<readonly UntoldStop[] | undefined>,
  noticeOf: (stop: UntoldStop, body: string, isRetried: boolean) => string
): UntoldWithdrawals {
  const ended = new Set<string>();
  let open = saved;
  let running: Promise<void> | undefined;
  const tellAll = async (): Promise<void> => {
    const found = await read();
    if (found === undefined) return;
    open = found;
    for (const stop of open) {
      if (ended.has(stop.key)) continue;
      try {
        await tellStop(host, stop, (body, isRetried) => noticeOf(stop, body, isRetried));
        ended.add(stop.key);
      } catch (error) {
        if (refusedForGood(error) || (error instanceof StopUnreadError && error.refused)) {
          ended.add(stop.key);
        }
        host.failed(stop.person.id, error);
      }
    }
  };
  const tell = (): Promise<void> => {
    running ??= tellAll().finally(() => {
      running = undefined;
    });
    return running;
  };
  return Object.assign(tell, { untold: () => open.some(({ key }) => !ended.has(key)) });
}

const withdrawalNotice = (host: UntoldWithdrawalsHost, body: string, isRetried: boolean): string =>
  isRetried ? STOP_WITHDREW : host.isCommand(body) ? STOP_NOT_SAVED_COMMAND : STOP_NOT_SAVED;

export function untoldWithdrawals(
  view: RecordView,
  now: number,
  host: UntoldWithdrawalsHost
): UntoldWithdrawals {
  const saved = savedStops(view, now, ({ isWithdrawn }) => isWithdrawn);
  return tellInTurn(
    host,
    saved,
    async () => saved,
    (_stop, body, isRetried) => withdrawalNotice(host, body, isRetried)
  );
}

export interface UntoldStopsHost extends UntoldWithdrawalsHost {
  readonly view: () => Promise<RecordView>;
  readonly now: () => number;
  readonly wasUnnamed: (person: PersonIdentity) => boolean;
  readonly notKnown: string;
}

export function untoldStops(host: UntoldStopsHost): UntoldWithdrawals {
  const openedAt = host.now();
  const isUntold = ({ isWithdrawn, recordedAt, person }: Omit<UntoldStop, "key">): boolean =>
    !isWithdrawn || recordedAt < openedAt || host.wasUnnamed(person);
  const read = async (): Promise<readonly UntoldStop[] | undefined> => {
    const view = await host.view().catch(() => undefined);
    return view === undefined ? undefined : savedStops(view, host.now(), isUntold);
  };
  return tellInTurn(host, [], read, ({ isWithdrawn }, body, isRetried) =>
    isWithdrawn ? withdrawalNotice(host, body, isRetried) : host.notKnown
  );
}
