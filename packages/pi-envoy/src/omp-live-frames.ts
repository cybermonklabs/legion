import path from "node:path";
import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { fields, text } from "./omp-tool-kinds";

export const TASK_SUBAGENT_LIFECYCLE = "task:subagent:lifecycle";

export const FRAME_ENDS: Readonly<Record<string, AgentWorkEnd>> = {
  aborted: "incomplete",
  completed: "completed",
  failed: "failed",
};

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
