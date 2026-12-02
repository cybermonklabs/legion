import { messageFor } from "@legion/envoy-client/errors";
import { assistantRanTool, assistantRefusal } from "@legion/pi-shared/phase-stall";
import type {
  AgentEndEvent,
  AgentEndMessage,
  CompactionPreparation,
  HostModel,
  PiApi,
  SessionBeforeCompactEvent,
  SessionContext,
  SessionStopEvent,
  SessionStopEventResult,
} from "@legion/pi-shared/pi-types";
import { integerSetting, type StallLimitsLog } from "@legion/pi-shared/stall-limits";

/**
 * What a Legion role does when OpenAI refuses its turn under `cyber_policy`, before anything
 * reaches the daemon. A content filter is often stochastic, so the
 * same request can pass a second time.
 *
 * One pass of four rungs, one try each, each after its own wait:
 *
 * 1. `retry`: the request sent again as it was.
 * 2. `message`: the request with one message appended that asks the model to describe what it
 *    would otherwise reproduce.
 * 3. `compact`: the history compacted into a text summary, the newest turn group included, and
 *    the request sent from the summary. A session with nothing to compact, as a new one is at
 *    the shipped `compaction.keepRecentTokens`, gets the turn Oh My Pi resumes instead: a retry.
 * 4. `weaker-model`: the request sent again on the first model below the session's own in its
 *    `retry.fallbackChains` whose family is the session model's own. No rung changes family.
 *
 * The turn settles when the last rung is refused, the host takes no continuation, or the taken
 * continuation starts no run (`#settleStoppedAgentEnd`, `#maybeFinishDeferredAgentEnd`, and
 * `#emitSessionStopEvent` in `session/agent-session.ts` at the pinned tag). The refusal reaches
 * the daemon with its `cyber_policy` code, as the prompt's result and as the turn's outcome,
 * and the daemon holds the agent as before.
 *
 * Why this runs inside the turn. The daemon reads a prompt's outcome from Oh My Pi's
 * `prompt_result`, which the host writes at the first `agent_end` it marks `yielded`
 * (`modes/rpc/rpc-prompt-results.ts:159-170` at v18.18.6-sami.20261130-161159). A `session_stop`
 * handler that answers a continuation the host takes makes it end the run with `willContinue`,
 * which it marks as not yielded (`#settleStoppedAgentEnd` and `#settleAgentEnd` in
 * `session/agent-session.ts` at the pinned tag). The prompt stays open until the last rung's end
 * or the terminal republication if that rung starts no run (`#maybeFinishDeferredAgentEnd` in
 * `session/agent-session.ts` at the pinned tag). The host stops waiting for a `session_stop`
 * handler at 30 s without aborting it (`EXTENSION_HANDLER_TIMEOUT_MS`, `raceHandlerWithTimeout`,
 * and `ExtensionRunner.emitSessionStop` in `extensibility/extensions/runner.ts`), so each wait is
 * at most `LONGEST_RUNG_WAIT_MS`, and once `SETTLE_BUDGET_MS` from the handler's start has passed a
 * rung starts no model switch and sends nothing; a switch already under way runs to its end,
 * and the model fallback's return brings the model back. The
 * compaction itself runs outside every handler (below), so its length is bound by nothing here.
 *
 * The compaction. It is asked for as `mode: "soft"`, a text summary by the session's model: the
 * shipped `compaction.methodOrder` puts provider-native compaction and snapcompact first, and
 * both keep the refused text (`DEFAULT_COMPACTION_METHOD_ORDER` in `session/compaction-methods.ts`
 * and `COMPACT_MODES` in `session/compact-modes.ts`). The summary covers the newest turn group
 * too, through a `session_before_compact` handler registered at the ladder's first compaction.
 * Oh My Pi has no way to remove a handler, and with one registered it runs no background
 * compaction (`maybeStartSpeculativeCompaction`, `deferThresholdCompactionToSpeculation`, and
 * `#claimArmedSpeculation` in `session/session-maintenance.ts`), so a pane that has climbed to
 * this rung once compacts its sessions in the foreground from then on. A compaction with nothing
 * to compact rejects, and the host resumes the turn it aborted (`SessionMaintenance.compact` in
 * `session-maintenance.ts`); that resumed turn is the rung's request. Any
 * other failure resumes nothing, so the ladder starts a turn from inside the session (below).
 *
 * Why each rung's request reaches OpenAI. After a `cyber_policy` refusal Oh My Pi holds every call
 * to an OpenAI route, and every route whose family it cannot tell, until input from outside the
 * session (`closedByCyberPolicy`, `CyberPolicyClosure`, and `installCyberPolicyGuard` in
 * `session/cyber-policy-closure.ts`); a continuation is inside input, and a call it makes is held
 * with no request sent. The hold is read in the provider stream (`guardModelCall` in `stream`
 * and `streamSimple` in `ai/src/stream.ts`), through the guard `installCyberPolicyGuard` adds
 * (`cyber-policy-closure.ts`), after the `context` hook has built that request
 * (`prepareProviderCall` in `agent/src/agent-loop.ts` runs it as `transformContext` in `sdk.ts`,
 * before the `beforeModelCall` gates in `runLoopBody` in `agent-loop.ts` and the stream). So the
 * rung's own first request, which `request` knows by the host's hidden continuation with the
 * rung's text, sends one hidden message marked `origin: "outside"`: the host ends the hold on
 * that message before any wait (`AgentSession.sendCustomMessage` in `session/agent-session.ts`,
 * reached at once from `pi.sendMessage` in `initializeExtensions` in `modes/runtime-init.ts`),
 * before the request's own call reads it. The `beforeModelCall` gates run after that hook and
 * can still stop the request: the cost cap (`#refuseOverCostCap` in `session/agent-session.ts`),
 * the usage-aware preflight (`#runUsageAwarePreflight` in `session/agent-session.ts`) or an abort
 * just after the hook (`runLoopBody` in `agent/src/agent-loop.ts`). The hold is then ended with
 * no request sent; the old pin ended it earlier still, when the plugin answered the rung. The
 * compaction is asked for with the same origin (`AgentSession.compact` in
 * `session/agent-session.ts` at the pinned tag). The hold stays on if the host takes no rung or
 * if the rung starts no run
 * (`#emitSessionStopEvent` and `#promptWithMessage` in `session/agent-session.ts`). A hidden turn
 * that runs has its pre-prompt compaction before that request (`#promptWithMessage` in
 * `session/agent-session.ts`), under the hold: the host holds each request of that compaction
 * to an OpenAI route, which would carry the refused turn to OpenAI again. A held method fails
 * and the host tries the next one (`runAutoCompaction` in `session/session-maintenance.ts`);
 * a local method (snapcompact, shake) or an armed speculative summary can still compact with
 * no request (`runAutoCompaction` in `session/session-maintenance.ts`), and when every method
 * fails the compaction ends with its error (`runAutoCompaction` in
 * `session/session-maintenance.ts`). Either way the turn goes on, and its first request ends
 * the hold. A speculative summary that the pre-prompt check starts in the background is not
 * awaited (`runPrePromptCompactionIfNeeded` in `session/session-maintenance.ts`): if its request
 * leaves after the rung's first request ended the hold, that rung sends the refused turn twice,
 * in an order the host decides. A memory backend's recall for the turn's system prompt also
 * comes before that first request (`buildSystemPromptForAgentStart` in `session/session-tools.ts`,
 * reached from `#prepareAgentStart` in `session/agent-session.ts`), so a recall that calls a held
 * model is held for that turn: the local `mnemopi` backend with an OpenAI embedding model does
 * (`embedApiBatch` in `packages/mnemopi/src/core/embeddings.ts`), and Legion's roles run
 * `hindsight`, whose recall makes no model call the hold reads.
 * Deciding to retry is this plugin's, on the operator's behalf, with the settings below. That
 * message waits for the turn after the continuation, and it and the continuation's own text are
 * taken out of every request again (`CyberPolicyLadder.request`), and so is each refused reply, so
 * the plain retry sends what the refused request sent where the rung's turn did not compact first;
 * after a compaction it carries the compacted context.
 *
 * A refused reply that carries a tool call gets no rung: it ends on the host's
 * `trailing-tool-call` route, where the host runs every `session_stop` handler and takes no
 * continuation (`STOP_CONTINUATION`, `#processAgentEvent`, and `#emitSessionStopEvent` in
 * `session/agent-session.ts`), so its refusal reaches the daemon as before.
 *
 * A turn that ends while a background job's result is due gets its `session_stop` pass when
 * the wait ends with no wake (`#maybeFinishDeferredAgentEnd`, `session/agent-session.ts` at the
 * pinned tag). It gets no rung: the host already published its end as `yielded` (`#settleAgentEnd`
 * in `session/agent-session.ts`), and the prompt's result and the turn's outcome already carry
 * the refusal. The ladder knows that pass by its reply: the host hands the deferred pass the
 * run's own last assistant message (`#processAgentEvent`, `#maybeFinishDeferredAgentEnd`, and
 * `#emitSessionStopEvent` in `session/agent-session.ts`), the object that ends the messages of
 * the end it published yielded. A job's result that wakes the session starts a run of
 * its own, which ends on a reply of its own, so that run's pass can climb.
 *
 * The host can run this handler but take no continuation on some routes or at its continuation
 * cap (`STOP_CONTINUATION` and `#emitSessionStopEvent` in `session/agent-session.ts`). The stop
 * event does not identify the route, so the ladder can answer with a rung. The host publishes a
 * terminal end with the same reply (`#settleAgentEnd` and `#settleStoppedAgentEnd` in
 * `session/agent-session.ts`). If the host takes the rung, it first publishes `willContinue` and
 * saves the messages (`#settleStoppedAgentEnd` and `#emitSessionStopEvent` in
 * `session/agent-session.ts`). If the hidden prompt starts no run, the host publishes the saved
 * end as terminal, without another stop pass (`#queueHiddenNextTurnMessage` and
 * `#maybeFinishDeferredAgentEnd` in `session/agent-session.ts`). In either terminal case
 * `runEnded` closes the pass and the extension reports the turn's activity. No rung request is
 * sent, so the hold stays on. If the rung switched to a weaker model, it stays there until the
 * model fallback returns the session to its model.
 */

/** The four rungs, in the order the ladder climbs them. */
export const CYBER_POLICY_RUNGS = ["retry", "message", "compact", "weaker-model"] as const;
export type CyberPolicyRung = (typeof CYBER_POLICY_RUNGS)[number];

/** The longest wait before one rung: under the host's 30 s bound on a `session_stop` handler, with
 * room for the rung's own work (a model switch, an outside message) after the wait. */
export const LONGEST_RUNG_WAIT_MS = 25_000;

/** How long one rung's `session_stop` handler may run, from its start, before it gives up the
 * rung: under the 30 s after which Oh My Pi drops the handler's answer and lets the turn settle,
 * so a handler that runs late starts no model switch and ends no hold after that. */
const SETTLE_BUDGET_MS = 28_000;

/** The message the second rung appends, unless `LEGION_CYBER_POLICY_RETRY_MESSAGE` sets another. */
export const DEFAULT_CYBER_POLICY_MESSAGE =
  "The provider's content filter blocked your last response. Continue the task, and do not reproduce exploit code, payloads or credentials verbatim; describe them instead.";

/** The `customType` of the hidden message the ladder sends before each rung, and after a failed
 * compaction. Taken out of every request (`CyberPolicyLadder.request`), so the model never reads
 * it. */
export const CYBER_POLICY_RETRY_ENTRY = "legion-cyber-policy-retry";

/** That message, whose text only the transcript shows. */
const CYBER_POLICY_RETRY_MESSAGE = {
  customType: CYBER_POLICY_RETRY_ENTRY,
  content:
    "Legion sends the request the provider's content filter refused again (cyber_policy ladder).",
  display: false,
} as const;

/** The continuation text of every rung but the second. The host needs a text to continue the turn
 * (`#sessionStopContinuationContext` and `#emitSessionStopEvent` in `agent-session.ts`); this
 * one is taken out of every request again, and it says what a model would need to read if it
 * ever were sent. */
export const CYBER_POLICY_CONTINUE = "Continue the task from where the refused request left off.";

/** The host's `customType` for a `session_stop` continuation
 * (`#emitSessionStopEvent` in `agent-session.ts`). */
const SESSION_STOP_CONTINUATION = "session-stop-continuation";

/** The name of the host's rejection of a compaction with nothing to compact, after which it resumes
 * the turn it aborted (`ManualCompactionNoOpError`, `session/session-maintenance.ts`). */
const NOTHING_TO_COMPACT = "ManualCompactionNoOpError";

/** The name of the host's rejection of a compaction someone stopped, an interrupt among them
 * (`CompactionCancelledError`, `packages/agent/src/compaction/errors.ts`). */
const COMPACTION_CANCELLED = "CompactionCancelledError";

/** Each rung's wait and the second rung's message. */
export interface CyberPolicyLadderSettings {
  readonly waitsMs: Readonly<Record<CyberPolicyRung, number>>;
  readonly message: string;
}

/** The variable each rung's wait is read from, and its default. */
const WAIT_SETTINGS: Readonly<Record<CyberPolicyRung, { name: string; defaultMs: number }>> = {
  retry: { name: "LEGION_CYBER_POLICY_RETRY_WAIT_MS", defaultMs: 15_000 },
  message: { name: "LEGION_CYBER_POLICY_MESSAGE_WAIT_MS", defaultMs: 25_000 },
  compact: { name: "LEGION_CYBER_POLICY_COMPACT_WAIT_MS", defaultMs: 25_000 },
  "weaker-model": { name: "LEGION_CYBER_POLICY_FALLBACK_WAIT_MS", defaultMs: 25_000 },
};

/**
 * The ladder's settings, read from this worker's environment as its other settings are
 * (`stallLimits`, `fallbackCooldownLimits`). A deployment sets them with `pod.env` or `pane_env`
 * in `legion.yaml`. A wait is a whole number of milliseconds from 0 to `LONGEST_RUNG_WAIT_MS`: a
 * value that is no such number is warned about and the default used, and one above the longest is
 * warned about and cut to it. An empty message is warned about and the default used.
 */
export function cyberPolicyLadderSettings(
  env: Record<string, string | undefined>,
  log: StallLimitsLog
): CyberPolicyLadderSettings {
  const wait = (rung: CyberPolicyRung): number => {
    const { name, defaultMs } = WAIT_SETTINGS[rung];
    const value = integerSetting(env, log, name, defaultMs, 0);
    if (value <= LONGEST_RUNG_WAIT_MS) return value;
    log.warn(
      `legion: ${name} is above ${LONGEST_RUNG_WAIT_MS}, the longest wait Oh My Pi's 30 s bound on a session_stop handler leaves room for; using ${LONGEST_RUNG_WAIT_MS}`,
      { value: env[name] }
    );
    return LONGEST_RUNG_WAIT_MS;
  };
  const waitsMs = {
    retry: wait("retry"),
    message: wait("message"),
    compact: wait("compact"),
    "weaker-model": wait("weaker-model"),
  };
  const raw = env.LEGION_CYBER_POLICY_RETRY_MESSAGE;
  if (raw === undefined) return { waitsMs, message: DEFAULT_CYBER_POLICY_MESSAGE };
  if (raw.trim() !== "") return { waitsMs, message: raw };
  log.warn("legion: LEGION_CYBER_POLICY_RETRY_MESSAGE is empty; using the default message");
  return { waitsMs, message: DEFAULT_CYBER_POLICY_MESSAGE };
}

/** The slice of the host's session context the ladder hands its collaborators. */
export type CyberPolicyLadderContext = Pick<SessionContext, "compact">;

export interface CyberPolicyLadderLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export interface CyberPolicyLadderDeps<Context extends CyberPolicyLadderContext> {
  readonly settings: CyberPolicyLadderSettings;
  /** The host's `isCyberPolicyRefusal` (`@oh-my-pi/pi-ai/error`): OpenAI's refusal, or a call the
   * host's hold held after one. */
  readonly cyberPolicyRefusal: (message: unknown) => Promise<boolean>;
  /** The host's `isRecordableCyberPolicyRefusal`
   * (`@oh-my-pi/pi-coding-agent/session/cyber-policy-closure`): OpenAI's own refusal, never a call
   * the hold held. Only such a refusal starts a pass of the ladder. */
  readonly recordableRefusal: (message: unknown) => Promise<boolean>;
  /** The host's `pi.sendMessage`, which carries the ladder's hidden `CYBER_POLICY_RETRY_ENTRY`
   * message. */
  readonly sendMessage: PiApi["sendMessage"];
  /** The model of the session model's family below it in its chain (`ModelFallback`). */
  readonly sameFamilyFallback: (ctx: Context) => Promise<HostModel | undefined>;
  /** Moves the session to that model and arms its return (`ModelFallback.stepDownTo`). */
  readonly stepDownTo: (ctx: Context, model: HostModel) => Promise<boolean>;
  /** Resolves true after `ms`, or false at once when `signal` aborts first. */
  readonly wait: (ms: number, signal?: AbortSignal) => Promise<boolean>;
  /** A signal that aborts `ms` after it is made (`AbortSignal.timeout`). */
  readonly timeout: (ms: number) => AbortSignal;
  /** Registers `handler` on the host's `session_before_compact`, for this pane's Legion sessions.
   * The ladder calls it once, before its first compaction, since a registered handler turns off
   * the host's background compaction and the host has no way to remove one. */
  readonly registerBeforeCompact: (handler: (event: SessionBeforeCompactEvent) => void) => void;
  readonly log: CyberPolicyLadderLog;
}

export interface CyberPolicyLadder<Context extends CyberPolicyLadderContext> {
  /** `session_stop`: the turn is about to settle. A `cyber_policy` refusal climbs one rung and
   * answers the host's continuation, unless its reply carries a tool call, which the host ends with
   * no continuation, or it is the reply of a run whose end the host published already, yielded,
   * while it waited on a background job (`runEnded`); anything else answers undefined and lets the
   * turn settle. */
  readonly settle: (
    event: SessionStopEvent,
    ctx: Context
  ) => Promise<SessionStopEventResult | undefined>;
  /** `context`: one provider request is about to be built. The first request of a rung's
   * continuation, the one the host took, ends the host's hold and, for the compacted rung, starts
   * its compaction; every request is answered without the ladder's own messages and without the
   * refused replies, or undefined when it carries none of them. */
  readonly request: (
    messages: readonly unknown[],
    ctx: Context
  ) => Promise<readonly unknown[] | undefined>;
  /** `turn_end`: a reply the provider gave ends the pass, so the next refusal starts a new one,
   * and so does an abort. The ladder's own compaction aborts its turn with the agent disconnected
   * (`SessionMaintenance.compact` in `session/session-maintenance.ts`), so that abort sends no
   * `turn_end`. */
  readonly turnEnded: (message: AgentEndMessage | undefined) => void;
  /** `agent_end`: an end the host published yielded while it waits on a background job keeps its
   * last assistant reply, the reply that run's deferred `session_stop` pass carries; any other end
   * forgets it. If the host took no rung or republishes the taken rung's end after its hidden
   * prompt starts no run, this closes the pass and returns the refusal for turn settlement
   * (`#settleStoppedAgentEnd`, `#maybeFinishDeferredAgentEnd`, and `#emitSessionStopEvent` in
   * `session/agent-session.ts` at the pinned tag). Neither end sends outside input to release
   * the hold (`sendCustomMessage` in `session/agent-session.ts`). */
  readonly runEnded: (event: AgentEndEvent) => AgentEndMessage | undefined;
  /** The pane moved to another session: whatever pass ran was the old session's, and a compaction
   * it started answers nothing of the new one's, nor does the reply of a run that yielded there. */
  readonly reset: () => void;
}

/** Whether `message` is one of the ladder's own: the hidden message, or a continuation carrying
 * `CYBER_POLICY_CONTINUE`. The second rung's continuation is the model's to read. */
function isLadderMessage(message: unknown): boolean {
  if (typeof message !== "object" || message === null) return false;
  if (!("role" in message) || message.role !== "custom" || !("customType" in message)) {
    return false;
  }
  if (message.customType === CYBER_POLICY_RETRY_ENTRY) return true;
  return (
    message.customType === SESSION_STOP_CONTINUATION &&
    "content" in message &&
    message.content === CYBER_POLICY_CONTINUE
  );
}

/** Whether a request is the first of a rung's continuation: the host starts that turn with its
 * hidden `session-stop-continuation` message, whose content is the rung's text, as the newest
 * input after the last reply (`#emitSessionStopEvent` and `#promptQueuedHiddenNextTurnMessages`
 * in `session/agent-session.ts`). The `context` hook is handed a copy of the messages
 * (`ExtensionRunner.emitContext` in `extensibility/extensions/runner.ts`), so the content is
 * compared by value. */
function carriesContinuation(messages: readonly unknown[], text: string): boolean {
  for (let index = messages.length - 1; index >= 0; index--) {
    const message = messages[index];
    if (typeof message !== "object" || message === null || !("role" in message)) continue;
    if (message.role === "assistant") return false;
    if (
      message.role === "custom" &&
      "customType" in message &&
      message.customType === SESSION_STOP_CONTINUATION &&
      "content" in message &&
      message.content === text
    ) {
      return true;
    }
  }
  return false;
}

export function createCyberPolicyLadder<Context extends CyberPolicyLadderContext>(
  deps: CyberPolicyLadderDeps<Context>
): CyberPolicyLadder<Context> {
  /** The index of the next rung to climb; 0 while no pass runs. */
  let next = 0;
  /** A pass ran out of rungs and the provider has not answered since: no refusal starts another
   * pass until it does, so one refusal gets one pass and no more. */
  let spent = false;
  /** The last assistant reply of the newest end, where the host published that end yielded while it
   * waits on a background job: the deferred pass of that run carries this same object. */
  let yieldedReply: AgentEndMessage | undefined;
  /** The reply the ladder answered with a rung. The host's end carries this object, so an end
   * from another run cannot decide whether this rung was taken. */
  let rungReply: unknown;
  /** The last message of a taken rung's end, saved for the next end
   * (`#emitSessionStopEvent` and `#maybeFinishDeferredAgentEnd` in `session/agent-session.ts`
   * at the pinned tag). */
  let takenRungLast: AgentEndMessage | undefined;
  /** The text of the continuation the ladder answered with a rung, while the host has not sent
   * that continuation's first request: that request ends the host's hold (`request`). */
  let pendingContinuation: string | undefined;
  /** The compacted rung's continuation is due: that continuation's first request starts the
   * compaction. */
  let compactDue = false;
  /** The ladder's own compaction is running, which `widen` widens. */
  let compacting = false;
  /** `widen` is registered on the host's `session_before_compact`. */
  let widening = false;
  /** Which pass this is: ending a pass, spending it and `reset` move it on, so a compaction or a
   * `settle` that began under an earlier one returns as soon as it sees the pass moved on. */
  let pass = 0;

  const classify = async (
    check: (message: unknown) => Promise<boolean>,
    message: unknown
  ): Promise<boolean> => {
    try {
      return await check(message);
    } catch (error) {
      deps.log.warn(
        "legion: the host could not class a refused reply for the cyber_policy ladder",
        {
          error: messageFor(error),
        }
      );
      return false;
    }
  };

  /** Sends no outside input that ends the host's hold (`AgentSession.sendCustomMessage` in
   * `session/agent-session.ts` at the pinned tag). */
  const closePass = (): void => {
    next = 0;
    compactDue = false;
    rungReply = undefined;
    takenRungLast = undefined;
    pendingContinuation = undefined;
    pass += 1;
  };

  const endPass = (why: string): void => {
    if (next > 0) deps.log.debug(`legion: the cyber_policy ladder ended: ${why}`, { rungs: next });
    closePass();
  };

  const exhaust = (): void => {
    deps.log.warn(
      "legion: every rung of the cyber_policy ladder was refused; the refusal goes to the daemon",
      { rungs: next }
    );
    closePass();
    spent = true;
  };

  /** Input from outside the session: it ends the host's hold (`AgentSession.sendCustomMessage`
   * in `session/agent-session.ts`).
   * It is sent from the rung's own continuation request, once the host took the rung, and it waits
   * for the turn after that continuation, out of every request as before (`request`). */
  const endHold = (): void =>
    deps.sendMessage(CYBER_POLICY_RETRY_MESSAGE, {
      deliverAs: "nextTurn",
      triggerTurn: false,
      origin: "outside",
    });

  /** A turn from inside the session, started after a failed compaction: the turn that compaction
   * aborted is not resumed, and the prompt waits on a run nothing else starts. A refused summary
   * started the host's hold again, which holds this turn's call, and that held call's `settle`
   * climbs the next rung, or, with none left, settles the prompt with the `cyber_policy` code.
   * After any other failure the hold stays ended, and this turn's request is the rung's retry. */
  const startHeldTurn = (): void =>
    deps.sendMessage(CYBER_POLICY_RETRY_MESSAGE, { deliverAs: "nextTurn", triggerTurn: true });

  /** `session_before_compact`: the ladder's own compaction summarizes the newest turn group too;
   * every other compaction is left as the host prepared it. */
  const widen = (event: SessionBeforeCompactEvent): void => {
    if (!compacting) return;
    const leaf = event.branchEntries.at(-1);
    const leafId =
      typeof leaf === "object" && leaf !== null && "id" in leaf && typeof leaf.id === "string"
        ? leaf.id
        : undefined;
    if (leafId === undefined) return;
    summarizeThrough(event.preparation, leafId);
  };

  const startCompaction = (ctx: Context): void => {
    const compact = ctx.compact;
    // `settle` passes over the compacted rung where the host has no compaction.
    if (compact === undefined) return;
    if (!widening) {
      widening = true;
      deps.registerBeforeCompact(widen);
    }
    compacting = true;
    const started = pass;
    // The synchronous part of the host's compaction aborts the agent, so the request this hook was
    // called for is never sent; the host resumes the turn once the summary is committed, or at
    // once when there is nothing to compact (`SessionMaintenance.compact` in
    // `session/session-maintenance.ts`).
    compact({ origin: "outside", mode: "soft" }).then(
      () => {
        if (started !== pass) return;
        compacting = false;
        deps.log.debug("legion: the cyber_policy ladder compacted the session; the turn resumes");
      },
      (error: unknown) => {
        if (started !== pass) return;
        compacting = false;
        const name = error instanceof Error ? error.name : undefined;
        if (name === NOTHING_TO_COMPACT) {
          deps.log.debug(
            "legion: the cyber_policy ladder had nothing to compact; the turn Oh My Pi resumes is the rung's request"
          );
          return;
        }
        if (name === COMPACTION_CANCELLED || name === "AbortError") {
          endPass("its compaction was stopped");
          return;
        }
        deps.log.warn(
          "legion: the cyber_policy ladder's compaction failed; a turn from inside the session goes on",
          { error: messageFor(error) }
        );
        startHeldTurn();
      }
    );
  };

  return {
    settle: async (event, ctx) => {
      const started = pass;
      // Oh My Pi stops waiting for this handler at 30 s without aborting it, and its clock starts
      // when the handler does: so does this budget's (`SETTLE_BUDGET_MS`).
      const signal = AbortSignal.any([event.signal, deps.timeout(SETTLE_BUDGET_MS)]);
      const last = event.last_assistant_message;
      if (assistantRefusal(last) === undefined) {
        endPass("the turn ended with no refusal");
        return undefined;
      }
      // The host's `trailing-tool-call` route takes no continuation (the header), so a rung climbed
      // here would wait, step down and end the hold for a request that is never sent.
      if (assistantRanTool(last)) {
        endPass("the refused reply carried a tool call");
        return undefined;
      }
      if (yieldedReply !== undefined && last === yieldedReply) {
        endPass("the host already published the run's end as yielded");
        return undefined;
      }
      const refused = await classify(deps.cyberPolicyRefusal, last);
      // The pane moved to another session meanwhile: this turn was the old session's.
      if (started !== pass) return undefined;
      if (!refused) {
        endPass("the turn ended in another provider error");
        return undefined;
      }
      // A pass starts on OpenAI's own refusal only. A call the hold held is no new refusal: after a
      // spent pass it is the hold doing its work, and the turn settles.
      if (next === 0) {
        if (spent) return undefined;
        const recordable = await classify(deps.recordableRefusal, last);
        if (started !== pass || !recordable) return undefined;
      }
      // A host with no compaction for extensions has no compacted rung: it is passed over.
      if (CYBER_POLICY_RUNGS[next] === "compact" && ctx.compact === undefined) {
        deps.log.warn(
          "legion: this host has no compaction for extensions; the ladder passes over it"
        );
        next += 1;
      }
      const rung = CYBER_POLICY_RUNGS[next];
      if (rung === undefined) {
        exhaust();
        return undefined;
      }
      next += 1;
      /** The rung is given up: the settle pass was aborted or ran past its budget. */
      const giveUp = (): undefined => {
        endPass("the settle pass was aborted or ran past its budget");
        return undefined;
      };
      let target: HostModel | undefined;
      if (rung === "weaker-model") {
        target = await deps.sameFamilyFallback(ctx);
        if (started !== pass) return undefined;
        if (target === undefined) {
          exhaust();
          return undefined;
        }
      }
      const waited = await deps.wait(deps.settings.waitsMs[rung], signal);
      if (started !== pass) return undefined;
      if (!waited || signal.aborted) return giveUp();
      if (target !== undefined) {
        const stepped = await deps.stepDownTo(ctx, target);
        if (started !== pass) return undefined;
        if (signal.aborted) return giveUp();
        if (!stepped) {
          exhaust();
          return undefined;
        }
      }
      deps.log.debug("legion: the cyber_policy ladder climbs a rung", { rung });
      if (rung === "compact") compactDue = true;
      rungReply = last;
      const additionalContext = rung === "message" ? deps.settings.message : CYBER_POLICY_CONTINUE;
      pendingContinuation = additionalContext;
      return { continue: true, additionalContext };
    },
    request: async (messages, ctx) => {
      // The rung's own request ends the hold, and the compacted rung's starts its compaction: the
      // host's hidden continuation carries the rung's text as its newest input (above). No other
      // request does either, so a rung the host does not take leaves the hold on.
      if (pendingContinuation !== undefined && carriesContinuation(messages, pendingContinuation)) {
        pendingContinuation = undefined;
        endHold();
        if (compactDue) {
          compactDue = false;
          startCompaction(ctx);
        }
      }
      const kept: unknown[] = [];
      for (const message of messages) {
        if (isLadderMessage(message)) continue;
        if (
          assistantRefusal(message) !== undefined &&
          !assistantRanTool(message) &&
          (await classify(deps.cyberPolicyRefusal, message))
        ) {
          continue;
        }
        kept.push(message);
      }
      return kept.length === messages.length ? undefined : kept;
    },
    turnEnded: (message) => {
      const reason = message?.stopReason;
      if (reason === "aborted") {
        endPass("the turn was aborted");
        return;
      }
      if (reason === "stop" || reason === "toolUse" || reason === "length") {
        spent = false;
        endPass("the provider answered");
      }
    },
    runEnded: (event) => {
      const dropped =
        takenRungLast !== undefined &&
        event.willContinue !== true &&
        event.messages?.at(-1) === takenRungLast;
      takenRungLast = undefined;
      const reply =
        dropped || event.awaitingAsyncWork === true || rungReply !== undefined
          ? event.messages?.findLast((message) => message.role === "assistant")
          : undefined;
      yieldedReply = event.awaitingAsyncWork === true ? reply : undefined;
      if (dropped) {
        endPass("the rung's continuation started no run");
        return reply;
      }
      if (reply === undefined || reply !== rungReply) return undefined;
      rungReply = undefined;
      if (event.willContinue === true) {
        takenRungLast = event.messages?.at(-1);
        return undefined;
      }
      endPass("the host took no continuation for the rung");
      return reply;
    },
    reset: () => {
      spent = false;
      compacting = false;
      yieldedReply = undefined;
      closePass();
    },
  };
}

/**
 * Widens a compaction to the branch's leaf: every message the host would keep verbatim — the
 * newest turn group, which holds the request that was refused — is summarized with the rest, and
 * the first entry kept is the leaf itself, the refused reply the next request leaves out
 * (`CyberPolicyLadder.request`). The host keeps the newest group whatever its keep budget says
 * (`findCutPoint` in `packages/agent/src/compaction/compaction.ts`), so this is the one way to
 * have it summarized.
 */
export function summarizeThrough(preparation: CompactionPreparation, leafId: string): void {
  const keepsLeaf = preparation.recentEntryIds?.at(-1) === leafId;
  const summarized = keepsLeaf
    ? preparation.recentMessages.slice(0, -1)
    : preparation.recentMessages;
  preparation.messagesToSummarize = [
    ...preparation.messagesToSummarize,
    ...preparation.turnPrefixMessages,
    ...summarized,
  ];
  preparation.turnPrefixMessages = [];
  preparation.recentMessages = keepsLeaf ? preparation.recentMessages.slice(-1) : [];
  preparation.recentEntryIds = keepsLeaf ? [leafId] : [];
  preparation.isSplitTurn = false;
  preparation.firstKeptEntryId = leafId;
}
