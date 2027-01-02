import { messageFor } from "@legion/envoy-client/errors";
import type { GoalContextRead } from "@legion/pi-shared/goal-context";
import { type RereadRequest, withFreshReread } from "./context-reread";

export const GOAL_CONTEXT_DEADLINE_MS = 8_000;

type GoalContextRequest = RereadRequest & {
  readonly sessionID: string;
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

type GoalReadMark = { readonly sessionID: string; readonly compaction: string | undefined };

export function createGoalContextHook() {
  let lastRead: GoalReadMark | undefined;
  let pending: GoalReadMark | undefined;
  const read = async (request: GoalContextRequest) => {
    const { sessionID } = request;
    const compaction = request.branch.findLast(isCompactionEntry)?.id;
    const due =
      lastRead === undefined ||
      lastRead.sessionID !== sessionID ||
      (compaction !== undefined && lastRead.compaction !== compaction);
    if (!due) return undefined;
    return await withFreshReread(request, async () => {
      pending = undefined;
      const mark = { sessionID, compaction };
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
