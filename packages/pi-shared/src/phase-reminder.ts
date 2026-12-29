import { randomUUID } from "node:crypto";
import { roleToken, roleTopic } from "@legion/contracts";
import type {
  LegionClaimTask,
  LegionOwed,
  LegionWaitEvent,
  LegionWaitNews,
  LegionWaitView,
} from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import {
  type KeyTakenResult,
  lastAnswerOf,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
import {
  createFailureLogGate,
  type OwedInput,
  type TaskInput,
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
  recordedTaskText,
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
}

export interface PhaseReminderDeps {
  readonly sendReminder: (
    reminder: string,
    failed: (error: unknown) => void,
    deliveryId: string | undefined
  ) => void | Promise<void>;
  readonly turnPending?: () => boolean;
  readonly retainsCards?: boolean;
  readonly armTimer: (callback: () => void | Promise<void>, delayMs: number) => void;
  readonly saveEntry: (entry: PhaseStallEntry) => void;
  readonly claim: () => ClaimCapability | undefined;
  readonly readOwed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  readonly observeOwedWait?: (waitId: string | undefined) => void;
  readonly clearObservedOwedWait?: (waitId: string) => void;
  readonly readTask: (input: TaskInput, signal: AbortSignal) => Promise<LegionClaimTask>;
  readonly reportNews: (input: WaitNewsInput, signal: AbortSignal) => Promise<LegionWaitNews>;
  readonly wakeChanged: () => void;
  readonly publisher: () => Promise<EnvoyPublish | undefined>;
  readonly project: string | undefined;
  readonly limits: StallLimits;
  readonly log: PhaseReminderLog;
  readonly owedBoundMs?: number;
  readonly taskBoundMs?: number;
  readonly now?: () => number;
}

export interface PhaseReminder {
  readonly restore: (entry: PhaseStallEntry | undefined) => void;
  readonly armResumeReminder: () => Promise<void>;
  readonly turnStarted: () => void;
  readonly apply: (
    input: Exclude<PhaseStallInput, { kind: "settle" | "refused" | "reminded" }>
  ) => void;
  readonly news: (
    deliveryKey?: string,
    wait?: { readonly id: string | undefined },
    options?: { readonly deferReport?: boolean; readonly signal?: LegionWaitEvent }
  ) => Promise<void>;
  readonly waitId: () => string | undefined;
  readonly waitDeclared: (
    id: string,
    options?: {
      readonly keepPendingNews?: boolean;
      readonly wakeAt?: string;
      readonly view?: LegionWaitView;
    }
  ) => void;
  readonly inputStarted: (text: string) => Promise<void>;
  readonly turnCarried: () => string | undefined;
  readonly settle: (turn: TurnEnd) => Promise<string | undefined>;
  readonly continuationDropped: () => boolean;
  readonly settleClosed: (turn: TurnEnd) => Promise<boolean>;
  readonly sessionChanged: () => void;
  readonly phaseWake: () => SessionActivityPhase;
}

export const OWED_READ_BOUND_MS = 3_000;

export const TASK_READ_BOUND_MS = 30_000;

function roleUnheld(error: unknown): boolean {
  const answer = lastAnswerOf(error);
  if (answer?.details.status !== 404) return false;
  let body: unknown;
  try {
    body = JSON.parse(answer.details.responseBody);
  } catch {
    return false;
  }
  if (typeof body !== "object" || body === null || !("reason" in body)) return false;
  return body.reason === "unclaimed" || body.reason === "holder_lapsed";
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
  | { readonly reminds: false; readonly unread: boolean }
  | {
      readonly reminds: true;
      readonly work: string;
      readonly workId?: string;
      readonly quiet: boolean;
    };

type RemindingCheck = Extract<OwedCheck, { reminds: true }>;

const UNREAD_CHECK: OwedCheck = { reminds: false, unread: true };

type DueChoice =
  | { readonly kind: "clear" }
  | { readonly kind: "retry" }
  | { readonly kind: "ask" }
  | {
      readonly kind: "send";
      readonly text: string;
      readonly counted: RemindingCheck | undefined;
      readonly deliveryId?: string | undefined;
    }
  | { readonly kind: "wake"; readonly delayMs: number };

const CLEAR: DueChoice = { kind: "clear" };
const RETRY: DueChoice = { kind: "retry" };
const ASK: DueChoice = { kind: "ask" };

export function ompReminderSender(
  pi: Pick<PiApi, "sendMessage">
): (reminder: string, failed: (error: unknown) => void) => void {
  return (reminder, failed) => {
    const sent = pi.sendMessage(
      { customType: "legion-phase-reminder", content: reminder, display: true },
      { deliverAs: "steer", triggerTurn: true }
    );
    Promise.resolve(sent).catch(failed);
  };
}

export function createPhaseReminder(deps: PhaseReminderDeps): PhaseReminder {
  const boundMs = deps.owedBoundMs ?? OWED_READ_BOUND_MS;
  const taskBoundMs = deps.taskBoundMs ?? TASK_READ_BOUND_MS;
  const now = deps.now ?? Date.now;
  let stall: PhaseStallState = { state: "active", count: 0 };
  let reported = false;
  let reportKey: string | undefined;
  let generation = 0;
  let turnRunning = false;
  let carrying: { readonly id: string; readonly text: string; readonly seen: boolean } | undefined;
  let turnCarries: string | undefined;
  let standingWake: { readonly id: string; readonly at?: number } | undefined;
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
  let standingTask = false;
  let standingView: LegionWaitView | undefined;
  let pendingReceipt: string | undefined;
  let declaredThisTurn: string | undefined;
  let unsent: readonly WaitNewsReport[] = [];
  let declarations = 0;
  let sendingNews: Promise<void> | undefined;
  const answered = new Set<string>();
  const mayLogUnread = createFailureLogGate(now);
  const mayLogTaskUnread = createFailureLogGate(now);

  const entryOf = (): PhaseStallEntry => ({
    state: recordedPhaseStall(stall.state),
    count: stall.count,
    reported,
    ...(reportKey === undefined ? {} : { reportKey }),
    ...(lastMessage === "" ? {} : { lastMessage }),
    ...(standing === undefined ? {} : { waitId: standing }),
    ...(standing === undefined || !standingTask ? {} : { taskWait: true }),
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
      reported = false;
      reportKey = undefined;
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
                ...(report.signal === undefined ? {} : { signal: report.signal }),
              },
              signal
            ),
          boundMs
        );
        if (result.pending && standing === report.waitId) pendingReceipt = report.waitId;
        const native = report.signal !== undefined || (standing === report.waitId && standingTask);
        const settled = !result.updateAsk && !result.pending && (!native || result.ended);
        if (settled) deps.clearObservedOwedWait?.(report.waitId);
        unsent = unsent.filter((pending) => pending !== report);
        if (settled) {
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

  const waitStands = (): boolean =>
    standing !== undefined &&
    !answered.has(standing) &&
    !unsent.some((report) => report.waitId === standing);

  const readTaskOf = async (claim: ClaimCapability): Promise<LegionClaimTask | undefined> => {
    try {
      return await withBound(
        (signal) =>
          deps.readTask(
            { claimToken: claim.claimToken, sessionId: claim.sessionID, secret: claim.secret },
            signal
          ),
        taskBoundMs
      );
    } catch (error) {
      if (mayLogTaskUnread(claim.claimToken)) {
        deps.log.warn("legion: the daemon did not say what task it records for this claim", {
          claimToken: claim.claimToken,
          issue: claim.issue,
          cause: messageFor(error),
        });
      }
      return undefined;
    }
  };

  const tellAnswer = async (word: "carried" | "forget", deliveryId: string): Promise<void> => {
    const claim = deps.claim();
    if (claim === undefined) return;
    const tries = word === "carried" ? 2 : 1;
    for (let attempt = 1; attempt <= tries; attempt += 1) {
      try {
        await withBound(
          (signal) =>
            deps.readTask(
              {
                claimToken: claim.claimToken,
                sessionId: claim.sessionID,
                secret: claim.secret,
                [word]: deliveryId,
              },
              signal
            ),
          word === "carried" ? boundMs : taskBoundMs
        );
        return;
      } catch (error) {
        if (attempt < tries) continue;
        deps.log.warn(
          word === "carried"
            ? "legion: the daemon was not told that this agent's turn carries the task it answered"
            : "legion: the daemon was not told that the task it answered did not reach this agent",
          { claimToken: claim.claimToken, issue: claim.issue, deliveryId, cause: messageFor(error) }
        );
      }
    }
  };

  const MAX_TIMER_DELAY_MS = 2_147_483_647;

  const waitWake = (): number | "passed" | undefined => {
    if (standing === undefined || standingWake?.id !== standing || standingWake.at === undefined) {
      return undefined;
    }
    const delay = standingWake.at - now();
    return delay > 0 ? Math.min(delay, MAX_TIMER_DELAY_MS) : "passed";
  };

  const armForWait = (lastText: string): void => {
    if (deps.claim()?.role === "architect") return;
    const wake = waitWake();
    if (typeof wake === "number") armReminder(lastText, wake);
    else if (wake === "passed") askAgain(lastText);
  };

  const pendingChoice = async (
    task: string,
    deliveryId: string,
    counted: RemindingCheck | undefined,
    armedAt: number
  ): Promise<DueChoice | undefined> => {
    if (generation !== armedAt || turnRunning) {
      await tellAnswer("forget", deliveryId);
      return undefined;
    }
    return { kind: "send", text: recordedTaskText(task), counted, deliveryId };
  };

  const owedCheck = async (): Promise<OwedCheck> => {
    await sendNews();
    const askedAt = declarations;
    const claim = deps.claim();
    if (claim === undefined) {
      logUnread(undefined, "no claim yet");
      return UNREAD_CHECK;
    }
    const architect = claim.role === "architect";
    if (architect && standing === undefined) return { reminds: true, work: "", quiet: false };
    let answer: LegionOwed;
    try {
      answer = await readOwedWithin(deps.readOwed, claim, boundMs);
    } catch (error) {
      logUnread(claim, messageFor(error));
      return UNREAD_CHECK;
    }
    if (answer.architect !== undefined) owner = answer.architect;
    if (askedAt === declarations && (answer.wait === undefined || !answered.has(answer.wait.id))) {
      try {
        deps.observeOwedWait?.(answer.wait?.id);
      } catch (error) {
        logUnread(claim, messageFor(error));
        return UNREAD_CHECK;
      }
      standing = answer.wait?.id;
      standingTask = answer.wait?.kind === "task";
      standingView = answer.wait;
      const wakeAt =
        answer.wait?.wakeAt === undefined ? Number.NaN : Date.parse(answer.wait.wakeAt);
      standingWake =
        answer.wait === undefined
          ? undefined
          : { id: answer.wait.id, ...(Number.isFinite(wakeAt) ? { at: wakeAt } : {}) };
      writeEntry();
    }
    if (architect) return { reminds: true, work: "", quiet: waitStands() };
    if (!answer.owes) {
      deps.log.debug("legion: the daemon says this claim owes nothing; no reminder is sent", {
        issue: claim.issue,
        role: claim.role,
      });
      return { reminds: false, unread: false };
    }
    return {
      reminds: true,
      work: answer.work,
      ...(answer.workId === undefined ? {} : { workId: answer.workId }),
      quiet: waitStands(),
    };
  };

  const architectDue = (): boolean => !reported && stall.count >= deps.limits.architectAfter;

  const tellArchitect = async (work: string, textCall: boolean): Promise<void> => {
    if (deps.claim() === undefined) return;
    const publish = await deps.publisher();
    if (!architectDue()) return;
    const claim = deps.claim();
    if (claim === undefined) return;
    if (publish === undefined) {
      deps.log.debug("legion: Envoy is off for this session; the architect is not told", {
        issue: claim.issue,
        reminders: stall.count,
      });
      return;
    }
    reportKey ??= randomUUID();
    const key = reportKey;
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
      if (reportKey !== key) return;
      if ("keyTaken" in answer) {
        reportKey = undefined;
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
          reportKey = undefined;
          writeEntry();
        }
        deps.log.debug("legion: the listener kept the architect notice; telling it again later", {
          issue: claim.issue,
          reminders,
        });
        return;
      }
      reported = true;
      writeEntry();
    } catch (error) {
      if (roleUnheld(error)) {
        deps.log.debug("legion: no session holds the architect role; telling it again later", {
          issue: claim.issue,
          reminders,
        });
        return;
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

  const send = async (
    text: string,
    counted: RemindingCheck | undefined,
    lastText: string,
    deliveryId: string | undefined
  ): Promise<void> => {
    const before = stall;
    if (counted !== undefined) advance({ kind: "reminded" });
    const after = stall;
    generation += 1;
    const sentAt = generation;
    const lost = async (error: unknown): Promise<void> => {
      deps.log.warn(
        deps.claim()?.role === "architect"
          ? "legion: the task Legion records for this architect did not reach it; it comes again later"
          : "legion: a phase reminder did not reach this worker; it comes again later",
        { error: messageFor(error) }
      );
      uncountReminder(after, before);
      if (carrying?.text === text) carrying = undefined;
      if (deliveryId !== undefined) await tellAnswer("forget", deliveryId);
      if (generation === sentAt) armReminder(lastText, deps.limits.reminderMs);
    };
    if (deliveryId !== undefined) carrying = { id: deliveryId, text, seen: false };
    let reasked = false;
    try {
      await deps.sendReminder(
        text,
        (error) => {
          deps.log.warn(
            "legion: the host reports a sent card failed; it may keep the card for a later turn, and the plugin asks again",
            { error: messageFor(error) }
          );
          uncountReminder(after, before);
          if (reasked || generation !== sentAt) return;
          reasked = true;
          armReminder(lastText, deps.limits.reminderMs);
        },
        deliveryId
      );
    } catch (error) {
      await lost(error);
      return;
    }
    if (generation === sentAt && (deliveryId !== undefined || deps.retainsCards === true)) {
      deps.armTimer(() => {
        if (generation !== sentAt || turnRunning || reasked) return;
        if (deliveryId !== undefined && carrying?.id !== deliveryId) return;
        reasked = true;
        askAgain(lastText);
      }, deps.limits.reminderMs);
    }
    if (counted === undefined || !architectDue()) return;
    await tellArchitect(counted.work, counted.quiet);
  };

  const dueChoice = async (lastText: string, armedAt: number): Promise<DueChoice | undefined> => {
    if (deps.turnPending?.() === true) return ASK;
    const claim = deps.claim();
    const check = await owedCheck();
    if (generation !== armedAt || turnRunning) return undefined;
    if (claim === undefined || (!check.reminds && check.unread)) return RETRY;
    const counted = check.reminds && claim.role !== "architect" ? check : undefined;
    if (waitStands()) {
      if (!check.reminds) return ASK;
      const correction = counted === undefined ? undefined : quietReminderText(lastText);
      if (correction !== undefined) return { kind: "send", text: correction, counted };
      const wake = counted === undefined ? undefined : waitWake();
      if (wake === undefined) return CLEAR;
      return wake === "passed" ? ASK : { kind: "wake", delayMs: wake };
    }
    const answer = await readTaskOf(claim);
    if (answer?.deliveryId !== undefined) {
      return pendingChoice(answer.task, answer.deliveryId, counted, armedAt);
    }
    if (generation !== armedAt || turnRunning) return undefined;
    if (!check.reminds) return ASK;
    if (answer !== undefined && answer.task !== "") {
      return { kind: "send", text: recordedTaskText(answer.task), counted };
    }
    if (counted?.workId?.startsWith("task:") === true) {
      if (answer === undefined) return RETRY;
      const current = await owedCheck();
      if (generation !== armedAt || turnRunning) return undefined;
      if (!current.reminds) return current.unread ? RETRY : ASK;
      if (current.workId !== counted.workId || current.quiet) return ASK;
      return { kind: "send", text: reminderText(lastText, current.work), counted: current };
    }
    if (counted !== undefined) {
      return { kind: "send", text: reminderText(lastText, counted.work), counted };
    }
    return answer === undefined ? RETRY : ASK;
  };

  const armReminder = (lastText: string, delayMs: number): void => {
    pendingContinuation = undefined;
    const armedAt = generation;
    armed = { at: now() + delayMs, generation: armedAt };
    deps.armTimer(async () => {
      if (generation !== armedAt || turnRunning) return;
      const choice = await dueChoice(lastText, armedAt);
      if (choice === undefined) return;
      if (choice.kind === "send") {
        await send(choice.text, choice.counted, lastText, choice.deliveryId);
        return;
      }
      if (choice.kind === "retry") armReminder(lastText, deps.limits.reminderMs);
      else if (choice.kind === "ask") askAgain(lastText);
      else if (choice.kind === "wake") armReminder(lastText, choice.delayMs);
      else generation += 1;
      deps.wakeChanged();
    }, delayMs);
  };

  const askAgain = (lastText: string): void => {
    armReminder(lastText, deps.limits.reminderMs);
    armed = undefined;
  };

  const settleTurn = async (turn: TurnEnd): Promise<string | undefined> => {
    turnRunning = false;
    pendingContinuation = undefined;
    generation += 1;
    const declaredWait: RemindingCheck | undefined =
      declaredThisTurn === standing && waitStands()
        ? { reminds: true, work: "", quiet: true }
        : undefined;
    declaredThisTurn = undefined;
    if (turn.kind === "refused") {
      advance(turn);
      continued = false;
      if (stall.state !== "awaiting-update") {
        const check = declaredWait ?? (standing === undefined ? undefined : await owedCheck());
        if (!check?.reminds || !check.quiet) armReminder("", deps.limits.reminderMs);
        else armForWait("");
      }
      return undefined;
    }
    if (deps.claim()?.role === "architect") {
      const refreshReceipt = pendingReceipt !== undefined && pendingReceipt === standing;
      pendingReceipt = undefined;
      if (refreshReceipt) await owedCheck();
      continued = false;
      if (stall.state !== "awaiting-update") {
        armReminder(turn.lastAssistantText, deps.limits.reminderMs);
      }
      return undefined;
    }
    const text = turn.lastAssistantText;
    lastMessage = text.slice(0, LAST_MESSAGE_LIMIT);
    const before = stall.count;
    let remind = advance(turn);

    if (stall.state === "awaiting-update") return undefined;
    const check =
      declaredWait ??
      (standing === undefined && (!remind || before !== 0 || continued)
        ? undefined
        : await owedCheck());
    if (check?.reminds && check.quiet) {
      if (quietReminderText(text) === undefined) {
        continued = false;
        armForWait(text);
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
      if (check?.unread) armReminder(text, deps.limits.reminderMs);
      else askAgain(text);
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
      reported = entry?.reported ?? false;
      reportKey = entry?.reportKey;
      lastMessage = entry?.lastMessage ?? "";
      standing = entry?.waitId;
      standingTask = entry?.taskWait === true;
      standingView = undefined;
      pendingReceipt = undefined;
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
      if (startedAt !== generation || turnRunning) return;
      if (quiet) {
        armForWait("");
        return;
      }
      armReminder("", deps.limits.resumeMs);
    },
    turnStarted: () => {
      generation += 1;
      turnRunning = true;
      if (carrying?.seen === true) {
        const id = carrying.id;
        carrying = undefined;
        turnCarries = id;
        void tellAnswer("carried", id);
      }
    },
    apply: (input) => {
      advance(input);
    },
    news: async (deliveryKey, wait, options) => {
      advance({ kind: "inbound" });
      const signal = options?.signal;
      if (signal !== undefined && (standingView === undefined || standingView.id !== standing)) {
        await owedCheck();
      }
      const waitId = wait === undefined ? standing : wait.id;
      if (waitId === undefined || answered.has(waitId)) return;
      if (standingTask) {
        const wanted = standingView?.wakeOn;
        const declaredAt = standingView?.declaredAt;
        if (
          signal === undefined ||
          deliveryKey === undefined ||
          waitId !== standing ||
          wanted === undefined ||
          declaredAt === undefined ||
          signal.issuedAt < Date.parse(declaredAt) ||
          signal.topic !== wanted.topic ||
          (wanted.run_id !== undefined && signal.run_id !== wanted.run_id) ||
          (wanted.run_attempt !== undefined && signal.run_attempt !== wanted.run_attempt) ||
          (wanted.sha !== undefined && signal.sha !== wanted.sha)
        )
          return;
      }
      if (
        !unsent.some((report) => report.waitId === waitId && report.deliveryKey === deliveryKey)
      ) {
        unsent = [
          ...unsent,
          {
            waitId,
            ...(deliveryKey === undefined ? {} : { deliveryKey }),
            ...(signal === undefined || !standingTask ? {} : { signal }),
          },
        ];
        writeEntry();
      }
      if (options?.deferReport !== true) await sendNews();
    },
    waitId: () => standing,
    waitDeclared: (id, options) => {
      if (answered.has(id)) return;
      declarations += 1;
      if (options?.view !== undefined || standing !== id) {
        standingView = options?.view;
        standingTask = options?.view?.kind === "task";
      }
      standing = id;
      pendingReceipt = undefined;
      const time = options?.view?.wakeAt ?? options?.wakeAt;
      if (time !== undefined) {
        const wakeAt = Date.parse(time);
        if (Number.isFinite(wakeAt)) {
          standingWake = { id, at: wakeAt };
          declaredThisTurn = turnRunning ? id : undefined;
        }
      }
      answered.clear();
      if (options?.keepPendingNews !== true) {
        unsent = unsent.filter((report) => report.waitId === id);
      }
      generation += 1;
      writeEntry();
    },
    inputStarted: async (text) => {
      if (carrying === undefined || carrying.text !== text) return;
      if (!turnRunning) {
        carrying = { ...carrying, seen: true };
        return;
      }
      const id = carrying.id;
      carrying = undefined;
      turnCarries = id;
      await tellAnswer("carried", id);
    },
    turnCarried: () => {
      const taken = turnCarries;
      turnCarries = undefined;
      return taken;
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
    settleClosed: async (turn) => {
      if ((await settleTurn(turn)) === undefined) return false;
      armReminder(turn.kind === "refused" ? "" : turn.lastAssistantText, deps.limits.reminderMs);
      return true;
    },
    sessionChanged: () => {
      generation += 1;
      carrying = undefined;
      turnCarries = undefined;
    },
    phaseWake: () => {
      if (armed === undefined || armed.generation !== generation) {
        return { nextReminderAt: null };
      }
      return { nextReminderAt: new Date(armed.at).toISOString() };
    },
  };
}
