import type {
  AgentStreamStartedChild,
  AgentStreamSubagentState,
} from "@legion/contracts/agent-stream-tools";
import type { AgentWork } from "./agent-work";
import { REMEMBERED } from "./agent-work-remembered";

interface ForgottenChild {
  readonly started: AgentStreamStartedChild;
  readonly path?: string;
}

export type StartedRow<Facts> = (
  id: string,
  facts: Facts,
  state: AgentStreamSubagentState
) => AgentStreamStartedChild;

export type ChildPath<Facts> = (id: string, facts: Facts | undefined) => string | undefined;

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

  path(id: string): string | undefined {
    const facts = this.#work.facts(id);
    if (facts !== undefined) return this.#pathOf(id, facts);
    const child = this.#children.get(id);
    return child === undefined ? undefined : (child.path ?? this.#pathOf(id, undefined));
  }

  clear(): void {
    this.#children.clear();
  }
}
