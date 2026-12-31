import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { AgentEndEvent } from "@legion/pi-shared/pi-types";
import {
  createTurnOutcomeReporter,
  type TurnOutcomeLog,
  type TurnOutcomeReporter,
} from "../src/turn-outcome";

export const SESSION = "ses_implementer_208";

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
  readonly runReply: TurnOutcomeReporter["runReply"];
  readonly posted: Record<string, unknown>[];
  readonly debugged: string[];
  readonly warned: string[];
  readonly classified: unknown[];
}

export function rig(
  options: {
    readonly claim?: (sessionID: string) => ClaimCapability | undefined;
    readonly answer?: (attempt: number) => Response;
    readonly cyberPolicyRefusal?: (message: unknown) => Promise<boolean>;
    readonly carried?: () => string | undefined;
    readonly launched?: boolean;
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
    launched: options.launched ?? false,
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
    runReply: reporter.runReply,
    posted,
    debugged,
    warned,
    classified,
  };
}

export const clean: AgentEndEvent = {
  messages: [{ role: "user" }, { role: "assistant", stopReason: "stop" }, { role: "toolResult" }],
};
