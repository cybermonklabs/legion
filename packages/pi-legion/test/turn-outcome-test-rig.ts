import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { AgentEndEvent } from "@legion/pi-shared/pi-types";
import {
  createTurnOutcomeReporter,
  type TurnOutcomeLog,
  type TurnOutcomeReporter,
} from "../src/turn-outcome";

export const SESSION = "ses_implementer_208";

/** The contract this build states on every request (`Legion-Plugin-Contract`). */
const CONTRACT = 60;

const implementer: ClaimCapability = {
  sessionID: SESSION,
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  secret: "U2VjcmV0",
  claimToken: "legion-legion-legion-208-implementer",
  generation: 3,
};

interface Rig {
  readonly report: TurnOutcomeReporter["report"];
  readonly inputArrived: TurnOutcomeReporter["inputArrived"];
  readonly runStarted: TurnOutcomeReporter["runStarted"];
  readonly stopPassed: TurnOutcomeReporter["stopPassed"];
  readonly requestSent: TurnOutcomeReporter["requestSent"];
  /** Every body posted to `claims/turn-outcome`, in the order the daemon received it. */
  readonly posted: Record<string, unknown>[];
  readonly debugged: string[];
  readonly warned: string[];
  /** Every message the host's cyber-policy classifier was asked about, in order. */
  readonly classified: unknown[];
}

/** The reporter over a daemon that answers `answer` to every report, or refuses it. The host's
 * cyber-policy classifier is `cyberPolicyRefusal`, one that marks nothing unless the case gives
 * its own, and every message it is asked about is kept in `classified`. `carried` stands for the
 * phase reminder's take of the carried delivery (`PhaseReminder.turnCarried`). */
export function rig(
  options: {
    readonly claim?: (sessionID: string) => ClaimCapability | undefined;
    readonly answer?: (attempt: number) => Response;
    readonly cyberPolicyRefusal?: (message: unknown) => Promise<boolean>;
    readonly carried?: () => string | undefined;
  } = {}
): Rig {
  const classified: unknown[] = [];
  const posted: Record<string, unknown>[] = [];
  const debugged: string[] = [];
  const warned: string[] = [];
  const stub = (async (input, init) => {
    const path = new URL(input.toString()).pathname;
    if (path !== "/legion/v1/claims/turn-outcome") throw new Error(`unexpected route ${path}`);
    posted.push(JSON.parse(String(init?.body)));
    return options.answer === undefined
      ? Response.json({ refusedRun: 0, failed: false })
      : options.answer(posted.length);
  }) as typeof fetch;
  const log: TurnOutcomeLog = {
    debug: (message) => debugged.push(message),
    warn: (message) => warned.push(message),
  };
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stub,
  });
  const reporter = createTurnOutcomeReporter({
    daemon: () => client,
    claim: options.claim ?? ((sessionID) => (sessionID === SESSION ? implementer : undefined)),
    log,
    cyberPolicyRefusal: async (message) => {
      classified.push(message);
      return options.cyberPolicyRefusal === undefined ? false : options.cyberPolicyRefusal(message);
    },
    ...(options.carried === undefined ? {} : { carried: options.carried }),
  });
  return {
    report: reporter.report,
    inputArrived: reporter.inputArrived,
    runStarted: reporter.runStarted,
    stopPassed: reporter.stopPassed,
    requestSent: reporter.requestSent,
    posted,
    debugged,
    warned,
    classified,
  };
}

/** A run whose last assistant message settled normally. */
export const clean: AgentEndEvent = {
  messages: [{ role: "user" }, { role: "assistant", stopReason: "stop" }, { role: "toolResult" }],
};
