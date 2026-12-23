import type { AgentStreamToolStatus } from "@legion/contracts/agent-stream-tools";
import type { AgentWorkServed } from "./agent-work-ends";
import type { PinnedTest } from "./agent-work-remembered";
import type { AgentWorkState } from "./agent-work-state";

/** The status a call's result goes out with, and its end where it has a known one. */
export interface AgentWorkResult {
  readonly status: AgentStreamToolStatus;
  readonly endedAt?: number;
}

/** A child the session's frame lists, with what the adapter keeps of it (`facts`): `toolCallId`
 *  is the call that started it, whichever call a resume made its run the work of, and its state
 *  and times are those of its newest run (`AgentWorkState`). */
export interface AgentWorkChild<T> extends AgentWorkState {
  readonly id: string;
  readonly toolCallId: string;
  readonly facts: T;
}

export interface AgentWorkOptions<T> {
  /** The most children kept, which a `subagents` frame lists. */
  readonly limit?: number;
  /** Lets go of what the adapter holds for a child the module forgets: past `limit`
   *  (`pastLimit`), or with the records of a file that moved to another branch. */
  readonly forget?: (id: string, facts: T, pastLimit: boolean) => void;
  /** Names, once for each event, every call whose `callStatus` or end (`callEndedAt`) that event
   *  changed, so the adapter draws exactly those results again. A conversation's `clear` names
   *  none. */
  readonly callsMoved?: (toolCallIds: readonly string[]) => void;
  /** Names the child `id` whose next run the call `toolCallId` takes as `resumed` moves it, also
   *  where that call's message waited for the end of the run before (`PendingResumes`), so the
   *  adapter reads that run as the call's. */
  readonly resumed?: (id: string, toolCallId: string) => void;
  /** The times the process serving the session served it, read at each use, which tell its own
   *  records from the earlier processes' (`recorded`, `takeUp`). */
  readonly served?: () => AgentWorkServed | undefined;
  /** When the session's newest turn started, as the adapter's `subagents` frame reads it, read at
   *  each use: an ended child the module forgot leaves the count of those the frame still pins
   *  (`omitted`) at the next turn, as a kept one leaves the frame. Undefined before the session's
   *  first turn. */
  readonly turnStartedAt: () => number | undefined;
  /** Whether the adapter's `subagents` frame pins the ended child `id` after the session's first
   *  turn, the frame's own test, so a child the module forgot leaves the count as a kept one would
   *  leave the frame; by default, where its end has no known time or that turn took it
   *  (`agentStreamSubagentPinned`). The frame's answer for a child changes only with the turn
   *  (`turnStartedAt`) or the child. */
  readonly pinned?: PinnedTest;
}
