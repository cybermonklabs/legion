// What this Oh My Pi process keeps of the servings of each session it left, past those servings'
// facts (`OmpLiveRuns`): when each began and ended, from which file each move left, and the jobs
// its moves away cut. No record holds them, so a later take-up of the session in this process reads
// them here; the runs of the session's subagents keep their own records (`OmpLiveRecords`).

import type { AgentWorkServed } from "@legion/pi-shared/agent-work";
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set";

/** The cut that ended a job the host's list gives, made by a move of this process away from the
 *  session that job was of: when, whether that session is the one asked of (`here`), and whether
 *  the job ran a later run of its subagent, a wake's, as this process's events gave it then. */
export interface OmpLiveCut {
  readonly at: number;
  readonly here: boolean;
  readonly later: boolean;
}

/** What the process keeps of the servings it left of each session, the newest `bound` of each
 *  kind, until the binding that began them stops (`forget`). */
export class EndedServings {
  readonly #bound: number;
  /** Each job a move of this process away from a session cut, by its id and start: that session
   *  and its file, the job's id, the cut's time, and whether the job ran a later run (`cut`). */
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
  /** The servings of each session this process ended (`AgentWorkServed.earlier`). */
  readonly #ended = new Map<string, { readonly start: number; readonly end: number }[]>();
  /** The session each file was the file of as a move of this process left it (`leftSession`). */
  readonly #files = new Map<string, string>();

  constructor(bound: number) {
    this.#bound = bound;
  }

  /** Keeps the serving of `session` that began at `start` as ended at `end`, by a move that left it
   *  from its file `file`. */
  end(session: string, start: number, end: number, file?: string): void {
    const ended = [...(this.#ended.get(session) ?? []), { end, start }].slice(-this.#bound);
    rememberBoundedEntry(this.#ended, session, ended, this.#bound);
    if (file !== undefined) this.left(session, file);
  }

  /** Keeps `file` as the file of `session` a move of this process left (`leftSession`). */
  left(session: string, file: string): void {
    rememberBoundedEntry(this.#files, file, session, this.#bound);
  }

  /** The session a move of this process left whose file is `frame.parentFile`, the file the
   *  frame's own file lies beside. */
  leftSession(frame: { readonly parentFile?: string }): string | undefined {
    return frame.parentFile === undefined ? undefined : this.#files.get(frame.parentFile);
  }

  /** The servings of `session` this process ended, oldest first. */
  earlier(session: string): AgentWorkServed["earlier"] {
    return this.#ended.get(session) ?? [];
  }

  /** The host left `left.left` with a move that cancelled every job it owns, at `left.at`, from
   *  its file `left.file`: each job `jobs` gives as cancelled was that session's, and its work
   *  ended at that cut (`cutOf`), where `laterRun` says whether it ran a later run of the subagent
   *  it names. */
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

  /** The cut that ended the job `id` the host's list gives with `startTime`, asked of `session`.
   *  Undefined for a job no move cut here. */
  cutOf(session: string, id: string, startTime: number | undefined): OmpLiveCut | undefined {
    const cut = this.#cuts.get(JSON.stringify([id, startTime ?? null]));
    return cut === undefined
      ? undefined
      : { at: cut.at, here: cut.session === session, later: cut.later };
  }

  /** The session of the end frame at `at` of the subagent `frame.id` that no serving placed by its
   *  call or file: the one where a move of this process away cut that subagent's job, whose run
   *  the frame ends. Where moves cut a job of that id in several sessions, the frame is of the one
   *  whose file is `frame.parentFile`, the file its own lies beside. */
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

  /** Keeps what was kept of the session `from` under its new id `to` too: its ended servings,
   *  whose records the session under `to` holds, its file, and the jobs its moves cut, which the
   *  host's list under `to` still gives. */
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

  /** Lets go of all that was kept of `session`. */
  forget(session: string): void {
    this.#ended.delete(session);
    for (const [file, left] of this.#files) if (left === session) this.#files.delete(file);
    for (const [key, cut] of this.#cuts) if (cut.session === session) this.#cuts.delete(key);
  }

  /** The sessions it keeps an ended serving or a cut of. */
  sessions(): Set<string> {
    return new Set([...this.#ended.keys(), ...[...this.#cuts.values()].map((cut) => cut.session)]);
  }
}
