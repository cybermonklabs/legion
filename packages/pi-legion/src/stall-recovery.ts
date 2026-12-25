import { messageFor } from "@legion/envoy-client/errors";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  type StallCall,
  type StallEvidence,
  type StallOverdue,
  type StallWatchdogLog,
  stallRuleText,
} from "@legion/pi-shared/stall-watchdog";
import { readStallProcesses, stallProcessTree } from "./stall-evidence";

interface StallRecovery {
  readonly context: Pick<SessionContext, "backgroundToolCall">;
  readonly call: StallCall;
  readonly overdue: StallOverdue;
  readonly sendMessage: PiApi["sendMessage"];
  readonly tellOverdue: (evidence: StallEvidence) => Promise<unknown>;
  readonly log: StallWatchdogLog;
}

export function recoverStalledCall(recovery: StallRecovery): void {
  const { call, context, log, overdue } = recovery;
  const fields = { toolCallId: call.toolCallId, tool: call.toolName, openMs: overdue.openMs };
  let reason = "this Oh My Pi version cannot move a running tool call to the background";
  try {
    if (typeof context.backgroundToolCall === "function") {
      const jobId = context.backgroundToolCall(call.toolCallId);
      if (jobId !== undefined) {
        log.debug("legion: Oh My Pi moved the overdue tool call to the background", {
          ...fields,
          jobId,
        });
        return;
      }
      reason = "Oh My Pi did not accept this call for background execution";
    }
  } catch (error) {
    reason = `Oh My Pi could not move the call to the background: ${messageFor(error)}`;
  }
  log.warn("legion: the overdue tool call stays in the foreground", { ...fields, reason });
  void readStallProcesses()
    .then((scan) => recovery.tellOverdue({ call, overdue, tree: stallProcessTree(scan) }))
    .catch((error: unknown) => {
      log.warn("legion: the stall watch could not report the overdue call to its owner", {
        ...fields,
        error: messageFor(error),
      });
    });
  recovery.sendMessage(
    {
      customType: "legion-stall-foreground",
      content:
        `Your \`${call.toolName}\` call (${call.toolCallId}) ran past ${stallRuleText(overdue.rule)}. ` +
        `It remains in the foreground because ${reason}.`,
      display: true,
    },
    { deliverAs: "followUp", triggerTurn: false }
  );
}
