import type {
  AgentStreamStartedChild,
  AgentStreamSubagentState,
} from "@legion/contracts/agent-stream-tools";
import type { AgentWork } from "./agent-work";
import { REMEMBERED } from "./agent-work-remembered";

/** A child the session's work forgot past its limit, as the row of the call that started it showed
 *  it then, and the key of its own records where it keeps any. */
interface ForgottenChild {
  readonly started: AgentStreamStartedChild;
  readonly path?: string;
}

/** How an adapter shows the child `id`, of the facts it keeps of it, in `state`, on the row of the
 *  result of the call that started it. */
export type StartedRow<Facts> = (
  id: string,
  facts: Facts,
  state: AgentStreamSubagentState
) => AgentStreamStartedChild;

/** The key of the own records of the child `id`, of the facts an adapter keeps of it, or, for a
 *  child it forgot (`undefined`), from its id alone where the adapter can; undefined where it keeps
 *  none or cannot tell. */
export type ChildPath<Facts> = (id: string, facts: Facts | undefined) => string | undefined;

/**
 * The row the result of the call that started a child shows of it, and the key of its own records,
 * from the session's work while it keeps the child's facts, and once it forgot the child past its
 * limit (`AgentWork`'s `forget` with `pastLimit`), from the row and the key kept as it forgot it,
 * the newest `REMEMBERED`, as the work remembers forgotten ids: so that row keeps its title and
 * last state, live and after a reload, and its page stays reachable, once the work keeps no facts
 * of it.
 */
export class ForgottenChildren<Facts> {
  readonly #work: Pick<AgentWork<Facts>, "facts" | "state">;
  readonly #row: StartedRow<Facts>;
  readonly #pathOf: ChildPath<Facts>;
  readonly #children = new Map<string, ForgottenChild>();

  constructor(
    work: Pick<AgentWork<Facts>, "facts" | "state">,
    row: StartedRow<Facts>,
    pathOf: ChildPath<Facts>
  ) {
    this.#work = work;
    this.#row = row;
    this.#pathOf = pathOf;
  }

  /** The work forgot the child `id` of `facts`: past its limit (`pastLimit`), keeps it as the row
   *  of its call shows it now, with the key of its own records; past the bound, lets go of the one
   *  kept first. */
  forgot(id: string, facts: Facts, pastLimit: boolean): void {
    const state = this.#work.state(id)?.state;
    if (!pastLimit || state === undefined) return;
    const started = this.#row(id, facts, state);
    const path = this.#pathOf(id, facts);
    this.#children.delete(id);
    this.#children.set(id, path === undefined ? { started } : { path, started });
    if (this.#children.size <= REMEMBERED) return;
    const oldest = this.#children.keys().next();
    if (oldest.done !== true) this.#children.delete(oldest.value);
  }

  /** The child `id` as the row of the call that started it shows it: from the work's facts while
   *  it keeps them, else as it was kept, in the state the work gives it now where it still
   *  remembers it; undefined for a child neither holds. */
  started(id: string): AgentStreamStartedChild | undefined {
    const facts = this.#work.facts(id);
    const state = this.#work.state(id)?.state;
    if (facts !== undefined) return state === undefined ? undefined : this.#row(id, facts, state);
    const child = this.#children.get(id);
    if (child === undefined) return undefined;
    return state === undefined || state === child.started.state
      ? child.started
      : { ...child.started, state };
  }

  /** The key of the child `id`'s own records: from the work's facts while it keeps them, else as
   *  it was kept, or as the adapter works it out from the id now where none was kept, as one kept
   *  before the adapter knew where its records lie; undefined for a child neither holds and one
   *  that keeps none. */
  path(id: string): string | undefined {
    const facts = this.#work.facts(id);
    if (facts !== undefined) return this.#pathOf(id, facts);
    const child = this.#children.get(id);
    return child === undefined ? undefined : (child.path ?? this.#pathOf(id, undefined));
  }

  /** Lets go of every child kept, as a conversation's clear does. */
  clear(): void {
    this.#children.clear();
  }
}
