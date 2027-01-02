import { messageFor } from "@legion/envoy-client/errors";
import { isPerRequestMessage } from "@legion/pi-shared/context-request";
import type { GoalContextRead } from "@legion/pi-shared/goal-context";
import { isMainRequest, type RereadRequest, withFreshReread } from "./context-reread";

export const GOAL_CONTEXT_DEADLINE_MS = 8_000;

type GoalContextRequest = RereadRequest & {
  readonly sessionID: string;
  // Oh My Pi writes a compaction in the background, a handoff among them, while turns go on. Its
  // entry lands at the next turn boundary or when the session goes idle, so a turn that starts
  // before then has no entry to see.
  readonly compactionPending: boolean;
  readonly read: () => Promise<GoalContextRead>;
};

function isCompactionEntry(
  entry: unknown
): entry is { readonly type: "compaction"; readonly id: string } {
  return (
    typeof entry === "object" &&
    entry !== null &&
    "type" in entry &&
    entry.type === "compaction" &&
    "id" in entry &&
    typeof entry.id === "string"
  );
}

// The message that started the turn a request belongs to: the last one that is neither the
// model's reply nor a tool result. The turn's later requests (tool calls, retries) share it; a
// message that joins the running turn, such as a steered Envoy card, starts a new one.
function turnStart(messages: readonly unknown[]): string {
  for (let index = messages.length - 1; index >= 0; index -= 1) {
    const message = messages[index];
    if (typeof message !== "object" || message === null || isPerRequestMessage(message)) continue;
    const role = "role" in message ? message.role : undefined;
    if (role === "assistant" || role === "toolResult") continue;
    const timestamp = "timestamp" in message ? message.timestamp : undefined;
    return typeof timestamp === "number" ? `${String(role)}@${timestamp}` : `#${index}`;
  }
  return "";
}

type GoalReadMark = {
  readonly sessionID: string;
  readonly compaction: string | undefined;
  // The turn whose request read while a compaction was written in the background.
  readonly turnDuringCompaction: string | undefined;
};

export function createGoalContextHook() {
  let lastRead: GoalReadMark | undefined;
  let pending: GoalReadMark | undefined;
  const read = async (request: GoalContextRequest) => {
    const { sessionID, compactionPending } = request;
    // The next reply answers this main request, so a read of an earlier one no longer waits on
    // it. A side turn or the handoff document's request leaves that read waiting for its reply.
    if (isMainRequest(request)) pending = undefined;
    const compaction = request.branch.findLast(isCompactionEntry)?.id;
    const turn = turnStart(request.messages);
    const due =
      lastRead === undefined ||
      lastRead.sessionID !== sessionID ||
      (compaction !== undefined && lastRead.compaction !== compaction) ||
      (compactionPending && lastRead.turnDuringCompaction !== turn);
    if (!due) return undefined;
    return await withFreshReread(request, async () => {
      const mark = {
        sessionID,
        compaction,
        turnDuringCompaction: compactionPending ? turn : undefined,
      };
      try {
        const result = await request.read();
        if (result.kind === "closed") {
          lastRead = mark;
          return undefined;
        }
        if (result.kind === "read") {
          pending = mark;
          return result.text;
        }
        // The daemon could not give the plans and tasks: the context still carries the goal and
        // says why the tasks are missing. It does not count as read, so the next main request
        // reads again and shows the tasks once the daemon's goal view answers them.
        if (result.kind === "partial") return result.text;
        return `[Legion goal context could not be read: ${result.reason}]`;
      } catch (error) {
        return `[Legion goal context could not be read: ${messageFor(error)}]`;
      }
    });
  };
  return {
    read,
    replyCompleted(sessionID: string, stopReason: string | undefined): void {
      if (
        pending?.sessionID !== sessionID ||
        stopReason === undefined ||
        stopReason === "error" ||
        stopReason === "aborted"
      ) {
        return;
      }
      lastRead = pending;
      pending = undefined;
    },
  };
}
