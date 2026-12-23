// What this Oh My Pi process keeps of the servings of each session it left, past those servings'
// facts (`OmpLiveRuns`): when each began and ended, the jobs its moves away cut, the one record of
// each run of a subagent this process saw, and when each move cancelled every job the session
// owned. No record holds them, so a later take-up of the session in this process reads them here.

import type { AgentWorkEnd, AgentWorkServed } from "@legion/pi-shared/agent-work";
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set";

/** A binding of this process that runs a subagent, and when it stopped, none while it runs: the
 *  release writes that subagent's records, its dispose's exit among them, until then
 *  (`session/agent-session.ts:10036-10042`). The binding writes `stoppedAt` as it stops, and each
 *  run it ran reads it live (`windowsOf`). */
export interface OmpLiveBinder {
  stoppedAt?: number;
}

/** One run of a subagent this process saw, its one record: the facts of every serving that holds
 *  it and what the process keeps of it once those facts went point at this object, each event of
 *  the run writes here, whichever serving or binding it reaches, and only `windowsOf` reads from it
 *  how far the run reaches. */
export interface OmpLiveRunRecord {
  /** The id this process gave it, which no other run of its takes: records of one subagent are
   *  read oldest first by it. */
  readonly id: number;
  start?: number;
  end?: number;
  state?: AgentWorkEnd;
  /** When its `agent_end` came, past the results of its last reply's calls, which may come after
   *  that reply's stamp, its end (`settledEnd`). */
  settled?: number;
  first: boolean;
  source: "hook" | "frame";
  /** Whether its end frame came, whose end state is the release's own judgment of the run. */
  framedEnd: boolean;
  /** Whether its binding's stop ended it, which says nothing of how it went: the release's end
   *  frame that may follow still judges it (`task/executor.ts:5436`, then `:5583`). */
  stopped?: boolean;
  /** Whether its `agent_end` came at a terminal `yield`'s result, one the release may have parked
   *  rather than finalized (`OmpLiveRuns.#settled`). */
  parked?: boolean;
  /** Whether its start is the record of the message that started its turn. */
  startRecorded?: boolean;
  /** The serving of its session that holds it: the one it started in, or the next one a move
   *  carried it into. */
  serving: number;
  /** The subagent that spawned its subagent; none for a run of one of the session's own, whose job
   *  a move away cuts. */
  readonly spawner: string | undefined;
  /** The binding of this process that ran it; none for a worker thread's. */
  binding?: OmpLiveBinder;
}

/** A run of a subagent this process saw start, as it reads now (`windowsOf`): from its start until
 *  its records are this process's own (`until`) and until it owns the work begun in it (`owns`),
 *  and whether it was a later run (a wake's or a revive's) rather than the one its `task` call
 *  began. */
export interface OmpLiveWindow {
  readonly run: number;
  readonly from: number;
  readonly until: number;
  readonly owns: number;
  readonly later: boolean;
}

/** The records of `one` and `other`, each once, oldest first. */
function mergeRuns(
  one: readonly OmpLiveRunRecord[],
  other: readonly OmpLiveRunRecord[]
): OmpLiveRunRecord[] {
  const runs = new Map([...one, ...other].map((run) => [run.id, run]));
  return [...runs.values()].sort((a, b) => a.id - b.id);
}

/** Whether `run` goes on: nothing ended it yet, or the release parked it at a terminal `yield`
 *  that no end frame finalized, which it goes on from with a notice turn while the run's own jobs
 *  run (`task/executor.ts:2143-2150`, `:2845-2868`). */
export function goesOn(run: OmpLiveRunRecord): boolean {
  return run.end === undefined || (run.parked === true && !run.framedEnd);
}

/** Until when a run that ended at `end` owns the work begun in it: until it settled (`settled`)
 *  where that came later, since the release can end a run past the calls of its last reply, whose
 *  time its end keeps, which begin their work after that reply. */
export function settledEnd(end: number, settled: number | undefined): number {
  return Math.max(end, settled ?? end);
}

/** Until when a run that `binding` ran owns the work begun in it, where its own end gives `own`
 *  and a move away cut its job at `cut`: a run no binding of this process ran ends at the cut, for
 *  good, since the release cancelled its job then, and an end frame that comes after it dates the
 *  end of the run's records alone; a run a binding of this process ran ends at its own end, which
 *  that binding reports. */
function ownsUntil(
  binding: OmpLiveBinder | undefined,
  own: number,
  cut: number | undefined
): number {
  return binding === undefined && cut !== undefined ? Math.min(own, cut) : own;
}

/** How far each of a subagent's runs `runs`, its records oldest first, reaches now, the one reader
 *  of whether a run is open: each from its start to its own end, or to the start of the run after
 *  it where its end was not heard; an end run with no start that follows a run that goes on, the
 *  end an event gave it in a serving that did not hold it, is that run's own end. The last one
 *  reaches to the stop of the binding of this process that ran it, the release writing its records,
 *  its dispose's exit among them, until then, while that binding runs open; else to its end, its
 *  end frame for a worker thread's, which the release sends once it disposed the session, open
 *  until that frame comes. Each owns the work begun in it until then, but one that ended, unless
 *  it is the last and goes on (`goesOn`), only until it settled (`settledEnd`), and one a move
 *  cut (`cutAt`) only until that cut (`ownsUntil`). A run whose start this process did not hear
 *  gives none. */
function windowsOf(
  runs: readonly OmpLiveRunRecord[],
  cutAt: (start: number) => number | undefined
): OmpLiveWindow[] {
  return runs.flatMap((run, place) => {
    if (run.start === undefined) return [];
    let ends = run;
    let after = place + 1;
    for (
      let each = runs[after];
      each !== undefined && each.start === undefined;
      each = runs[after]
    ) {
      if (goesOn(ends)) ends = each;
      after += 1;
    }
    const next = runs[after]?.start;
    const binding = run.binding ?? ends.binding;
    const open = next === undefined && binding !== undefined;
    const until = open ? (binding.stoppedAt ?? Infinity) : (ends.end ?? next ?? Infinity);
    const parked = next === undefined && ends.end !== undefined && goesOn(ends);
    const own = ends.end === undefined || parked ? until : settledEnd(ends.end, ends.settled);
    const cut = run.spawner === undefined ? cutAt(run.start) : undefined;
    const owns = ownsUntil(binding, own, cut);
    return [{ from: run.start, later: !run.first, owns, run: run.id, until }];
  });
}

/** What the events of this process gave of a subagent's last run in a serving whose facts went:
 *  the start of that run where it was a later run (a wake's or a revive's), when and how it ended,
 *  and how the runs of it this process saw start read now (`windowsOf`). */
export interface OmpLiveEarlier {
  readonly start?: number;
  readonly end?: { readonly at: number; readonly state: AgentWorkEnd };
  readonly windows?: readonly OmpLiveWindow[];
}

/** The cut that ended a job the host's list gives, made by a move of this process away from the
 *  session that job was of: when, whether that session is the one asked of (`here`), and whether
 *  the job ran a later run of its subagent, a wake's, as this process's events gave it then. */
export interface OmpLiveCut {
  readonly at: number;
  readonly here: boolean;
  readonly later: boolean;
}

/** What the process keeps of a subagent of a serving whose facts went: the records of its runs,
 *  and the start and end its last run had by those facts, or the end frame that came after them. */
interface Kept {
  readonly session: string;
  readonly runs: readonly OmpLiveRunRecord[];
  readonly start?: number;
  readonly end?: { readonly at: number; readonly state: AgentWorkEnd };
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
  /** What the process keeps of each subagent of a serving whose facts went, by session and
   *  subagent (`Kept`). */
  readonly #subagents = new Map<string, Kept>();
  /** When each move of this process left each session with a cancel of every job it owns, oldest
   *  first (`cutAt`). */
  readonly #cancelled = new Map<string, readonly number[]>();

  constructor(bound: number) {
    this.#bound = bound;
  }

  /** Keeps the serving of `session` that began at `start` as ended at `end`, by a move that left it
   *  from its file `file`. */
  end(session: string, start: number, end: number, file?: string): void {
    const ended = [...(this.#ended.get(session) ?? []), { end, start }].slice(-this.#bound);
    rememberBoundedEntry(this.#ended, session, ended, this.#bound);
    if (file !== undefined) rememberBoundedEntry(this.#files, file, session, this.#bound);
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

  /** A move of this process left `session` at `at` with a cancel of every job it owns. */
  cancelled(session: string, at: number): void {
    const cancels = [...(this.#cancelled.get(session) ?? []), at].slice(-this.#bound);
    rememberBoundedEntry(this.#cancelled, session, cancels, this.#bound);
  }

  /** When a move of this process away cut the job of a run of one of `session`'s own subagents
   *  that started at `start`: the first move since that cancelled every job the session owned, as
   *  `/new` does (`session/agent-session.ts:18246`), a `/resume` to another session (`:20584`) and
   *  a branch (`:21070`, `:21215`), a fork at an entry among them (`:18405`), through
   *  `#cancelOwnAsyncJobs` (`:5343-5356`), which aborts that run; a fork of the whole session
   *  cancels none (`fork`, `:18390`, its `session_switch` at `:18485`). None where no move did. */
  cutAt(session: string, start: number): number | undefined {
    return this.#cancelled.get(session)?.find((at) => at >= start);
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

  /** Keeps `runs` of the subagent `id` of `session`, with what was kept of it before, the newest
   *  `bound` records, and `start` and `end` where given, over those kept; nothing where that gives
   *  no run this process saw start and no end. */
  #keep(
    session: string,
    id: string,
    runs: readonly OmpLiveRunRecord[],
    last: Pick<Kept, "start" | "end">
  ): void {
    const key = JSON.stringify([session, id]);
    const kept = this.#subagents.get(key);
    const end = last.end ?? kept?.end;
    const start = last.start ?? kept?.start;
    const merged = mergeRuns(kept?.runs ?? [], runs).slice(-this.#bound);
    if (end === undefined && !merged.some((run) => run.start !== undefined)) return;
    const now = {
      runs: merged,
      session,
      ...(end !== undefined && { end }),
      ...(start !== undefined && { start }),
    };
    rememberBoundedEntry(this.#subagents, key, now, this.#bound);
  }

  /** An end frame at `at` judged the last run of the subagent `id` of `session` `state`, which a
   *  take-up of the session in this process gives (`kept`). */
  ended(session: string, id: string, at: number, state: AgentWorkEnd): void {
    this.#keep(session, id, [], { end: { at, state } });
  }

  /** Keeps the records of the subagent `id`'s runs that `facts`, its facts in a serving of
   *  `session`, hold, those let go of past the runs they keep whole (`past`) among them, and what
   *  they give its last run, but an end its binding's stop gave, since that says nothing of how
   *  the run went. */
  keepLast(
    session: string,
    id: string,
    facts: {
      readonly runs: readonly OmpLiveRunRecord[];
      readonly past?: readonly OmpLiveRunRecord[];
    }
  ): void {
    const last = facts.runs.at(-1);
    this.#keep(session, id, [...(facts.past ?? []), ...facts.runs], {
      ...(last?.end !== undefined &&
        last.state !== undefined &&
        last.stopped !== true && { end: { at: last.end, state: last.state } }),
      ...(last?.first === false && last.start !== undefined && { start: last.start }),
    });
  }

  /** The records of the runs of the subagent `id` of `session` that this process kept, with those
   *  `held` gives, each once, oldest first. */
  runs(session: string, id: string, held: readonly OmpLiveRunRecord[]): OmpLiveRunRecord[] {
    return mergeRuns(this.#subagents.get(JSON.stringify([session, id]))?.runs ?? [], held);
  }

  /** How far each of `runs`, the records of a subagent of `session`, reaches now (`windowsOf`). */
  windows(session: string, runs: readonly OmpLiveRunRecord[]): OmpLiveWindow[] {
    return windowsOf(runs, (start) => this.cutAt(session, start));
  }

  /** Whether a run of `runs`, the records of a subagent of `session`, holds `at`, up to its `until`
   *  for a record of its own written then, up to its `owns` for the work begun then. A run held
   *  in no serving but `current` owns work only where it was a later run: the release reaps every
   *  job a subagent owns as the run its call began ends, but cancels only the turn of a later run,
   *  whose work runs on (`task/executor.ts:3553-3581`, `:5413-5425`). */
  covers(
    session: string,
    runs: readonly OmpLiveRunRecord[],
    at: number,
    to: "until" | "owns",
    current?: number
  ): boolean {
    const counted =
      to === "until" ? runs : runs.filter((run) => !run.first || run.serving === current);
    return this.windows(session, counted).some((window) => window.from <= at && at <= window[to]);
  }

  /** What was kept of the subagent `id` of `session`; undefined where it gives neither a start nor
   *  an end. */
  kept(session: string, id: string): OmpLiveEarlier | undefined {
    const kept = this.#subagents.get(JSON.stringify([session, id]));
    if (kept === undefined || (kept.end === undefined && kept.start === undefined)) {
      return undefined;
    }
    const windows = this.windows(session, kept.runs);
    return {
      ...(kept.end !== undefined && { end: kept.end }),
      ...(kept.start !== undefined && { start: kept.start }),
      ...(windows.length > 0 && { windows }),
    };
  }

  /** The session and the subagent of each subagent it keeps runs of. */
  *subagents(): Generator<readonly [string, string]> {
    for (const [key, kept] of this.#subagents) {
      const [, id] = JSON.parse(key) as [string, string];
      yield [kept.session, id];
    }
  }

  /** Keeps what was kept of the session `from` under its new id `to` too: its ended servings,
   *  whose records the session under `to` holds, its file, and its subagents' runs. */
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
    for (const [old, earlier] of this.#subagents) {
      if (earlier.session !== from) continue;
      this.#subagents.delete(old);
      const [, id] = JSON.parse(old) as [string, string];
      this.#keep(to, id, earlier.runs, earlier);
    }
  }

  /** Lets go of all that was kept of `session`. */
  forget(session: string): void {
    this.#ended.delete(session);
    this.#cancelled.delete(session);
    for (const [file, left] of this.#files) if (left === session) this.#files.delete(file);
    for (const [key, cut] of this.#cuts) if (cut.session === session) this.#cuts.delete(key);
    for (const [key, earlier] of this.#subagents) {
      if (earlier.session === session) this.#subagents.delete(key);
    }
  }

  /** The sessions it keeps an ended serving, a cut or a subagent's runs of. */
  sessions(): Set<string> {
    return new Set([
      ...this.#ended.keys(),
      ...[...this.#cuts.values()].map((cut) => cut.session),
      ...[...this.#subagents.values()].map((earlier) => earlier.session),
    ]);
  }
}
