import type {
  AgentStreamStartedChild,
  AgentStreamSubagentState,
} from "@legion/contracts/agent-stream-tools";
import { REMEMBERED } from "./agent-work-remembered";

/** A child the session's work forgot past its limit, as the row of the call that started it showed
 *  it then, and the key of its own records where it keeps any. */
export interface ForgottenChild {
  readonly started: AgentStreamStartedChild;
  readonly path?: string;
}

/**
 * What a session's adapter keeps of each child its work forgot past its limit (`AgentWork`'s
 * `forget` with `pastLimit`), the newest `REMEMBERED`, as the work remembers forgotten ids: the
 * row the result of the call that started it shows and the key of its own records, so that row
 * keeps its title and last state, live and after a reload, and its page stays reachable, once the
 * work keeps no facts of it.
 */
export class ForgottenChildren {
  readonly #children = new Map<string, ForgottenChild>();

  /** Keeps the forgotten child `id`; past the bound, lets go of the one kept first. */
  keep(id: string, child: ForgottenChild): void {
    this.#children.delete(id);
    this.#children.set(id, child);
    if (this.#children.size <= REMEMBERED) return;
    const oldest = this.#children.keys().next();
    if (oldest.done !== true) this.#children.delete(oldest.value);
  }

  /** The forgotten child `id` as the row of the call that started it shows it, in `state`, the
   *  state the work gives it now where it still remembers it; undefined for a child not kept. */
  started(
    id: string,
    state: AgentStreamSubagentState | undefined
  ): AgentStreamStartedChild | undefined {
    const child = this.#children.get(id);
    if (child === undefined) return undefined;
    return state === undefined || state === child.started.state
      ? child.started
      : { ...child.started, state };
  }

  /** The key of the forgotten child `id`'s own records; undefined for one not kept or one that
   *  keeps none. */
  path(id: string): string | undefined {
    return this.#children.get(id)?.path;
  }

  /** Lets go of every child kept, as a conversation's clear does. */
  clear(): void {
    this.#children.clear();
  }
}
