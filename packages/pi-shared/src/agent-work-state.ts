import {
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
} from "@legion/contracts/agent-stream-tools";

export type AgentWorkEnd = "completed" | "failed" | "incomplete";

export interface AgentWorkState {
  readonly state: AgentStreamSubagentState;
  readonly startedAt?: number;
  readonly endedAt?: number;
  readonly message?: string;
}

export interface Work {
  readonly id: string;
  readonly apart: boolean;
  toolCallId: string;
  readonly startedBy: string;
  readonly child: boolean;
  readonly owner: string | undefined;
  readonly scope: readonly string[];
  state: AgentStreamSubagentState;
  startedAt: number | undefined;
  readonly namedAt: number | undefined;
  endedAt: number | undefined;
  message: string | undefined;
  stateAt: number | undefined;
  goneAt: number | undefined;
  recorded: boolean;
  takenUp?: boolean;
  again?: boolean;
  openedAt?: number;
  later?:
    | { readonly at: number; readonly state: AgentWorkEnd; readonly message?: string }
    | undefined;
  laterCancel?: number;
  lastReply?: { readonly at: number; readonly state: AgentWorkEnd } | undefined;
  paused?: number;
}

export function openCount(state: AgentStreamSubagentState): number {
  return agentStreamSubagentEnded(state) ? 0 : 1;
}

export function older(work: Work, at: number | undefined): boolean {
  return at !== undefined && work.stateAt !== undefined && at < work.stateAt;
}

export function ownedEnd(end: AgentWorkEnd): AgentWorkEnd {
  return end === "failed" ? "incomplete" : end;
}

export function ends(work: Work, end: AgentWorkEnd, ran = false): boolean {
  if (!agentStreamSubagentEnded(work.state)) return true;
  if (work.state !== "incomplete" || work.recorded) return false;
  if (work.child) return ran || work.startedAt !== undefined || work.openedAt !== undefined;
  return end !== "incomplete";
}

export function stateOf(work: Work): AgentWorkState {
  return {
    state: work.state,
    ...(work.startedAt === undefined ? {} : { startedAt: work.startedAt }),
    ...(work.endedAt === undefined ? {} : { endedAt: work.endedAt }),
    ...(work.message === undefined ? {} : { message: work.message }),
  };
}

export function keepLater(
  work: Work,
  state: AgentWorkEnd,
  message: string | undefined,
  at: number | undefined
): void {
  if (!work.child || at === undefined || work.endedAt === undefined || at <= work.endedAt) return;
  work.later = { at, state, ...(message !== undefined && { message }) };
}

export function endingReply(work: Work): Work["lastReply"] {
  const reply = work.lastReply;
  return reply === undefined || reply.at <= (work.paused ?? Number.NEGATIVE_INFINITY)
    ? undefined
    : reply;
}

export function ownEnd(work: Work, at: number | undefined): number | undefined {
  const reply = endingReply(work);
  if (!work.child || reply === undefined || at === undefined) return at;
  return reply.at <= at && reply.at >= (work.startedAt ?? Number.NEGATIVE_INFINITY) ? reply.at : at;
}
