import { messageFor } from "@legion/envoy-client/errors";
import { type LegionDaemonClient, retryWhileDaemonRestarts } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import { assistantRanTool, assistantRefusal } from "@legion/pi-shared/phase-stall";
import type { AgentEndEvent, AgentEndMessage, InputEvent } from "@legion/pi-shared/pi-types";
import { lastAssistantMessage } from "@legion/pi-shared/provider-refusal";
import { createRunEnds, turnGoesOn } from "./turn-end";

/**
 * The Oh My Pi half of the turn-outcome report (INFRA-714). Every turn this pane ends — one the
 * model answered, and one the provider refused — is reported to the daemon over HTTP, under a
 * sequence this plugin counts itself. The daemon derives the claim's run of refused turns from
 * the reports and answers each report with it, which this plugin logs; the run fails no claim
 * and decides nothing (dispatch://INFRA-4508): a retry of the claim resumes its recorded session
 * whatever the run, unless the retry asks for a new one (`freshSession`,
 * `packages/daemon/internal/supervise/turnoutcome.go`).
 *
 * A run sends one report at most. When a background wait ends without a wake or a scheduled
 * continuation is dropped, the pinned host can publish the same run's end again (`createRunEnds`).
 * The republished end takes a sequence number and sends a report only if the first end sent none:
 * a refusal the host went on from.
 *
 * A run with no assistant reply of its own (`createRunEnds`) reports as clean, unless Oh My Pi
 * ended it before its first provider request with recorded input or an unanswered tool call. Its
 * router, cost cap or `--max-time` deadline can stop a run before that request
 * (`packages/agent/src/agent-loop.ts:1692-1696, 1817-1847, 2159-2218` at the pinned tag).
 * Reporting such a stop clean ended the daemon's run of provider errors, so the daemon sent the
 * task again with no notice at six. This plugin reports it refused: a terminal end with work owed,
 * no reply of its own, no provider request since its `agent_start` (`before_provider_request`),
 * and no abort. The host gives an abort's end neither
 * a `session_stop` pass nor a wait on a background job (`AgentSession.#settleStoppedAgentEnd` and
 * `#emitSessionStopEvent`, `agent-session.ts:8999-9013, 9130-9138` there), so an end with either
 * is no abort's. Its message is this plugin's own (`STOPPED_BEFORE_REQUEST`) and it
 * carries no code: the pinned host gives an extension no stop of its router (the stop stays on
 * the agent's own `agent_end`, and `#emitAgentEndNotification`, `:8990-8997`, sends no `stop`).
 * The daemon reads the stop's class from the result of its own prompt, which carries the stop's
 * code. The transcript of a run with no reply can still contain an earlier refusal, which must not
 * give this run that refusal's code or status.
 *
 * A run with nothing to answer is no refusal, and reports clean. The pinned host sends no request
 * for a run whose context, once it took its input, closes on an assistant reply with no tool call
 * left to answer, or holds nothing (`firstTurnOwed` and `owesModelCall` in `agent-loop.ts` at the
 * pinned tag). A deadline that stops a queue continuation while adopted input is outside the
 * queues also reports clean: the extension's end carries no stop code, and the host restores the
 * batch to the queue rather than losing it. Legion does not set an Agent deadline by convention,
 * not enforcement. A launch that adds `--max-time` must first expose the stop code to extensions.
 * The context's tail distinguishes input already recorded and unanswered tool calls (`owed`).
 *
 * A refused turn's report carries the HTTP status the provider answered, where the host recorded
 * one (`errorStatus` on the assistant message that ended the turn, the field the host's own
 * `prompt_result` takes its `httpStatus` from), and the report of a turn that ran no prompt of the
 * daemon's says so (`unprompted`). Such a turn — a phase reminder this plugin starts itself with
 * `pi.sendMessage`, an Envoy message, a background job's result — has no prompt result, so the
 * daemon judges it from this report alone, as it judges a prompted turn from that prompt's result,
 * when the report is new to the claim's window of reports and of the claim's current launch
 * (`turnOutcome` in `packages/daemon/internal/supervise/turnoutcome.go`): a refusal whose
 * status cannot clear, and that the host does not class as OpenAI's cyber-policy refusal, fails the
 * claim, and any other refusal counts in the claim's run of provider-error turns, unless the clean
 * report of a later turn reached the daemon first. No status is ever read out of the refusal's
 * words.
 *
 * A refused turn the host classes as OpenAI's cyber-policy refusal carries `code: "cyber_policy"`.
 * The class is the host's own: its `isCyberPolicyRefusal` (`@oh-my-pi/pi-ai/error`), handed the
 * assistant message that ended the turn, as the host hands it the same message to set a
 * `prompt_result`'s `code`; this plugin reads none of the provider's words itself. The class wins
 * over the status, which says nothing the daemon can act on there: a gateway relays the refusal
 * as a 503 or a 400. The daemon fails nothing for that class, whatever the status: the refusal
 * ends only the request it answers, whose own fallback walk passes over the other OpenAI routes,
 * and Oh My Pi keeps nothing of it for a later request (`RefusalWalk`,
 * `packages/ai/src/refusal-walk.ts` at the pinned tag), so the claim stays live in the same
 * session, and the daemon judges the turn as it judges every other refusal that can clear, above
 * (`codeCyberPolicy` and `classifyProviderError` in
 * `packages/daemon/internal/supervise/providererror.go`, over the
 * `cyber_policy` rule of `packages/daemon/internal/fault/provider.go`). A prompt's turn carries the
 * class too, and the daemon reads it there not at all: that prompt's result carries the same
 * class, and the daemon sends that prompt's task to the same session again on its provider-error
 * ladder. A host that cannot class the refusal (`classify` below: a build without the classifier)
 * reports it with no code, and the daemon then judges it by its status alone, as any other
 * refusal: an uncoded 400 fails the claim.
 *
 * Which turns a prompt ran is read the way the host decides which run a `prompt_result` reports
 * (`RpcPromptResults`, `packages/coding-agent/src/modes/rpc/rpc-prompt-results.ts:234-239` at the
 * pinned tag): a prompt the daemon sent arrives as `input` with `source: "rpc"` — the daemon is
 * this pane's one RPC client — and its result reports the first run that starts after it, up to
 * the first end the host does not go on from itself (`turnGoesOn`, the host's own "yielded"),
 * whatever message waits to run next. Every report from that run's start to that end is a
 * prompted one, which the result alone judges, whichever of the two reaches the daemon first; a
 * run a waiting message starts after that end, an Envoy steer among them, is no prompt's, and its
 * report goes as unprompted. This reading can part from the host's in two windows. A prompt the
 * host refused as busy after its `input` leaves the next run taken for that prompt's: that report
 * goes as prompted, so the turn goes uncounted rather than counted twice. A run that starts
 * between Oh My Pi accepting a prompt and emitting its `input` is reported unprompted, and is also
 * judged by the prompt's result; where the prompt's result reports that run, the late `input`
 * leaves the run after it read as prompted, and that run goes unjudged.
 *
 * The count is this producer's alone. It is not the daemon's turn ordinal and not
 * `supervise.StreamTurnEnd`'s: two counters would drift the moment one of them missed an end, and
 * only one of them can own the number a report is keyed by. It starts at 1 within a claim's
 * launch generation, which a pane holds for its whole life, and is taken before the report is
 * sent, so reports that overlap keep the order their turns ended in whatever order they arrive —
 * the daemon keys each outcome by `(generation, sequence)` and derives the trailing run of
 * refusals afresh, so a late report lands in its own place and nothing is ever recounted.
 *
 * Claude Code's half of the same report is `packages/daemon/internal/claudebridge`: neither half
 * is a shimwire frame, because a plugin cannot put one on the shim stream and `shimwire.AgentEnd`
 * carries the whole chunked transcript.
 */

/** The message of a run Oh My Pi ended before its first provider request with no reply of its
 * own, in this plugin's own words: the pinned host gives an extension neither the stop's code nor
 * its text. */
export const STOPPED_BEFORE_REQUEST =
  "Oh My Pi ended this run with no reply and sent no provider request for it";

export interface TurnOutcomeLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export interface TurnOutcomeReporterDeps {
  /** The pane's daemon client, built lazily by the entry that owns it. */
  readonly daemon: () => LegionDaemonClient;
  /** The claim the session with that id registered, or undefined: a session before its
   * registration, the controller, a person's own pane, and a `task` subagent, which loads an
   * instance of its own and registers nothing. */
  readonly claim: (sessionID: string) => ClaimCapability | undefined;
  readonly log: TurnOutcomeLog;
  /** The host's own cyber-policy classifier (`isCyberPolicyRefusal` of `@oh-my-pi/pi-ai/error`),
   * asked about the assistant message that ended a refused turn. The entry reads the host's module
   * lazily, so the answer is a promise, and a failure to read it is this reporter's to absorb. */
  readonly cyberPolicyRefusal: (message: unknown) => Promise<boolean>;
  /** Takes the delivery id of the answered task the turn carried, as the phase reminder saw it
   * start or join it (`PhaseReminder.turnCarried`), or undefined. The reporter takes it once, at
   * the turn's settled end, so a retried or fallback run of the same turn, whose own start comes
   * before the end it retries, still reports it; a run of no prompt of the daemon's names it
   * (`carried`), so a refusal of that turn alone takes the task back. */
  readonly carried?: () => string | undefined;
}

export interface TurnOutcomeReporter {
  /** Input is about to run in the session (`input`): one with `source: "rpc"` is a prompt the
   * daemon sent, whose result reports the next run to start. */
  readonly inputArrived: (sessionID: string, event: InputEvent) => void;
  /** A run started in the session (`agent_start`). */
  readonly runStarted: (sessionID: string) => void;
  /** The host's `session_stop` pass tells whether the run produced a reply of its own. The host
   * runs no pass for an abort. */
  readonly stopPassed: (sessionID: string, lastAssistantMessage: unknown) => void;
  /** A provider request of the session is about to go out (`before_provider_request`): the run
   * going now sent one. */
  readonly requestSent: (sessionID: string) => void;
  /**
   * Reports the turn that `agent_end` just ended, for the claim the session holds. Never rejects:
   * Oh My Pi does not await an `agent_end` handler, so a rejection here would be an unhandled one,
   * and nothing of the turn waits on the report either way.
   */
  readonly report: (sessionID: string, event: AgentEndEvent) => Promise<void>;
  /**
   * The reply of the run whose end `report` read last, as that report read it, and set before its
   * first await, so it can be read as soon as `report` has returned its promise: undefined for an
   * end that `createRunEnds` tells as `"no-reply"`, the end of a run that appended no reply of its
   * own, which carries an earlier run's. A republished end the report skips leaves the reply of
   * the end it repeats. The phase reminder's settle at an end that no `session_stop` pass
   * reported reads it (`endClosedTurn` in `extensions/legion.ts`).
   */
  readonly runReply: () => AgentEndMessage | undefined;
}

export function createTurnOutcomeReporter(deps: TurnOutcomeReporterDeps): TurnOutcomeReporter {
  /** The generation the sequence below counts within, and the last number it gave out. */
  let counting: number | undefined;
  let sequence = 0;
  /** A prompt the daemon sent has arrived and no run has started since: the next run is its. */
  let promptOwed = false;
  /** The run going now is a prompt's, up to the end that prompt's result reports. */
  let prompted = false;
  /** The claim's runs' ends, which tell an end the host publishes again (`./turn-end`). */
  const runEnds = createRunEnds();
  /** Whether the run whose end came last has its outcome reported (sent, or under way): the host's
   * republish of that end then sends none. A refused end the host goes on from reports nothing, so
   * its republish reports the run. */
  let lastRunReported = false;
  /** The reply of the run whose end came last, as `runReply` gives it. */
  let lastReply: AgentEndMessage | undefined;
  /** Whether the run going now sent a provider request since its `agent_start`. */
  let requested = false;
  /** Whether a `session_stop` pass came since the last run's start or end. */
  let passed = false;
  /** Whether the host classes `message`, the last of a refused turn, as OpenAI's cyber-policy
   * refusal. A host that cannot answer — its module unread, a pin without the classifier — classes
   * it as none: the turn is still reported, with no code, and the pane says why. */
  const classify = async (message: unknown): Promise<boolean> => {
    try {
      return await deps.cyberPolicyRefusal(message);
    } catch (error) {
      deps.log.warn(
        "legion: the host could not class a refused turn; it is reported with no code",
        {
          error: messageFor(error),
        }
      );
      return false;
    }
  };

  return {
    inputArrived: (sessionID, event) => {
      if (deps.claim(sessionID) === undefined) return;
      if (event.source === "rpc") promptOwed = true;
    },
    runStarted: (sessionID) => {
      if (deps.claim(sessionID) === undefined) return;
      runEnds.started();
      requested = false;
      passed = false;
      if (promptOwed) {
        prompted = true;
        promptOwed = false;
      }
    },
    stopPassed: (sessionID, lastAssistantMessage) => {
      if (deps.claim(sessionID) === undefined) return;
      runEnds.stopPassed(lastAssistantMessage);
      passed = true;
    },
    requestSent: (sessionID) => {
      if (deps.claim(sessionID) === undefined) return;
      requested = true;
    },
    report: async (sessionID, event) => {
      const claim = deps.claim(sessionID);
      if (claim === undefined) return;
      const end = runEnds.ended(event);
      const passCame = passed;
      passed = false;
      const goesOn = turnGoesOn(event);
      const unprompted = !prompted;
      // Taken at the turn's settled end alone, before any await: a run the host goes on from is
      // no end of the turn, and the retry's own start comes before it. A prompted turn's is taken
      // too, so it names no later turn, and reported by none.
      const taken = goesOn ? undefined : deps.carried?.();
      const carried = unprompted ? taken : undefined;
      // Even a skipped terminal end closes the prompt. The next run belongs to no prompt
      // unless another one arrived.
      if (!goesOn) prompted = false;
      if (end === "republished" && lastRunReported) {
        deps.log.debug("legion: skipped a republished turn end", { issue: claim.issue });
        return;
      }
      const last = end === "no-reply" ? undefined : lastAssistantMessage(event);
      lastReply = last;
      // A run Oh My Pi ended before its first provider request, with no reply of its own and no
      // abort (an abort's end has neither a pass nor a wait on a background job): refused, in this
      // plugin's words, since its end names no stop (the header above).
      // Conservatively count a toolUse stop without a call block, and a Cursor exec-resolved block
      // that the host would not run again. An end with no messages read is also taken as owing one.
      const tail = event.messages?.at(-1);
      const stopWithToolCall = tail?.stopReason === "stop" && assistantRanTool(tail);
      const owed =
        event.messages === undefined ||
        (tail !== undefined &&
          (tail.role !== "assistant" || tail.stopReason === "toolUse" || stopWithToolCall));
      const stoppedBeforeRequest =
        last === undefined &&
        !goesOn &&
        !requested &&
        owed &&
        (passCame || event.awaitingAsyncWork === true);
      const refusal = stoppedBeforeRequest ? STOPPED_BEFORE_REQUEST : assistantRefusal(last);
      // A refusal Oh My Pi goes on from ends no turn (`turnGoesOn`): the host has already scheduled
      // a retry or the next model of its fallback chain, and the end of that attempt is the turn's
      // end, reported in its turn. Counted, each fallback step was one more refused turn of the run
      // (dispatch://INFRA-4508). An end that waits only on a background job's result has settled,
      // so it is reported; so is an answered end the host goes on from, which ends the run of
      // refusals before it.
      lastRunReported = refusal === undefined || !goesOn;
      if (!lastRunReported) return;
      // Taken before the first await, so two turns can never take the same number nor take them
      // out of the order they ended in. A generation this producer has not counted within starts
      // the count again, as a fresh launch's does.
      if (claim.generation !== counting) {
        counting = claim.generation;
        sequence = 0;
      }
      sequence += 1;
      // The number this report owns: `sequence` moves on as the next turn ends, and the lines
      // below are written after an await.
      const mine = sequence;
      // The status the host recorded on the refused message, and none for a number that is no
      // HTTP status: the contract admits 100 to 599 alone (`LegionTurnOutcomeRequest`), and the
      // daemon takes any other number as no status.
      const recorded = refusal === undefined ? undefined : last?.errorStatus;
      const status =
        typeof recorded === "number" &&
        Number.isInteger(recorded) &&
        recorded >= 100 &&
        recorded <= 599
          ? recorded
          : undefined;
      // The host's class of the refusal, read after the number is taken: the classifier may wait
      // on the host's module, and the turns' order is fixed above.
      const cyberPolicy = refusal !== undefined && last !== undefined && (await classify(last));
      const request = {
        claimToken: claim.claimToken,
        sessionId: claim.sessionID,
        secret: claim.secret,
        generation: claim.generation,
        sequence: mine,
        outcome: refusal === undefined ? ("clean" as const) : ("refused" as const),
        ...(refusal === undefined ? {} : { message: refusal }),
        ...(status === undefined ? {} : { httpStatus: status }),
        ...(unprompted ? { unprompted: true } : {}),
        ...(cyberPolicy ? { code: "cyber_policy" as const } : {}),
        ...(carried === undefined ? {} : { carried }),
      };
      try {
        // A send that fails on nothing but a restarting daemon is retried until it lands: the
        // daemon stores one outcome per `(generation, sequence)`, so a repeat of this report
        // writes the same cell and changes no count, and a turn that goes unreported is a turn
        // the daemon counts neither way — a refusal silently dropped is a run of refusals that
        // comes up short. A refusal the daemon itself gives is not retried: it is warned about
        // once and the turn goes uncounted. A retired-claim refusal is the exception: the client
        // answers undefined because the claim ended before this report arrived.
        const outcome = await retryWhileDaemonRestarts("claims/turn-outcome", () =>
          deps.daemon().turnOutcome(request)
        );
        if (outcome === undefined) return;
        deps.log.debug("legion: reported a turn's outcome", {
          issue: claim.issue,
          role: claim.role,
          sequence: mine,
          outcome: request.outcome,
          httpStatus: status,
          code: request.code,
          unprompted,
          refusedRun: outcome.refusedRun,
          failed: outcome.failed,
        });
      } catch (error) {
        deps.log.warn("legion: a turn's outcome did not reach the daemon", {
          issue: claim.issue,
          role: claim.role,
          sequence: mine,
          outcome: request.outcome,
          error: messageFor(error),
        });
      }
    },
    runReply: () => lastReply,
  };
}
