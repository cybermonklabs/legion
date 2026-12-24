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

const RESEND_FIRST_WAIT_MS = 1_000;
const RESEND_LONGEST_WAIT_MS = 60_000;

function resendWaitMs(attempt: number): number {
  return Math.min(RESEND_FIRST_WAIT_MS * 2 ** (attempt - 1), RESEND_LONGEST_WAIT_MS);
}

const RESEND_CAP_MS = 2 * DEFAULT_STALL_LIMITS.stepMs;

function unheldSleep(ms: number): Promise<void> {
  return delay(ms, undefined, { ref: false });
}

const CALL_ENDED = "legion: the stall notice is not sent again, because its tool call has ended";
const STOP_SUPERSEDES =
  "legion: the stall notice is not sent again, because the ladder's stop notice supersedes it";

function rateLimitedWaitMs(error: unknown, now: number): number | undefined {
  if (!(error instanceof EnvoyApiError) || error.bodyReadFailed) return undefined;
  if (error.details.status !== 429 || error.reason !== "sender_rate_limited") return undefined;
  if (error.retryAfterSeconds === undefined) return undefined;
  return error.retryAfterMs(now);
}

type NoticeFailure =
  | { readonly kind: "rate-limited"; readonly waitMs: number; readonly error: string }
  | { readonly kind: "failed"; readonly minWaitMs?: number; readonly error: string };

type NoticeAttempt = { readonly kind: "stored" } | { readonly kind: "untold" } | NoticeFailure;

type NoticeSend = () => ReturnType<EnvoyPublish>;

interface NoticeStop {
  readonly reason: "cap" | "obsolete" | "claim-gone";
  readonly level: "info" | "warn";
  readonly message: string;
  readonly context: Record<string, unknown>;
}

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

interface NoticeSent {
  readonly ownerTold: boolean;
  readonly resend: ((onTold?: () => void) => void) | undefined;
}

const NOTICE_UNTOLD: NoticeSent = { ownerTold: false, resend: undefined };

type NoticeTarget =
  | Extract<StallNotice, { kind: "none" }>
  | (Extract<StallNotice, { kind: "topic" | "daemon" }> & { readonly claim: ClaimCapability });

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
  readonly session: () => LegionSessionKind;
  readonly claim: () => ClaimCapability | undefined;
  readonly project: string | undefined;
  readonly readOwed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly publisher: (beforeSend: () => void) => Promise<EnvoyPublish | undefined>;
  readonly reportStopped: (claim: ClaimCapability, report: StallStoppedReport) => Promise<void>;
  readonly appendEntry: (customType: string, data: unknown) => void;
  readonly openCalls: () => readonly StallCall[];
  readonly log: StallTellerLog;
  readonly owedBoundMs?: number;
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
  const told = new Map<string, StallTold>();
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

  const attemptNotice = async (
    send: NoticeSend,
    attempt: number,
    where: Record<string, unknown>,
    stopped: () => NoticeStop | undefined,
    previousError?: string
  ): Promise<NoticeAttempt> => {
    try {
      const answer = await send();
      if ("keyTaken" in answer) {
        deps.log.warn("legion: the owner was not told about this session's stuck tool call", {
          ...where,
          attempt,
          error: `another sender's message (${answer.keyTaken.eventId}) already holds the notice's idempotency key`,
        });
        return { kind: "untold" };
      }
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

  const publishNotice = async (
    notice: NoticeTarget,
    input: {
      readonly message: string;
      readonly payload: string;
      readonly key: string;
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
    const since = deps.now();
    let stop: NoticeStop | undefined;
    const stopped = () => stop;
    const stopDecision = (againInMs?: number): NoticeStop | undefined => {
      const sentForMs = deps.now() - since;
      const cap = noticeStop(input.key, sentForMs, againInMs);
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
    const gone = claimGone();
    if (gone !== undefined) {
      deps.log.warn(gone, { ...context, topic: notice.topic });
      return NOTICE_UNTOLD;
    }
    const where = { ...context, topic: notice.topic };
    const send = () =>
      publish({
        topic: notice.topic,
        message: input.message,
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
      return {
        kind: "none",
        why: `this session's role topic could not be built: ${messageFor(error)}`,
      };
    }
    if (notice.kind === "none") return notice;
    if (claim === undefined) return { kind: "none", why: "this session holds no claim yet" };
    return { ...notice, claim };
  };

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
        },
        { toolCallId: call.toolCallId, tool: call.toolName, reason }
      );
      sent.resend?.();
    },
  };
}
