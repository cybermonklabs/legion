import { setTimeout as delay } from "node:timers/promises";
import type { LegionOwed } from "@legion/contracts/legion-api";
import type { EnabledEnvoySettings } from "@legion/envoy-client/envoy-settings";
import { messageFor } from "@legion/envoy-client/errors";
import { createEnvoyClient, EnvoyApiError, type EnvoyFetch } from "@legion/envoy-client/transport";
import {
  type OwedInput,
  retryWhileDaemonRestarts,
  routeNotServed,
  withinBudget,
} from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import {
  type EnvoyPublish,
  finalRefusal,
  OWED_READ_BOUND_MS,
  readOwedWithin,
} from "@legion/pi-shared/phase-reminder";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import type {
  StallCall,
  StallEvidence,
  StallStop,
  StallTold,
  StallWatchdogLog,
  StallWatchdogTeller,
} from "@legion/pi-shared/stall-watchdog";
import type { LegionSessionKind } from "./classify";
import {
  STALL_WATCH_ENTRY,
  type StallNotice,
  type StallNoticeInput,
  type StallStoppedReport,
  type StallWatchRecord,
  stallEvidenceRecord,
  stallNoticeMessage,
  stallNoticeTopic,
} from "./stall-evidence";

/**
 * The notice delivery of the stall watch: the detector's teller (`createStallTeller`), which writes
 * each stuck call's evidence to the session's transcript and sends its owner one notice, and sends
 * that notice again while a publish no rule decides fails. What the evidence and the notice say,
 * and who is told, is `./stall-evidence.ts`'s: this module is the half that talks to the listener
 * and the daemon and keeps the re-sends' state.
 */

/** The teller's log: the detector's two levels, and `info` for the news that needs no one to act:
 * a notice that told its owner only on a re-send after a failure that was not a refusal for this
 * session's send rate, and a notice not sent again because what it says is no longer true. A
 * notice told only on a re-send after a refusal for the send rate is a `warn`, as the refusals
 * before it are. */
export interface StallTellerLog extends StallWatchdogLog {
  readonly info: (message: string, context?: Record<string, unknown>) => void;
}

/** Minimal Envoy settings shape needed by the production notice and stall publisher factories. */
export type StallPublisherEnvoy =
  | { readonly enabled: false }
  | (Pick<EnabledEnvoySettings, "enabled" | "url"> &
      Partial<Pick<EnabledEnvoySettings, "credential">>);

/**
 * Production factory for a stall notice's one-attempt (`retry: false`) Envoy publisher.
 * Calls `beforeSend` immediately before HTTP, after any asynchronous credential acquisition,
 * so a stale or expired notice never leaves after a credential wait.
 */
export function createStallPublisher(deps: {
  readonly loadSettings: () => Promise<StallPublisherEnvoy>;
  readonly fetch?: EnvoyFetch;
}): (beforeSend: () => void) => Promise<EnvoyPublish | undefined> {
  const fetchImpl = deps.fetch ?? fetch;
  return async (beforeSend: () => void): Promise<EnvoyPublish | undefined> => {
    const envoy = await deps.loadSettings();
    if (!envoy.enabled) return undefined;
    return createEnvoyClient({
      baseUrl: envoy.url,
      credential: envoy.credential,
      retry: false,
      fetch: (input, init) => {
        beforeSend();
        return fetchImpl(input, init);
      },
    }).publish;
  };
}

/**
 * Production factory for the Oh My Pi phase reminder's lazily cached Envoy publisher.
 * Caches the resolved publisher promise; a failed settings read is dropped for the next attempt.
 */
export function createNoticePublisher(deps: {
  readonly loadSettings: () => Promise<StallPublisherEnvoy>;
  readonly fetch?: EnvoyFetch;
}): () => Promise<EnvoyPublish | undefined> {
  const fetchImpl = deps.fetch ?? fetch;
  let cached: Promise<EnvoyPublish | undefined> | undefined;
  return () => {
    cached ??= deps
      .loadSettings()
      .then((envoy) =>
        envoy.enabled
          ? createEnvoyClient({
              baseUrl: envoy.url,
              credential: envoy.credential,
              fetch: fetchImpl,
            }).publish
          : undefined
      )
      .catch((error: unknown) => {
        cached = undefined;
        throw error;
      });
    return cached;
  };
}

/** The wait before a notice whose publish failed is first sent again, and the longest any wait
 * grows to: each failed attempt doubles the wait before the next, so a listener back within a
 * second is asked again a second later, and one that stays down is asked once a minute until
 * `RESEND_CAP_MS` ends the re-sends. A refusal for this session's send rate waits the seconds it
 * names instead (`rateLimitedWaitMs`), and any HTTP 429 waits no less than its `Retry-After`. */
const RESEND_FIRST_WAIT_MS = 1_000;
const RESEND_LONGEST_WAIT_MS = 60_000;

/** The wait after failed attempt `attempt` (1 is the first publish) before the next one. */
function resendWaitMs(attempt: number): number {
  return Math.min(RESEND_FIRST_WAIT_MS * 2 ** (attempt - 1), RESEND_LONGEST_WAIT_MS);
}

/**
 * The longest a notice is sent again for, counted from its first attempt: two of the ladder's step
 * gaps at their default (`DEFAULT_STALL_LIMITS.stepMs`), 4 minutes, which is how long the ladder
 * takes from the overdue notice to its last step. By then the ladder has decided the call: it
 * returned, which ends the overdue notice's re-sends at once (`createStallTeller`); it ended this
 * process, which ends them with it; or it stopped short, and the stop's own notice supersedes the
 * overdue one. An overdue notice still not stored by then would reach its owner behind the news
 * that overtook it. A stop's notice is bounded by this alone: what it says, that the ladder
 * stopped short for this call, stays true once the call ends — which the ladder's own abort
 * usually brings about — so its call ending does not end its re-sends, and this bound does. Both
 * end long before a notice is stale for whoever reads it: the listener itself holds a role
 * message for its next live holder for an hour, and a listener that stays down is asked at most
 * nine times in these four minutes (the waits of `resendWaitMs`). It is the default's number
 * rather than this worker's own `LEGION_STALL_STEP_MS`, which a test sets to 0, and a bound of 0
 * would leave no re-send at all.
 */
const RESEND_CAP_MS = 2 * DEFAULT_STALL_LIMITS.stepMs;

/** The re-send's wait in production: a timer that holds no process open (`ref: false`). The
 * re-sends go on for `RESEND_CAP_MS` at most, and a process with nothing else left to do is
 * ending, which takes this process's copy of the notice with it whatever it waited for. */
function unheldSleep(ms: number): Promise<void> {
  return delay(ms, undefined, { ref: false });
}

/** The two reasons an overdue notice still being sent again stops saying what is true, each logged
 * once at `info` as the reason it is not sent again. A stop's notice has neither. */
const CALL_ENDED = "legion: the stall notice is not sent again, because its tool call has ended";
const STOP_SUPERSEDES =
  "legion: the stall notice is not sent again, because the ladder's stop notice supersedes it";

/**
 * The wait a refusal for this session's send rate asks for, or undefined for any other failure.
 * That refusal is the 429 `sender_rate_limited` (`refuseSenderRateLimited` in
 * `packages/envoy/cmd/listener/request_record.go`): this session sent past its send limit, the
 * listener stored nothing, and its body's `retry_after_seconds` names when it takes the next
 * message; a longer HTTP `Retry-After` wins. The listener's other 429, for too many access tokens
 * checked from one address (`refuseBrokerToken` in `packages/envoy/cmd/listener/apiauth.go`),
 * carries no such reason and is sent again after its backoff or its header, whichever is longer.
 * A body-read failure decides neither the refusal's reason nor its body wait.
 */
function rateLimitedWaitMs(error: unknown, now: number): number | undefined {
  if (!(error instanceof EnvoyApiError) || error.bodyReadFailed) return undefined;
  if (error.details.status !== 429 || error.reason !== "sender_rate_limited") return undefined;
  if (error.retryAfterSeconds === undefined) return undefined;
  return error.retryAfterMs(now);
}

/** An attempt that failed for a reason no rule decides, with its error: the listener's refusal
 * for this session's send rate, with the wait it named, or any other (optionally floored by an
 * HTTP 429 `Retry-After` header). */
type NoticeFailure =
  | { readonly kind: "rate-limited"; readonly waitMs: number; readonly error: string }
  | { readonly kind: "failed"; readonly minWaitMs?: number; readonly error: string };

/** What one attempt of a notice came to: the listener `stored` it; it left the owner `untold` by
 * an answer no re-send changes — the listener kept it for the owner's role, or refused it for good
 * (`finalRefusal`); or the attempt failed for a reason no rule decides. */
type NoticeAttempt = { readonly kind: "stored" } | { readonly kind: "untold" } | NoticeFailure;

/** One publish of a notice: the same topic, message, payload and idempotency key every attempt,
 * answered as `EnvoyPublish` answers it. */
type NoticeSend = () => ReturnType<EnvoyPublish>;

/** A request the notice's guard stopped before HTTP began. The client replaces fetch errors, so
 * the attempt reads this notice's record rather than identifying the error it catches. */
interface NoticeStop {
  readonly reason: "cap" | "obsolete" | "claim-gone";
  readonly level: "info" | "warn";
  readonly message: string;
  readonly context: Record<string, unknown>;
}

/** The stop rules in precedence order. The caller supplies current facts, and may supply the
 * wait still to come when checking whether the next attempt would start past the cap. */
function noticeStop(
  key: string,
  sentForMs: number,
  againInMs = 0,
  stale?: string,
  claimGone?: string
): NoticeStop | undefined {
  if (sentForMs + againInMs > RESEND_CAP_MS) {
    return {
      reason: "cap",
      level: "warn",
      message: "legion: the stall notice is not sent again, because its re-sends reached their cap",
      context: { key, sentForMs, capMs: RESEND_CAP_MS },
    };
  }
  if (stale !== undefined) {
    return {
      reason: "obsolete",
      level: "info",
      message: stale,
      context: { key },
    };
  }
  if (claimGone !== undefined) {
    return {
      reason: "claim-gone",
      level: "warn",
      message: claimGone,
      context: { key },
    };
  }
  return undefined;
}

/** What the first attempt of a notice achieved. */
interface NoticeSent {
  readonly ownerTold: boolean;
  /**
   * Set when the first attempt failed for a reason no rule decides: starts the detached re-sends,
   * which run `onTold` when a re-send tells the owner. The caller starts them once it has recorded
   * the first answer, so a re-send that tells the owner finds that record to correct.
   */
  readonly resend: ((onTold?: () => void) => void) | undefined;
}

const NOTICE_UNTOLD: NoticeSent = { ownerTold: false, resend: undefined };

/** Who a notice goes to, with the claim it was built from: a topic, or the daemon's route, is
 * built only from a claim. */
type NoticeTarget =
  | Extract<StallNotice, { kind: "none" }>
  | (Extract<StallNotice, { kind: "topic" | "daemon" }> & { readonly claim: ClaimCapability });

/** Whether two reads of the session's claim name the same claim, as a notice reads it: its
 *  session, tree, issue and role. */
function sameClaim(one: ClaimCapability, other: ClaimCapability): boolean {
  return (
    one.sessionID === other.sessionID &&
    one.tree === other.tree &&
    one.issue === other.issue &&
    one.role === other.role
  );
}

export interface StallTellerDeps {
  readonly now: () => number;
  /** This session's Legion identity (`classifySession`), which decides who is told. */
  readonly session: () => LegionSessionKind;
  /** This session's claim, or undefined before it has registered one. */
  readonly claim: () => ClaimCapability | undefined;
  /** `LEGION_PROJECT`. */
  readonly project: string | undefined;
  /** What this session's claim owes now (`LegionDaemonClient.owed`), asked for the one thing the
   * notice needs of it, the architect the daemon names as the claim's owner. `signal` is aborted
   * once the read's bound passes without an answer, and the request is to abort with it. */
  readonly readOwed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  /** One notice's Envoy client, or undefined when Envoy is off. The caller builds a fresh client
   * with retry:false whose fetch calls beforeSend after its credential wait, just before HTTP. */
  readonly publisher: (beforeSend: () => void) => Promise<EnvoyPublish | undefined>;
  /** Reports a root architect's stopped ladder on the daemon's typed `stall/stopped` route, as
   * `claim`'s architect (`LegionDaemonClient.stallStopped` with a grant of the claim). Each call is
   * one whole attempt, its grant included, since the daemon keeps its grants in memory alone. */
  readonly reportStopped: (claim: ClaimCapability, report: StallStoppedReport) => Promise<void>;
  /** Writes one record to the session's transcript (`pi.appendEntry`). */
  readonly appendEntry: (customType: string, data: unknown) => void;
  /** The calls the detector holds open now (`StallWatchdog.openCalls`), read before each re-send
   * of an overdue notice: a call the detector has closed — it returned, or its turn or its session
   * ended — is no longer stuck, so its overdue notice is not sent again. A stop's notice does not
   * read it (`RESEND_CAP_MS`). */
  readonly openCalls: () => readonly StallCall[];
  readonly log: StallTellerLog;
  /** The bound on the owed read and on the ladder's wait for the stopped report;
   * `OWED_READ_BOUND_MS` when it is left out. */
  readonly owedBoundMs?: number;
  /** Waits `ms` before a notice whose publish failed is sent again, and before a stopped report the
   * daemon could not be reached for is sent again; `unheldSleep` and the daemon client's own wait
   * when it is left out. A test hands a wait it ends itself, or one that ends at once, so it runs
   * every re-send without a clock. */
  readonly sleep?: (ms: number) => Promise<void>;
}

/**
 * The detector's teller: the evidence into the session's transcript, and one notice to the owner
 * per stuck call.
 *
 * **One message per stuck call.** The detector tells a call's owner once, before the first step,
 * and a sweep that finds the same call still open carries it a step further without telling
 * anyone again; this teller holds that answer by call id as well, so a second telling of the same
 * call publishes nothing whatever reaches it, and starts no second run of the re-sends below.
 *
 * **A publish no rule decides is sent again while the notice is still true.** A 5xx, a timeout, a
 * connection that failed, any 429, or a 401 `BROKER_TOKEN_NOT_ACTIVE` whose recognized presentation
 * was invalidated or already superseded (`finalRefusal` names what is decided) leaves the owner
 * untold. The next request uses the current token and trades only when it must.
 * Nothing that reads this teller's answer will send the notice later: the ladder
 * goes on whatever it is told. So the teller sends the same notice again — the same topic, message,
 * payload and idempotency key — until an attempt is stored or kept or the listener refuses it for
 * good. The wait before each re-send is the longer of the failure's own wait and the listener's
 * where it names one: a 429 `sender_rate_limited` says that this session sent past its send limit,
 * that nothing was stored, and the whole seconds until it takes the next message, and any 429's
 * `Retry-After` header names its wait, even where the body did not arrive (`rateLimitedWaitMs`).
 * After any other failure it waits a second, then twice the last wait, up to a minute
 * (`resendWaitMs`), and a 429 waits no less than its header. Each failed attempt leaves one
 * warning that names the wait before the next. The one key keeps that one message however many
 * attempts reach the listener. The re-sends run detached: the detector awaits the teller before
 * the step that frees the worker, and runs every overdue call in turn, so a re-send's wait here
 * would hold that step, and every other stuck call's, for as long as it ran. The one wait that does
 * hold the step is the owed read a phase worker's notice names its owner from (`owningArchitect`),
 * made before the first attempt and bounded at `OWED_READ_BOUND_MS`. The ladder's answer is the
 * first attempt's, `ownerTold` false. A re-send that tells the owner logs that it did — a warning
 * after a refusal for the send rate, as the refusals were, and `info` after any other failure — and
 * corrects the teller's record of the call, so a later telling of it answers `ownerTold` true: the
 * re-sends start only once that first answer is recorded. They live in this process, so the
 * ladder's last step, which ends the process, ends them too.
 *
 * **A notice that is no longer true is not sent again, and none is sent again for ever.** Before
 * each re-send of an overdue notice the teller reads the detector's open calls (`openCalls`): a
 * call that returned, or whose turn or session ended, is no longer stuck, so its overdue notice is
 * not sent again. Nor is it once the ladder has stopped short for its call: the stop's notice is
 * the newer news about it. Either is logged once, at `info`, with the notice's key. Nor is any
 * notice sent again once the session's claim it was built from has ended or changed: each re-send
 * reads the claim as the first attempt does (`sameClaim`), and the end is logged once with the
 * first attempt's warning, so no owner is told about a claim that no longer stands. No attempt of
 * any notice starts past `RESEND_CAP_MS` from the first: the failure that would have waited past
 * it is the last, and so is a wait that ended past it, which a paused process or a clock that
 * moved can make; either is logged with one warning that names the notice and its attempts.
 * Each notice has its own one-attempt client and request guard: after the credential wait, just
 * before HTTP starts, the guard checks the cap, currentness and claim again. These bounds hold
 * whatever the failures before them were.
 *
 * **What a rule decides is not sent again.** A publish the listener refuses (a 4xx, but for 408,
 * any 429 and a broker-invalidated 401), a publish it keeps for the owner's role while no live
 * session holds it — kept, so not lost — a session with Envoy off or with nobody to tell, and a
 * notice whose claim ended or changed while the publisher was built or before a re-send, each
 * leave a line in the log and `ownerTold` false: the ladder goes on, because an owner that cannot
 * be reached is no reason to leave a worker stuck.
 *
 * **The ladder stopping short is a second thing, and it is told too.** `tellStopped` is the exit
 * cap, an unreadable counter file and unwritten evidence — the cases where the worker will not
 * take the step that would free it — so the owner hears about each of them once, and the "one
 * message per stuck call" rule above is about the overdue notice that opens the ladder. A stop's
 * Envoy notice is sent again as the overdue one is but for how its re-sends end: it says that the
 * ladder stopped short for the call, which stays true once the call ends, so only an answer or
 * `RESEND_CAP_MS` ends them. A stop already told starts no second run of its re-sends. A root
 * architect's stop goes to the daemon's typed route instead (`reportStopped`), and counts as told
 * only once the daemon took its report.
 */
export function createStallTeller(deps: StallTellerDeps): StallWatchdogTeller {
  const sleep = deps.sleep ?? unheldSleep;
  /** What each call's telling achieved: the first attempt's answer, which the ladder gets, until a
   * re-send tells the owner. A second telling of the same call repeats nothing and starts no second
   * run of re-sends. */
  const told = new Map<string, StallTold>();
  /** The stops told, or being told: each call the ladder stopped short for, with the kinds of stop
   * told for it. A call here has its overdue notice superseded by the stop's. A root architect's
   * stop leaves it again when the daemon did not take its report, so a later telling of the same
   * stop reports it again. */
  const stopsTold = new Map<string, Set<StallStop["kind"]>>();

  const write = (record: StallWatchRecord): boolean => {
    try {
      deps.appendEntry(STALL_WATCH_ENTRY, record);
      return true;
    } catch (error) {
      deps.log.warn("legion: the stall watch could not write its record to the transcript", {
        toolCallId: record.toolCallId,
        kind: record.kind,
        error: messageFor(error),
      });
      return false;
    }
  };

  /**
   * The architect the daemon names as the owner of this session's claim, asked of the owed route
   * with the claim's own credential, as the phase reminder asks it, and bounded: the watchdog fires
   * mid-turn, with no answer of the reminder's in hand. Everything fails open to the tree's
   * architect and is logged at debug: an unreachable daemon is exactly when a stuck worker must
   * still be reported.
   */
  const owningArchitect = async (claim: ClaimCapability): Promise<string | undefined> => {
    try {
      const answer = await readOwedWithin(
        deps.readOwed,
        claim,
        deps.owedBoundMs ?? OWED_READ_BOUND_MS
      );
      return answer.architect;
    } catch (error) {
      deps.log.debug("legion: the daemon did not name the architect that owns this claim", {
        issue: claim.issue,
        error: messageFor(error),
      });
      return undefined;
    }
  };

  /** One attempt of a notice, and what it came to. A kept notice and a
   * refusal for good are logged here; a failure no rule decides, and an attempt that told the owner
   * only on a re-send, are the re-sends' to log. */
  const attemptNotice = async (
    send: NoticeSend,
    attempt: number,
    where: Record<string, unknown>,
    stopped: () => NoticeStop | undefined,
    previousError?: string
  ): Promise<NoticeAttempt> => {
    try {
      const answer = await send();
      // Another sender's message already holds the notice's key, so the listener stored nothing
      // and told no owner: the notice was not delivered, which is a refusal.
      if ("keyTaken" in answer) {
        deps.log.warn("legion: the owner was not told about this session's stuck tool call", {
          ...where,
          attempt,
          error: `another sender's message (${answer.keyTaken.eventId}) already holds the notice's idempotency key`,
        });
        return { kind: "untold" };
      }
      // A kept answer (202, `PublishResult.kept`) means that no live session holds the owner's
      // role: the listener kept the notice on the role's kept lane for the next session that holds
      // it live within the hour. That has told no owner yet, so the worker records no owner as
      // told; and the notice is not lost, so it is not sent again. The phase reminder's notice
      // reads a kept answer as no owner told the same way.
      if (answer.kept === true) {
        deps.log.warn("legion: the listener kept the stall notice; no owner has taken it", {
          ...where,
          attempt,
        });
        return { kind: "untold" };
      }
      return { kind: "stored" };
    } catch (error) {
      const stop = stopped();
      if (stop !== undefined) {
        deps.log[stop.level](stop.message, {
          ...where,
          ...stop.context,
          attempts: attempt - 1,
          ...(previousError === undefined ? {} : { error: previousError }),
        });
        return { kind: "untold" };
      }
      const senderRateWaitMs = rateLimitedWaitMs(error, deps.now());
      if (senderRateWaitMs !== undefined) {
        return { kind: "rate-limited", waitMs: senderRateWaitMs, error: messageFor(error) };
      }
      if (finalRefusal(error) !== undefined) {
        deps.log.warn("legion: the owner was not told about this session's stuck tool call", {
          ...where,
          attempt,
          error: messageFor(error),
        });
        return { kind: "untold" };
      }
      const minWaitMs =
        error instanceof EnvoyApiError && error.details.status === 429
          ? error.retryAfterMs(deps.now())
          : 0;
      return {
        kind: "failed",
        ...(minWaitMs > 0 ? { minWaitMs } : {}),
        error: messageFor(error),
      };
    }
  };

  /**
   * The re-sends of a notice whose first attempt, at `since`, failed for a reason no rule decides.
   * Each waits — the seconds the last failure named where it was a refusal for this session's send
   * rate, the wait `resendWaitMs` names otherwise — and sends the notice again, until one attempt
   * is stored or kept or refused for good; the notice says what is no longer true; the claim
   * the notice was built from ended or changed; or the next attempt would start past
   * `RESEND_CAP_MS` from the first (`noticeStop`), judged both when the wait is set and again
   * when it ends, since a wait can end later than it was set for (a process paused,
   * a clock that moved). Each failed attempt leaves one line, saying which of the two comes next:
   * another attempt, or none. A re-send that tells the owner runs `onTold` and says so.
   */
  const resendNotice = async (
    send: NoticeSend,
    where: Record<string, unknown>,
    notice: {
      readonly stop: (againInMs?: number) => NoticeStop | undefined;
      readonly stopped: () => NoticeStop | undefined;
    },
    first: NoticeFailure,
    onTold: (() => void) | undefined
  ): Promise<void> => {
    let failure = first;
    const endIfStopped = (attempts: number, againInMs?: number): boolean => {
      const stop = notice.stop(againInMs);
      if (stop === undefined) return false;
      deps.log[stop.level](stop.message, {
        ...where,
        ...stop.context,
        attempts,
        ...(stop.reason === "cap" ? { error: failure.error } : {}),
      });
      return true;
    };
    for (let failed = 1; ; failed += 1) {
      const againInMs =
        failure.kind === "rate-limited"
          ? failure.waitMs
          : Math.max(resendWaitMs(failed), failure.minWaitMs ?? 0);
      if (endIfStopped(failed, againInMs)) return;
      if (failure.kind === "rate-limited") {
        deps.log.warn(
          "legion: the listener refused the stall notice for this session's send rate; it is sent again after the wait the listener named",
          {
            ...where,
            sends: failed,
            retryAfterSeconds: Math.ceil(failure.waitMs / 1_000),
            error: failure.error,
          }
        );
      } else {
        deps.log.warn("legion: the stall notice was not stored, so it is sent again", {
          ...where,
          attempt: failed,
          againInMs,
          error: failure.error,
        });
      }
      await sleep(againInMs);
      if (endIfStopped(failed)) return;
      const next = await attemptNotice(send, failed + 1, where, notice.stopped, failure.error);
      if (next.kind === "stored") {
        onTold?.();
        if (failure.kind === "rate-limited") {
          deps.log.warn("legion: the stall notice was sent again and its owner was told", {
            ...where,
            sends: failed + 1,
          });
        } else {
          deps.log.info("legion: the owner was told late about this session's stuck tool call", {
            ...where,
            attempt: failed + 1,
          });
        }
        return;
      }
      if (next.kind === "untold") return;
      failure = next;
    }
  };

  /** One notice to its owner: what its first attempt achieved, which is the answer the ladder
   * gets, and the start of its re-sends when that attempt failed for a reason no rule decides.
   * Nothing here waits past that first attempt. */
  const publishNotice = async (
    notice: NoticeTarget,
    input: {
      readonly message: string;
      readonly payload: string;
      readonly key: string;
      /** Why the notice says what is no longer true, read before each re-send; undefined while
       * it is still true. An overdue notice's alone: a stop's notice stays true (`RESEND_CAP_MS`). */
      readonly stale?: () => string | undefined;
    },
    context: Record<string, unknown>
  ): Promise<NoticeSent> => {
    if (notice.kind !== "topic") {
      deps.log.warn("legion: nobody was told about this session's stuck tool call", {
        ...context,
        why:
          notice.kind === "none" ? notice.why : "only a stopped ladder goes to the daemon's route",
      });
      return NOTICE_UNTOLD;
    }
    const claimGone = (): string | undefined => {
      const claim = deps.claim();
      if (claim === undefined)
        return "legion: this session's claim ended before its owner was told";
      if (!sameClaim(claim, notice.claim)) {
        return "legion: this session's claim changed before its owner was told";
      }
      return undefined;
    };
    // Start before the publisher or its credential can wait. Every notice owns its client, guard
    // and stop record; a refused fetch's error identity does not survive the Envoy client.
    const since = deps.now();
    let stop: NoticeStop | undefined;
    const stopped = () => stop;
    const stopDecision = (againInMs?: number): NoticeStop | undefined => {
      const sentForMs = deps.now() - since;
      const cap = noticeStop(input.key, sentForMs, againInMs);
      // Before sleeping, only the prospective cap is checked. Currentness is read after the wait,
      // and after credential acquisition, unless the cap has already decided the stop.
      if (cap !== undefined || againInMs !== undefined) return cap;
      const stale = input.stale?.();
      const gone = stale === undefined ? claimGone() : undefined;
      return noticeStop(input.key, sentForMs, 0, stale, gone);
    };
    const beforeSend = (): void => {
      stop = stopDecision();
      if (stop !== undefined) throw new Error(stop.message);
    };
    const publish = await deps.publisher(beforeSend);
    if (publish === undefined) {
      deps.log.warn("legion: Envoy is off for this session, so its owner was not told", {
        ...context,
        topic: notice.topic,
      });
      return NOTICE_UNTOLD;
    }
    // Building the publisher can also wait: the notice still goes only under the claim it was
    // built from, which each re-send and the request guard read again.
    const gone = claimGone();
    if (gone !== undefined) {
      deps.log.warn(gone, { ...context, topic: notice.topic });
      return NOTICE_UNTOLD;
    }
    const where = { ...context, topic: notice.topic };
    // Every attempt is this one publish, under one idempotency key: an attempt the listener stored
    // but whose answer was lost is answered as a repeat on the next, never stored twice.
    const send = () =>
      publish({
        topic: notice.topic,
        message: input.message,
        // The listener refuses an object here: the facts travel as a JSON string.
        payload: input.payload,
        idempotencyKey: input.key,
        sourceSessionID: notice.claim.sessionID,
      });
    const first = await attemptNotice(send, 1, where, stopped);
    if (first.kind === "stored") return { ownerTold: true, resend: undefined };
    if (first.kind === "untold") return NOTICE_UNTOLD;
    return {
      ownerTold: false,
      resend: (onTold) => {
        // Never awaited: the ladder has its answer. A wait or a log line that throws ends the
        // re-sends with a line of their own, never an unhandled rejection.
        resendNotice(send, where, { stop: stopDecision, stopped }, first, onTold).catch(
          (error: unknown) => {
            deps.log.warn("legion: the stall notice's re-sends stopped", {
              ...where,
              error: messageFor(error),
            });
          }
        );
      },
    };
  };

  const noticeFor = async (which: StallNoticeInput["notice"]): Promise<NoticeTarget> => {
    const session = deps.session();
    const claim = deps.claim();
    // Only a phase worker's notice depends on the daemon's answer, so only it pays the read, and
    // that read, bounded, is the one wait of the teller's that holds the ladder's step.
    const owner =
      session.kind === "phase-worker" && claim !== undefined
        ? await owningArchitect(claim)
        : undefined;
    let notice: StallNotice;
    try {
      notice = stallNoticeTopic({
        session,
        claim,
        project: deps.project,
        owner,
        notice: which,
      });
    } catch (error) {
      // An issue key of a shape `roleToken` refuses is one owner not told, never a ladder that
      // stops: the evidence is written and the steps run either way.
      return {
        kind: "none",
        why: `this session's role topic could not be built: ${messageFor(error)}`,
      };
    }
    if (notice.kind === "none") return notice;
    // `stallNoticeTopic` builds a topic, or the daemon's route, only from a claim.
    if (claim === undefined) return { kind: "none", why: "this session holds no claim yet" };
    return { ...notice, claim };
  };

  /** A root architect's stopped ladder, reported on the daemon's typed route. The report goes
   * through `retryWhileDaemonRestarts`, which sends it again while the daemon cannot be reached (a
   * refused or dropped connection, a proxy's 5xx, 408 or 429), with its backoff and for its budget:
   * the daemon queues one alert per claim, call and stop however often the report comes. The ladder
   * waits for the report no longer than the owed read's bound, and the report goes on, detached,
   * after it. `untold` runs when the daemon did not take it: a refusal, a daemon that predates the
   * route, or one that stayed unreachable. Each of those is one warning. Nothing here throws. */
  const reportToDaemon = async (
    claim: ClaimCapability,
    report: StallStoppedReport,
    untold: () => void
  ): Promise<void> => {
    const context = { toolCallId: report.toolCallId, tool: report.tool, stop: report.stop };
    const sent = retryWhileDaemonRestarts(
      "the stopped stall watch's report",
      () => deps.reportStopped(claim, report),
      { now: deps.now, ...(deps.sleep === undefined ? {} : { sleep: deps.sleep }) }
    ).then(
      () => true,
      (error: unknown) => {
        untold();
        const predatesRoute = routeNotServed(error);
        deps.log.warn(
          "legion: the daemon did not take this session's stopped stall watch, so no alert was raised for it",
          {
            ...context,
            error: messageFor(error),
            ...(predatesRoute
              ? {
                  why: "the daemon predates the stall/stopped route: upgrade the daemon before this plugin, and roll this plugin back before the daemon",
                }
              : {}),
          }
        );
        return false;
      }
    );
    const boundMs = deps.owedBoundMs ?? OWED_READ_BOUND_MS;
    if ((await withinBudget<boolean | "passed">(sent, boundMs, () => "passed")) === "passed") {
      deps.log.warn(
        "legion: the daemon has not yet taken this session's stopped stall watch; its report goes on",
        { ...context, boundMs }
      );
    }
  };

  return {
    tellOverdue: async (evidence: StallEvidence): Promise<StallTold> => {
      const { toolCallId } = evidence.call;
      const already = told.get(toolCallId);
      if (already !== undefined) {
        deps.log.debug("legion: this stuck call's owner has already been told", { toolCallId });
        return already;
      }
      const record = stallEvidenceRecord(evidence, deps.now(), {
        session: deps.session(),
        claim: deps.claim(),
      });
      const evidenceWritten = write(record);
      deps.log.warn("legion: a tool call of this session has not returned", {
        toolCallId,
        tool: record.tool,
        openMs: record.openMs,
        allowedMs: record.allowedMs,
        arguments: record.arguments,
        tree: record.tree.read ? record.tree.processes.length : record.tree.reason,
      });
      const sent = await publishNotice(
        await noticeFor("overdue"),
        {
          message: stallNoticeMessage(record),
          payload: JSON.stringify(record),
          key: `legion-stall:${toolCallId}`,
          stale: () => {
            if (!deps.openCalls().some((open) => open.toolCallId === toolCallId)) return CALL_ENDED;
            return stopsTold.has(toolCallId) ? STOP_SUPERSEDES : undefined;
          },
        },
        { toolCallId, tool: record.tool }
      );
      const answer = { evidenceWritten, ownerTold: sent.ownerTold };
      told.set(toolCallId, answer);
      // Started only now, so a re-send that tells the owner always finds this record to correct,
      // and a later telling of this call answers that the owner was told.
      sent.resend?.(() => told.set(toolCallId, { evidenceWritten, ownerTold: true }));
      return answer;
    },

    recordStep: ({ call, step, openMs, outcome }) => {
      write({
        kind: "step",
        at: new Date(deps.now()).toISOString(),
        toolCallId: call.toolCallId,
        tool: call.toolName,
        step,
        openMs,
        outcome,
      });
      deps.log.warn("legion: the stall watch carried a stuck tool call one step", {
        toolCallId: call.toolCallId,
        tool: call.toolName,
        step,
        openMs,
        outcome,
      });
    },

    tellStopped: async (call: StallCall, stop: StallStop): Promise<void> => {
      const { reason } = stop;
      write({
        kind: "stopped",
        at: new Date(deps.now()).toISOString(),
        toolCallId: call.toolCallId,
        tool: call.toolName,
        reason,
      });
      deps.log.warn("legion: the stall watch stopped short of a step", {
        toolCallId: call.toolCallId,
        tool: call.toolName,
        reason,
      });
      const kinds = stopsTold.get(call.toolCallId) ?? new Set<StallStop["kind"]>();
      stopsTold.set(call.toolCallId, kinds);
      if (kinds.has(stop.kind)) return;
      kinds.add(stop.kind);
      const target = await noticeFor("stopped");
      if (target.kind === "daemon") {
        await reportToDaemon(
          target.claim,
          {
            toolCallId: call.toolCallId,
            tool: call.toolName,
            stop: stop.kind,
            ...(stop.exits === undefined ? {} : { exits: stop.exits }),
          },
          () => kinds.delete(stop.kind)
        );
        return;
      }
      const claim = deps.claim();
      const who = claim === undefined ? "A session" : `The ${claim.role} of ${claim.issue}`;
      const sent = await publishNotice(
        target,
        {
          message:
            `${who} has a \`${call.toolName}\` call it cannot recover from on its own: ${reason}. ` +
            "The evidence for the call is in that session's transcript.",
          payload: JSON.stringify({ toolCallId: call.toolCallId, tool: call.toolName, reason }),
          key: `legion-stall-stopped:${call.toolCallId}`,
          // No `stale`: that the ladder stopped short stays true once the call ends, which its
          // abort usually brings about, so only an answer or `RESEND_CAP_MS` ends the re-sends.
        },
        { toolCallId: call.toolCallId, tool: call.toolName, reason }
      );
      sent.resend?.();
    },
  };
}
