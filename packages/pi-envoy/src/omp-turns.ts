// The turns of an Oh My Pi session as its journal records them, read in their order, the same
// live as the journal grows and in a later read of the records: the live view's pinned to-do list
// and subagents keep what the newest turn holds.
import { asyncResultChildren } from "./omp-jobs";
import { fields, text } from "./omp-tool-kinds";
import { entryTime, replyEnd, SESSION_EXIT, terminalYield, turnInput } from "./omp-turn-rules";

/** A turn of the session: when the message that started it was written, and the children whose
 *  end it reports where an `async-result` started it. */
export interface OmpTurn {
  readonly at: number;
  readonly reported: readonly string[];
}

/**
 * Reads the session's turns from its journal entries, in their order (`note`). A message a run
 * takes as its input (`turnInput`) starts a turn where it comes after the session's run ended: a
 * prompt, which starts a run (`agentLoop`'s `agent_start`, `packages/agent/src/agent-loop.ts:730`
 * at the pinned release), and a delivery such as an `async-result` to an idle session, which
 * starts one too (`session/agent-session.ts:3950-3991`), or which a run that is settling takes
 * at its stop and goes on with (`packages/agent/src/agent-loop.ts:2780-2797`): the records do not
 * tell those two apart, and either is the session's next turn to a person. One that comes while a
 * run goes on, a steer between its calls, joins that run's turn. A run goes on past a reply whose
 * calls it then runs and ends at a reply that ended it (`replyEnd`) or at a terminal `yield`
 * result (`terminalYield`), and with the session's process (`session_exit`,
 * `session/agent-session.ts:6244`).
 */
export class OmpTurns {
  #runEnded = true;
  #newest:
    | { readonly at: number; readonly input: Record<string, unknown>; reported?: string[] }
    | undefined;

  /** The newest turn read, undefined before the first; the children it reports are read of its
   *  `async-result` only here, since that record may lie behind a compaction's cut. */
  get newest(): OmpTurn | undefined {
    const newest = this.#newest;
    if (newest === undefined) return undefined;
    const { input } = newest;
    newest.reported ??= input.type === "custom_message" ? asyncResultChildren(input) : [];
    return { at: newest.at, reported: newest.reported };
  }

  /**
   * Reads the entry `raw`, the session's next: whether it started a turn. An entry behind a
   * compaction's cut (`cold`) keeps in memory its type and, for a message, its role and, while
   * small, its stop reason, tool name and error flag, and for a custom entry the release keeps
   * whole, a tool's start or a person's to-do edit its `customType` (`session/cold-entries.ts:
   * 67-107`, `session/cold-entry-policy.ts:101-134` at the pinned release); every other field is
   * an accessor that reads it back from the session's store, so a custom message behind the cut
   * costs one read of its `startedTurn`, a custom entry of the release's own that goes cold whole,
   * a `session_exit` among them, one read of its `customType`, and a `yield` result one read of
   * its details. A reply is read by its stop alone: one that stopped to run its calls (`toolUse`)
   * goes on, and one with any other stop ended its run.
   */
  note(raw: unknown, cold = false): boolean {
    const entry = fields(raw);
    if (entry === undefined) return false;
    if (turnInput(raw)) {
      const at = this.#runEnded ? entryTime(raw) : undefined;
      this.#runEnded = false;
      if (at === undefined) return false;
      this.#newest = { at, input: entry };
      return true;
    }
    if (entry.type === "custom" && entry.customType === SESSION_EXIT) this.#runEnded = true;
    const message = entry.type === "message" ? fields(entry.message) : undefined;
    if (message?.role === "assistant") {
      const stop = text(message.stopReason);
      this.#runEnded = cold
        ? stop !== undefined && stop !== "toolUse"
        : replyEnd(message) !== undefined;
    } else if (message?.role === "toolResult" && message.toolName === "yield") {
      if (terminalYield(message)) this.#runEnded = true;
    }
    return false;
  }

  /** Forgets every turn read, before the records are read again from their start. */
  clear(): void {
    this.#runEnded = true;
    this.#newest = undefined;
  }
}
