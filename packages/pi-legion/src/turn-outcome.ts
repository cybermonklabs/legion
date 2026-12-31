import { messageFor } from "@legion/envoy-client/errors";
import { type LegionDaemonClient, retryWhileDaemonRestarts } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import { assistantRanTool, assistantRefusal } from "@legion/pi-shared/phase-stall";
import type { AgentEndEvent, AgentEndMessage, InputEvent } from "@legion/pi-shared/pi-types";
import { lastAssistantMessage } from "@legion/pi-shared/provider-refusal";
import { createRunEnds, turnGoesOn } from "./turn-end";

export const STOPPED_BEFORE_REQUEST =
  "Oh My Pi ended this run with no reply and sent no provider request for it";

export interface TurnOutcomeLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export interface TurnOutcomeReporterDeps {
  readonly daemon: () => LegionDaemonClient;
  readonly claim: (sessionID: string) => ClaimCapability | undefined;
  readonly log: TurnOutcomeLog;
  readonly cyberPolicyRefusal: (message: unknown) => Promise<boolean>;
  readonly carried?: () => string | undefined;
  /** The launcher runs the agent. It tells the daemon each turn's end itself, and tries again after a model error. */
  readonly launched: boolean;
}

export interface TurnOutcomeReporter {
  readonly inputArrived: (sessionID: string, event: InputEvent) => void;
  readonly runStarted: (sessionID: string) => void;
  readonly stopPassed: (sessionID: string, lastAssistantMessage: unknown) => void;
  readonly requestSent: (sessionID: string) => void;
  readonly report: (sessionID: string, event: AgentEndEvent) => Promise<void>;
  readonly runReply: () => AgentEndMessage | undefined;
}

export function createTurnOutcomeReporter(deps: TurnOutcomeReporterDeps): TurnOutcomeReporter {
  let counting: number | undefined;
  let sequence = 0;
  let promptOwed = false;
  let prompted = false;
  const runEnds = createRunEnds();
  let lastRunReported = false;
  let lastReply: AgentEndMessage | undefined;
  let requested = false;
  let passed = false;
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
      const taken = goesOn ? undefined : deps.carried?.();
      const carried = unprompted ? taken : undefined;
      if (!goesOn) prompted = false;
      if (end === "republished" && lastRunReported) {
        deps.log.debug("legion: skipped a republished turn end", { issue: claim.issue });
        return;
      }
      const last = end === "no-reply" ? undefined : lastAssistantMessage(event);
      lastReply = last;
      if (deps.launched) return;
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
      lastRunReported = refusal === undefined || !goesOn;
      if (!lastRunReported) return;
      if (claim.generation !== counting) {
        counting = claim.generation;
        sequence = 0;
      }
      sequence += 1;
      const mine = sequence;
      const recorded = refusal === undefined ? undefined : last?.errorStatus;
      const status =
        typeof recorded === "number" &&
        Number.isInteger(recorded) &&
        recorded >= 100 &&
        recorded <= 599
          ? recorded
          : undefined;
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
