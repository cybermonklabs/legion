import { randomUUID } from "node:crypto";
import { roleToken, roleTopic } from "@legion/contracts";
import type { LegionOwed, LegionWaitNews } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import {
  EnvoyApiError,
  type KeyTakenResult,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
import {
  createFailureLogGate,
  type OwedInput,
  type WaitNewsInput,
  withBound,
} from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import {
  LAST_MESSAGE_LIMIT,
  type PhaseStallEntry,
  type PhaseStallInput,
  type PhaseStallState,
  quietReminderText,
  recordedPhaseStall,
  reminderText,
  stepPhaseStall,
  type TurnEnd,
  type WaitNewsReport,
} from "./phase-stall";
import type { PiApi } from "./pi-types";
import type { SessionActivityPhase } from "./session-activity";
import type { StallLimits } from "./stall-limits";

export type EnvoyPublish = (
  input: PublishInput
) => Promise<Pick<PublishResult, "kept" | "keptUntil"> | KeyTakenResult>;

export interface PhaseReminderLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
  readonly error: (message: string, context?: Record<string, unknown>) => void;
}

export interface PhaseReminderDeps {
  readonly sendReminder: (reminder: string) => void | Promise<void>;
  readonly armTimer: (callback: () => void | Promise<void>, delayMs: number) => void;
  readonly saveEntry: (entry: PhaseStallEntry) => void;
  readonly claim: () => ClaimCapability | undefined;
  readonly readOwed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly reportNews: (input: WaitNewsInput, signal: AbortSignal) => Promise<LegionWaitNews>;
  readonly wakeChanged: () => void;
  readonly publisher: () => Promise<EnvoyPublish | undefined>;
  readonly project: string | undefined;
  readonly limits: StallLimits;
  readonly log: PhaseReminderLog;
  readonly owedBoundMs?: number;
  readonly now?: () => number;
}

export interface PhaseReminder {
  readonly restore: (entry: PhaseStallEntry | undefined) => void;
  readonly armResumeReminder: () => Promise<void>;
  readonly turnStarted: () => void;
  readonly apply: (
    input: Exclude<PhaseStallInput, { kind: "settle" | "refused" | "reminded" }>
  ) => void;
  readonly news: (deliveryKey?: string) => Promise<void>;
  readonly waitDeclared: (id: string) => void;
  readonly settle: (turn: TurnEnd) => Promise<string | undefined>;
  readonly continuationDropped: () => boolean;
  readonly settleClosed: (turn: TurnEnd) => Promise<boolean>;
  readonly sessionChanged: () => void;
  readonly phaseWake: () => SessionActivityPhase;
}

export const OWED_READ_BOUND_MS = 3_000;

function roleUnheld(error: unknown): boolean {
  if (!(error instanceof EnvoyApiError) || error.bodyReadFailed || error.details.status !== 404) {
    return false;
  }
  let body: unknown;
  try {
    body = JSON.parse(error.details.responseBody);
  } catch {
    return false;
  }
  if (typeof body !== "object" || body === null || !("reason" in body)) return false;
  return body.reason === "unclaimed" || body.reason === "holder_lapsed";
}

export function finalRefusal(
  error: unknown
): { readonly status: number; readonly code: string | undefined } | undefined {
  if (!(error instanceof EnvoyApiError) || error.bodyReadFailed) return undefined;
  const { status } = error.details;
  if (status < 400 || status >= 500 || status === 408 || status === 429) return undefined;
  if (error.tokenInvalidated) return undefined;
  return { status, code: error.code ?? error.reason };
}

export function readOwedWithin(
  readOwed: PhaseReminderDeps["readOwed"],
  claim: ClaimCapability,
  ms: number
): Promise<LegionOwed> {
  return withBound(
    (signal) =>
      readOwed(
        { claimToken: claim.claimToken, sessionId: claim.sessionID, secret: claim.secret },
        signal
      ),
    ms
  );
}

type OwedCheck =
  | { readonly reminds: false }
  | { readonly reminds: true; readonly work: string; readonly quiet: boolean };

const UNREAD_CHECK: OwedCheck = { reminds: false };

export function ompReminderSender(pi: Pick<PiApi, "sendMessage">): (reminder: string) => void {
  return (reminder) => {
    void pi.sendMessage(
      { customType: "legion-phase-reminder", content: reminder, display: true },
      { deliverAs: "steer", triggerTurn: true }
    );
  };
}

interface ReminderReport {
  readonly settled: boolean;
  readonly key?: string;
  readonly notBefore?: number;
}

export function createPhaseReminder(deps: PhaseReminderDeps): PhaseReminder {
  const boundMs = deps.owedBoundMs ?? OWED_READ_BOUND_MS;
  const now = deps.now ?? Date.now;
  let stall: PhaseStallState = { state: "active", count: 0 };
  let report: ReminderReport = { settled: false };
  let generation = 0;
  let turnRunning = false;
  let continued = false;
  let pendingContinuation:
    | {
        readonly generation: number;
        readonly lastText: string;
        readonly uncounted: PhaseStallState;
        readonly counted: PhaseStallState;
      }
    | undefined;
  let lastMessage = "";
  let recorded = "";
  let armed: { readonly at: number; readonly generation: number } | undefined;
  let owner: string | undefined;
  let standing: string | undefined;
  let unsent: readonly WaitNewsReport[] = [];
  let declarations = 0;
  let sendingNews: Promise<void> | undefined;
  const answered = new Set<string>();
  const mayLogUnread = createFailureLogGate(now);

  const entryOf = (): PhaseStallEntry => ({
    state: recordedPhaseStall(stall.state),
    count: stall.count,
    reported: report.settled,
    ...(report.key === undefined ? {} : { reportKey: report.key }),
    ...(report.key !== undefined && report.notBefore !== undefined
      ? { reportNotBefore: report.notBefore }
      : {}),
    ...(lastMessage === "" ? {} : { lastMessage }),
    ...(standing === undefined ? {} : { waitId: standing }),
    ...(unsent.length === 0 ? {} : { unsentNews: unsent }),
  });

  const writeEntry = (): void => {
    const entry = entryOf();
    const written = JSON.stringify(entry);
    if (written === recorded) return;
    recorded = written;
    deps.saveEntry(entry);
  };
  recorded = JSON.stringify(entryOf());

  const advance = (input: PhaseStallInput): boolean => {
    const step = stepPhaseStall(stall, input);
    stall = step.state;
    if (stall.count === 0) {
      report = { settled: false };
    }
    writeEntry();
    return step.remind === true;
  };

  const sendUnsent = async (): Promise<void> => {
    const claim = deps.claim();
    if (claim === undefined) return;
    while (unsent.length > 0) {
      const report = unsent[0];
      if (report === undefined) return;
      try {
        const result = await withBound(
          (signal) =>
            deps.reportNews(
              {
                claimToken: claim.claimToken,
                sessionId: claim.sessionID,
                secret: claim.secret,
                waitId: report.waitId,
                ...(report.deliveryKey === undefined ? {} : { deliveryKey: report.deliveryKey }),
              },
              signal
            ),
          boundMs
        );
        unsent = unsent.filter((pending) => pending !== report);
        if (!result.updateAsk) {
          answered.add(report.waitId);
          unsent = unsent.filter((pending) => pending.waitId !== report.waitId);
          if (standing === report.waitId) standing = undefined;
        }
        writeEntry();
      } catch (error) {
        deps.log.warn("legion: the wait news report is kept for the next turn or relaunch", {
          waitId: report.waitId,
          error: messageFor(error),
        });
        return;
      }
    }
  };

  const sendNews = (): Promise<void> => {
    sendingNews ??= sendUnsent().finally(() => {
      sendingNews = undefined;
    });
    return sendingNews;
  };

  const logUnread = (claim: ClaimCapability | undefined, cause: string): void => {
    if (!mayLogUnread(claim?.claimToken ?? "")) return;
    deps.log.warn(
      "legion: the daemon did not say what this claim owes; no reminder is sent",
      claim === undefined ? { cause } : { claimToken: claim.claimToken, issue: claim.issue, cause }
    );
  };

  const owedCheck = async (): Promise<OwedCheck> => {
    await sendNews();
    const askedAt = declarations;
    const claim = deps.claim();
    if (claim === undefined) {
      logUnread(undefined, "no claim yet");
      return UNREAD_CHECK;
    }
    if (claim.role === "architect") {
      deps.log.debug("legion: an architect's claim owes no phase's work; no reminder is sent", {
        issue: claim.issue,
      });
      return { reminds: false };
    }
    let answer: LegionOwed;
    try {
      answer = await readOwedWithin(deps.readOwed, claim, boundMs);
    } catch (error) {
      logUnread(claim, messageFor(error));
      return UNREAD_CHECK;
    }
    if (answer.architect !== undefined) owner = answer.architect;
    if (askedAt === declarations) {
      standing = answer.wait?.id;
      writeEntry();
    }
    if (!answer.owes) {
      deps.log.debug("legion: the daemon says this claim owes nothing; no reminder is sent", {
        issue: claim.issue,
        role: claim.role,
      });
      return { reminds: false };
    }
    return {
      reminds: true,
      work: answer.work,
      quiet:
        standing !== undefined &&
        !answered.has(standing) &&
        !unsent.some((report) => report.waitId === standing),
    };
  };

  const architectDue = (): boolean => !report.settled && stall.count >= deps.limits.architectAfter;

  const reportWaitActive = (): boolean =>
    report.notBefore !== undefined && now() < report.notBefore;

  const tellArchitect = async (work: string, textCall: boolean): Promise<void> => {
    if (deps.claim() === undefined || reportWaitActive()) return;
    const buildingFor = report.key;
    const publish = await deps.publisher();
    if (report.key !== buildingFor || !architectDue() || reportWaitActive()) return;
    const claim = deps.claim();
    if (claim === undefined) return;
    if (publish === undefined) {
      deps.log.debug("legion: Envoy is off for this session; the architect is not told", {
        issue: claim.issue,
        reminders: stall.count,
      });
      return;
    }
    const key = report.key ?? randomUUID();
    if (report.key === undefined) report = { settled: false, key };
    writeEntry();
    const reminders = stall.count;
    try {
      const topic = roleTopic(owner ?? roleToken(deps.project ?? "", claim.tree, "architect"));
      const answer = await publish({
        topic,
        message: textCall
          ? `The ${claim.role} of ${claim.issue} received ${reminders} reminders because its tool calls written as text did not run. What it last said was: ${lastMessage}`
          : `The ${claim.role} of ${claim.issue} has let ${reminders} reminders go unanswered: ` +
            `its turns keep ending with ${work} still owed, and nothing it does clears the ` +
            `reminder. What it last said was: ${lastMessage}`,
        payload: JSON.stringify({
          issue: claim.issue,
          role: claim.role,
          work,
          reminders,
          lastMessage,
          ...(textCall ? { cause: "tool calls written as text did not run" } : {}),
        }),
        idempotencyKey: key,
        sourceSessionID: claim.sessionID,
      });
      if (report.key !== key || report.settled) return;
      if ("keyTaken" in answer) {
        report = { settled: false };
        writeEntry();
        deps.log.warn(
          "legion: another sender's message holds the architect notice's key; telling it again later",
          {
            issue: claim.issue,
            reminders,
            event_id: answer.keyTaken.eventId,
          }
        );
        return;
      }
      if (answer.kept === true) {
        if (answer.keptUntil === undefined) {
          report = { settled: false };
        }
        writeEntry();
        deps.log.debug("legion: the listener kept the architect notice; telling it again later", {
          issue: claim.issue,
          reminders,
        });
        return;
      }
      report = { settled: true, key };
      writeEntry();
    } catch (error) {
      if (report.key !== key || report.settled) return;
      const repliedAt = now();
      if (roleUnheld(error)) {
        deps.log.debug("legion: no session holds the architect role; telling it again later", {
          issue: claim.issue,
          reminders,
        });
        return;
      }
      const refused = finalRefusal(error);
      if (refused !== undefined) {
        deps.log.error(
          "legion: the listener refused the architect notice; it is not published again",
          {
            issue: claim.issue,
            reminders,
            status: refused.status,
            code: refused.code,
            error: messageFor(error),
          }
        );
        report = { settled: true, key };
        writeEntry();
        return;
      }
      const waitMs = error instanceof EnvoyApiError ? error.retryAfterMs(repliedAt) : 0;
      if (waitMs > 0) {
        const until = repliedAt + waitMs;
        report = {
          settled: false,
          key,
          notBefore: Math.max(
            report.notBefore ?? 0,
            Number.isFinite(until) ? until : Number.MAX_VALUE
          ),
        };
        writeEntry();
      }
      deps.log.warn("legion: the architect was not told its worker is stalled", {
        issue: claim.issue,
        reminders,
        error: messageFor(error),
      });
    }
  };

  const uncountReminder = (counted: PhaseStallState, uncounted: PhaseStallState): void => {
    if (stall !== counted) return;
    stall = uncounted;
    writeEntry();
  };

  const deliver = async (
    lastText: string,
    check: Extract<OwedCheck, { reminds: true }>
  ): Promise<void> => {
    const text = check.quiet ? quietReminderText(lastText) : reminderText(lastText, check.work);
    if (text === undefined) return;
    const uncounted = stall;
    advance({ kind: "reminded" });
    const counted = stall;
    generation += 1;
    const sentAt = generation;
    try {
      await deps.sendReminder(text);
    } catch (error) {
      deps.log.warn("legion: a phase reminder did not reach this worker; it comes again later", {
        error: messageFor(error),
      });
      uncountReminder(counted, uncounted);
      if (generation === sentAt) armReminder(lastText, deps.limits.reminderMs);
      return;
    }
    if (!architectDue()) return;
    await tellArchitect(check.work, check.quiet);
  };

  const armReminder = (lastText: string, delayMs: number): void => {
    pendingContinuation = undefined;
    const armedAt = generation;
    armed = { at: now() + delayMs, generation: armedAt };
    deps.armTimer(async () => {
      if (generation !== armedAt || turnRunning) return;
      const check = await owedCheck();
      if (generation !== armedAt || turnRunning) return;
      if (!check.reminds || (check.quiet && quietReminderText(lastText) === undefined)) {
        generation += 1;
        deps.wakeChanged();
        return;
      }
      await deliver(lastText, check);
    }, delayMs);
  };

  const settleTurn = async (turn: TurnEnd): Promise<string | undefined> => {
    turnRunning = false;
    pendingContinuation = undefined;
    generation += 1;
    if (turn.kind === "refused") {
      advance(turn);
      continued = false;
      if (stall.state !== "awaiting-update") {
        const check = standing === undefined ? undefined : await owedCheck();
        if (!check?.reminds || !check.quiet) armReminder("", deps.limits.reminderMs);
      }
      return undefined;
    }
    const text = turn.lastAssistantText;
    lastMessage = text.slice(0, LAST_MESSAGE_LIMIT);
    const before = stall.count;
    let remind = advance(turn);

    if (stall.state === "awaiting-update") return undefined;
    const check =
      standing === undefined && (!remind || before !== 0 || continued)
        ? undefined
        : await owedCheck();
    if (check?.reminds && check.quiet) {
      if (quietReminderText(text) === undefined) {
        continued = false;
        return undefined;
      }
      remind = true;
    }
    if (!remind) {
      continued = false;
      if (stall.state === "waiting") armReminder(text, deps.limits.reminderMs);
      return undefined;
    }
    if (before !== 0 || continued) {
      continued = false;
      armReminder(text, deps.limits.reminderMs);
      return undefined;
    }
    if (check === undefined || !check.reminds) {
      continued = false;
      return undefined;
    }
    return check.quiet ? quietReminderText(text) : reminderText(text, check.work);
  };

  return {
    restore: (entry) => {
      stall =
        entry === undefined
          ? { state: "active", count: 0 }
          : { state: entry.state, count: entry.count };
      report = {
        settled: entry?.reported ?? false,
        ...(entry?.reportKey === undefined
          ? {}
          : {
              key: entry.reportKey,
              ...(entry.reportNotBefore === undefined ? {} : { notBefore: entry.reportNotBefore }),
            }),
      };
      lastMessage = entry?.lastMessage ?? "";
      standing = entry?.waitId;
      unsent = entry?.unsentNews ?? [];
      recorded = JSON.stringify(entryOf());
    },
    armResumeReminder: async () => {
      const startedAt = generation;
      let quiet = false;
      if (standing === undefined) await sendNews();
      else {
        const check = await owedCheck();
        quiet = check.reminds && check.quiet;
      }
      if (startedAt !== generation || turnRunning || quiet) return;
      armReminder("", deps.limits.resumeMs);
    },
    turnStarted: () => {
      generation += 1;
      turnRunning = true;
    },
    apply: (input) => {
      advance(input);
    },
    news: async (deliveryKey) => {
      advance({ kind: "inbound" });
      const waitId = standing;
      if (waitId === undefined || answered.has(waitId)) return;
      if (
        !unsent.some((report) => report.waitId === waitId && report.deliveryKey === deliveryKey)
      ) {
        unsent = [...unsent, { waitId, ...(deliveryKey === undefined ? {} : { deliveryKey }) }];
        writeEntry();
      }
      await sendNews();
    },
    waitDeclared: (id) => {
      declarations += 1;
      standing = id;
      answered.clear();
      unsent = unsent.filter((report) => report.waitId === id);
      generation += 1;
      writeEntry();
    },
    settle: async (turn) => {
      const reminder = await settleTurn(turn);
      if (reminder === undefined) return undefined;
      const uncounted = stall;
      advance({ kind: "reminded" });
      generation += 1;
      continued = true;
      const lastText = turn.kind === "refused" ? "" : turn.lastAssistantText;
      pendingContinuation = { generation, lastText, uncounted, counted: stall };
      return reminder;
    },
    continuationDropped: () => {
      const pending = pendingContinuation;
      pendingContinuation = undefined;
      if (pending === undefined || pending.generation !== generation) return false;
      uncountReminder(pending.counted, pending.uncounted);
      continued = false;
      armReminder(pending.lastText, deps.limits.reminderMs);
      return true;
    },
    settleClosed: async (turn) => (await settleTurn(turn)) !== undefined,
    sessionChanged: () => {
      generation += 1;
    },
    phaseWake: () => {
      if (armed === undefined || armed.generation !== generation) {
        return { nextReminderAt: null };
      }
      return { nextReminderAt: new Date(armed.at).toISOString() };
    },
  };
}
