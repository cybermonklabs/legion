import { listenerRoleKey } from "@legion/envoy-client/transport";
import type { RoleAnswer } from "@legion/envoy-client/test/stand-in-library";

export interface RoleAsk {
  readonly role: string;
  readonly session: string;
  readonly process: string;
  readonly soft: boolean;
  readonly previous: string | undefined;
}

export type RoleRelease = Pick<RoleAsk, "role" | "session" | "process">;

interface Asker {
  readonly isClosed: boolean;
  readonly tell: (answer: RoleAnswer) => void;
}

export type Refusal = RoleAnswer | "unanswered" | undefined;

export class RoleStore {
  readonly asks: RoleAsk[] = [];
  lastAsker = "";
  readonly releases: RoleRelease[] = [];
  readonly holders = new Map<string, string>();
  readonly processes = new Map<string, string>();
  readonly #undecided = new Set<RoleAsk>();
  readonly #askers = new Map<string, { readonly ask: RoleAsk; readonly asker: Asker }>();
  readonly #waiting = new Map<string, { readonly ask: RoleAsk; readonly asker: Asker }>();
  before: (ask: RoleAsk) => Refusal | Promise<Refusal> = () => undefined;
  beforeRelease: (release: RoleRelease) => unknown = () => undefined;
  toldPending: () => void = () => undefined;

  async ask(ask: RoleAsk, asker: Asker): Promise<void> {
    this.asks.push(ask);
    this.lastAsker = ask.process;
    this.#undecided.add(ask);
    const refusal = await this.before(ask);
    if (!this.#undecided.delete(ask)) return;
    if (refusal === "unanswered") return;
    const answer = refusal ?? this.#grant(ask, asker);
    if (!asker.isClosed) asker.tell(answer);
    if (answer.kind === "pending") this.toldPending();
  }

  async release(release: RoleRelease): Promise<"taken" | "going-on"> {
    if ((await this.beforeRelease(release)) === "going-on") return "going-on";
    this.releases.push(release);
    const { role, session, process } = release;
    this.#waiting.delete(role);
    for (const ask of this.#undecided) {
      if (ask.role === role && ask.process === process) this.#undecided.delete(ask);
    }
    const isOurs = (this.processes.get(role) ?? process) === process;
    if (this.holders.get(role) === session && isOurs) this.#free(role);
    return "taken";
  }

  lapse(process: string, session?: string): void {
    for (const [role, holding] of [...this.processes]) {
      if (holding !== process) continue;
      if (session !== undefined && this.holders.get(role) !== session) continue;
      this.#free(role);
      const waiting = this.#waiting.get(role);
      if (waiting === undefined) continue;
      this.#waiting.delete(role);
      waiting.asker.tell(this.#grant(waiting.ask, waiting.asker));
    }
  }

  lose(role: string): void {
    const holder = this.#askers.get(role)?.asker;
    this.#free(role);
    holder?.tell({ kind: "lost" });
  }

  sayHeldAgain(role: string): void {
    this.#askers.get(role)?.asker.tell({ kind: "held" });
  }

  lookup(url: URL): Response | undefined {
    const named = /^\/v1\/roles\/([^/]+)$/.exec(url.pathname)?.[1];
    if (named === undefined) return undefined;
    const role = decodeURIComponent(named);
    const holder = this.holders.get(listenerRoleKey(role));
    return holder === undefined
      ? Response.json({ error: "no live holder" }, { status: 404 })
      : Response.json({ role, holder, last_seen: 1, state: "live" });
  }

  #free(role: string): void {
    this.holders.delete(role);
    this.processes.delete(role);
    this.#askers.delete(role);
  }

  #grant(ask: RoleAsk, asker: Asker): RoleAnswer {
    const { role, session, process, soft, previous } = ask;
    const holder = this.holders.get(role);
    const isOtherProcess = (this.processes.get(role) ?? process) !== process;
    if (soft && holder === session && isOtherProcess) {
      this.#waiting.set(role, { ask, asker });
      return { kind: "pending", holder };
    }
    if (soft && holder !== undefined && holder !== session && holder !== previous) {
      return { kind: "lost", holder };
    }
    const before = this.#askers.get(role);
    this.holders.set(role, session);
    this.processes.set(role, process);
    this.#askers.set(role, { ask, asker });
    if (before !== undefined && before.asker !== asker && !before.asker.isClosed) {
      before.asker.tell({ kind: "lost", holder: session });
    }
    return { kind: "held" };
  }
}
