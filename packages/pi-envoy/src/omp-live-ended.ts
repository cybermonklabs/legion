import type { AgentWorkServed } from "@legion/pi-shared/agent-work";
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set";

export interface OmpLiveCut {
  readonly at: number;
  readonly here: boolean;
  readonly later: boolean;
}

export class EndedServings {
  readonly #bound: number;
  readonly #cuts = new Map<
    string,
    {
      readonly session: string;
      readonly file?: string;
      readonly id: string;
      readonly at: number;
      readonly later: boolean;
    }
  >();
  readonly #ended = new Map<string, { readonly start: number; readonly end: number }[]>();
  readonly #files = new Map<string, string>();

  constructor(bound: number) {
    this.#bound = bound;
  }

  end(session: string, start: number, end: number, file?: string): void {
    const ended = [...(this.#ended.get(session) ?? []), { end, start }].slice(-this.#bound);
    rememberBoundedEntry(this.#ended, session, ended, this.#bound);
    if (file !== undefined) this.left(session, file);
  }

  left(session: string, file: string): void {
    rememberBoundedEntry(this.#files, file, session, this.#bound);
  }

  leftSession(frame: { readonly parentFile?: string }): string | undefined {
    return frame.parentFile === undefined ? undefined : this.#files.get(frame.parentFile);
  }

  earlier(session: string): AgentWorkServed["earlier"] {
    return this.#ended.get(session) ?? [];
  }

  cut(
    left: { readonly left: string; readonly at: number; readonly file?: string },
    jobs: readonly {
      readonly id: string;
      readonly agentId?: string;
      readonly status: string;
      readonly startTime?: number;
    }[],
    laterRun: (agent: string) => boolean
  ): void {
    const { at, file, left: session } = left;
    for (const job of jobs) {
      const key = JSON.stringify([job.id, job.startTime ?? null]);
      if (job.status !== "cancelled" || this.#cuts.has(key)) continue;
      const later = job.agentId !== undefined && laterRun(job.agentId);
      rememberBoundedEntry(this.#cuts, key, { at, file, id: job.id, later, session }, this.#bound);
    }
  }

  cutOf(session: string, id: string, startTime: number | undefined): OmpLiveCut | undefined {
    const cut = this.#cuts.get(JSON.stringify([id, startTime ?? null]));
    return cut === undefined
      ? undefined
      : { at: cut.at, here: cut.session === session, later: cut.later };
  }

  cutSession(
    frame: { readonly id: string; readonly parentFile?: string },
    at: number
  ): string | undefined {
    const sessions = new Map<string, string | undefined>();
    for (const cut of this.#cuts.values()) {
      if (cut.id === frame.id && cut.at <= at) sessions.set(cut.session, cut.file);
    }
    const beside = frame.parentFile;
    const cuts = [...sessions];
    const found =
      cuts.length > 1 && beside !== undefined ? cuts.filter(([, file]) => file === beside) : cuts;
    const [session, ...others] = found.map(([key]) => key);
    return others.length === 0 ? session : undefined;
  }

  rekey(from: string, to: string): void {
    const ended = this.#ended.get(from) ?? [];
    const kept = this.#ended.get(to) ?? [];
    const starts = new Set(kept.map(({ start }) => start));
    const merged = [...kept, ...ended.filter(({ start }) => !starts.has(start))];
    if (merged.length > 0) {
      merged.sort((one, other) => one.start - other.start);
      rememberBoundedEntry(this.#ended, to, merged, this.#bound);
    }
    for (const [file, session] of this.#files) if (session === from) this.#files.set(file, to);
    for (const [key, cut] of this.#cuts) {
      if (cut.session === from) this.#cuts.set(key, { ...cut, session: to });
    }
  }

  forget(session: string): void {
    this.#ended.delete(session);
    for (const [file, left] of this.#files) if (left === session) this.#files.delete(file);
    for (const [key, cut] of this.#cuts) if (cut.session === session) this.#cuts.delete(key);
  }

  sessions(): Set<string> {
    return new Set([...this.#ended.keys(), ...[...this.#cuts.values()].map((cut) => cut.session)]);
  }
}
