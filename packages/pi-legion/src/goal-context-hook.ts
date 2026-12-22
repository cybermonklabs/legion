import { messageFor } from "@legion/envoy-client/errors";
import type { GoalContextRead } from "@legion/pi-shared/goal-context";
import { type RereadRequest, withFreshReread } from "./context-reread";

export const GOAL_CONTEXT_DEADLINE_MS = 8_000;

type GoalContextRequest = Pick<RereadRequest, "messages" | "branch" | "compacting"> & {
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

export function createGoalContextHook(): (
  request: GoalContextRequest
) => Promise<unknown[] | undefined> {
  let lastRead: { readonly sessionID: string; readonly compaction: string | undefined } | undefined;
  return async (request) => {
    const { sessionID } = request;
    const compaction = request.branch.findLast(isCompactionEntry)?.id;
    const sameSession = lastRead?.sessionID === sessionID;
    if (sameSession && (compaction === undefined || lastRead.compaction === compaction))
      return undefined;
    return await withFreshReread(request, async () => {
      lastRead = { sessionID, compaction };
      try {
        const result = await request.read();
        if (result.kind === "closed") return undefined;
        if (result.kind === "read") return result.text;
        return `[Legion goal context could not be read: ${result.reason}]`;
      } catch (error) {
        return `[Legion goal context could not be read: ${messageFor(error)}]`;
      }
    });
  };
}
