// The lifecycle frames the release sends on a session's bus of each subagent run's start and end,
// as the module's record of this Oh My Pi process's own events reads them (`OmpLiveRuns`).
import path from "node:path";
import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { fields, text } from "./omp-tool-kinds";

/** The channel of the session's bus the release sends each subagent run's start and end on
 *  (`TASK_SUBAGENT_LIFECYCLE_CHANNEL`, `packages/tui/src/overlays/session-observer-registry.ts:7`).
 *  A run a `task` call begins sends its start as the launch makes the subagent's session, before
 *  the subagent's own extensions bind (`task/executor.ts:5122-5135`,
 *  `task/subagent-session-options.ts:479-526`); a follow-up turn and a wake turn send theirs as
 *  they begin (`task/executor.ts:4152-4167`, `:3615-3626`); each run sends its end once the run is
 *  finalized, after its `agent_end`, with the release's own judgment of how it went
 *  (`:3225-3244`), and `failed` for a run lost with its worker (`thread/executor-routing.ts:76-86`).
 *  A subagent's frames go on its spawner's bus, the session's for its own subagents and a
 *  subagent's own for those it spawns (`sdk.ts:3006`). */
export const TASK_SUBAGENT_LIFECYCLE = "task:subagent:lifecycle";

/** How a lifecycle frame's end reads: an abort cut the run, which neither completed nor failed on
 *  its own. */
export const FRAME_ENDS: Readonly<Record<string, AgentWorkEnd>> = {
  aborted: "incomplete",
  completed: "completed",
  failed: "failed",
};

/** A lifecycle frame's own fields, where it has them; any other value is no frame. The release's
 *  frame carries no time of its own (`SubagentLifecyclePayload`,
 *  `session-observer-registry.ts:23-40`), so a frame is dated as it arrives. `parentFile` is the
 *  file of the session whose subagent it is, the one its own `sessionFile` lies beside, as the
 *  release finds a session's parent (`session/session-manager.ts:673-675`). */
export function lifecycleFrame(data: unknown):
  | {
      readonly id: string;
      readonly status: string;
      readonly parentToolCallId?: string;
      readonly parentFile?: string;
    }
  | undefined {
  const frame = fields(data);
  const id = text(frame?.id);
  const status = text(frame?.status);
  if (id === undefined || status === undefined) return undefined;
  if (status !== "started" && !Object.hasOwn(FRAME_ENDS, status)) return undefined;
  const parentToolCallId = text(frame?.parentToolCallId);
  const sessionFile = text(frame?.sessionFile);
  return {
    id,
    status,
    ...(parentToolCallId && { parentToolCallId }),
    ...(sessionFile && { parentFile: `${path.dirname(sessionFile)}.jsonl` }),
  };
}
