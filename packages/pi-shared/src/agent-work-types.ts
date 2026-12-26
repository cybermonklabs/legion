import type { AgentStreamToolStatus } from "@legion/contracts/agent-stream-tools";
import type { AgentWorkServed } from "./agent-work-ends";
import type { PinnedTest } from "./agent-work-remembered";
import type { AgentWorkState } from "./agent-work-state";

export interface AgentWorkResult {
  readonly status: AgentStreamToolStatus;
  readonly endedAt?: number;
}

export interface AgentWorkChild<T> extends AgentWorkState {
  readonly id: string;
  readonly toolCallId: string;
  readonly facts: T;
}

export interface AgentWorkOptions<T> {
  readonly limit?: number;
  readonly forget?: (id: string, facts: T, pastLimit: boolean) => void;
  readonly callsMoved?: (toolCallIds: readonly string[]) => void;
  readonly resumed?: (id: string, toolCallId: string) => void;
  readonly served?: () => AgentWorkServed | undefined;
  readonly turnStartedAt: () => number | undefined;
  readonly pinned?: PinnedTest;
}
