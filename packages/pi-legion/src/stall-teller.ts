import { setTimeout as delay } from "node:timers/promises";
import type { LegionOwed } from "@legion/contracts/legion-api";
import type { EnabledEnvoySettings } from "@legion/envoy-client/envoy-settings";
import { messageFor } from "@legion/envoy-client/errors";
import {
  createEnvoyClient,
  type EnvoyApiError,
  type EnvoyFetch,
  lastAnswerOf,
} from "@legion/envoy-client/transport";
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

export interface StallTellerLog extends StallWatchdogLog {
  readonly info: (message: string, context?: Record<string, unknown>) => void;
}

export type StallPublisherEnvoy =
  | { readonly enabled: false }
  | (Pick<EnabledEnvoySettings, "enabled" | "url"> &
      Partial<Pick<EnabledEnvoySettings, "credential">>);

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

function rateLimitedWaitMs(answer: EnvoyApiError | undefined, now: number): number | undefined {
  if (answer === undefined || answer.bodyReadFailed) return undefined;
  if (answer.details.status !== 429 || answer.reason !== "sender_rate_limited") return undefined;
  if (answer.retryAfterSeconds === undefined) return undefined;
  return answer.retryAfterMs(now);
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
      const answer = lastAnswerOf(error);
      const senderRateWaitMs = rateLimitedWaitMs(answer, deps.now());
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
      const minWaitMs = answer?.details.status === 429 ? answer.retryAfterMs(deps.now()) : 0;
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
