// The one record of each run of a subagent this Oh My Pi process saw (`OmpLiveRunRecord`), and the
// one reader of how far a run reaches (`windowsOf`). The facts of every serving that holds a run
// (`OmpLiveRuns`) and what the process keeps of it once those facts went point at that record, and
// each event of the run writes it there, whichever serving or binding the event reaches, a move's
// cut of its job included.

import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set";
import type { OmpLiveRun } from "./omp-jobs";

/** A binding of this process that runs a subagent, and when it stopped, none while it runs: the
 *  release writes that subagent's records, its dispose's exit among them, until then
 *  (`session/agent-session.ts:10036-10042`). The binding writes `stoppedAt` as it stops, and each
 *  run it ran reads it live (`windowsOf`). */
export interface OmpLiveBinder {
  stoppedAt?: number;
}

/** One run of a subagent this process saw, its one record. */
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
  /** The end that parked it, while the notice turn the release goes on from it with runs
   *  (`OmpLiveRuns.#started`): its end, as its last reply's, unless a reply of that turn ends it
   *  later (`endRun`). */
  yielded?: number;
  /** Whether its start is the record of the message that started its turn. */
  startRecorded?: boolean;
  /** The number of the serving of its session that holds it: the one it started in, or the next
   *  one a move carried it into; 0 for an end no serving held. */
  serving: number;
  /** The subagent that spawned its subagent; none for a run of one of the session's own, whose job
   *  a move away cuts. */
  readonly spawner: string | undefined;
  /** The binding of this process that ran it; none for a worker thread's. */
  binding?: OmpLiveBinder;
  /** When a move of this process away cut its job while it went on (`OmpLiveRecords.cut`). */
  cut?: number;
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

/** What the events of this process gave of a subagent's last run, read once the serving the
 *  session is in holds no facts of it: the start of that run where it was a later run (a wake's or
 *  a revive's), when and how it ended, and how the runs of it this process saw start read now
 *  (`windowsOf`). */
export interface OmpLiveEarlier {
  readonly start?: number;
  readonly end?: { readonly at: number; readonly state: AgentWorkEnd };
  readonly windows?: readonly OmpLiveWindow[];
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

/** The records of `one` and `other`, each once, oldest first. */
function mergeRuns(
  one: readonly OmpLiveRunRecord[],
  other: readonly OmpLiveRunRecord[]
): OmpLiveRunRecord[] {
  const runs = new Map([...one, ...other].map((run) => [run.id, run]));
  return [...runs.values()].sort((a, b) => a.id - b.id);
}

/** How far each of a subagent's runs `runs`, its records oldest first, reaches now, the one reader
 *  of whether a run is open: each from its start to its own end, or to the start of the next run
 *  where its end was not heard. The last one reaches to the stop of the binding of this process
 *  that ran it, the release writing its records, its dispose's exit among them, until then, while
 *  that binding runs open; else to its end, its end frame for a worker thread's, which the release
 *  sends once it disposed the session, and where that frame never came, to the first end its own
 *  file recorded after its start (`ownEnds`). Each owns the work begun in it until then, but one
 *  that ended, unless it is the last and the release parked it (`goesOn`), only until it settled
 *  (`settledEnd`); a move's cut of the job of one no binding of this process ran ends that for
 *  good, since the release cancelled its job then, while one a binding ran owns work until its
 *  own end, which that binding reports. A record whose start this process did not hear gives no
 *  run. */
function windowsOf(
  runs: readonly OmpLiveRunRecord[],
  ownEnds: readonly number[] = []
): OmpLiveWindow[] {
  const started = runs.filter((run) => run.start !== undefined);
  return started.flatMap((run, place) => {
    const from = run.start;
    if (from === undefined) return [];
    const next = started[place + 1]?.start;
    const { binding, end } = run;
    const filed =
      binding === undefined && end === undefined ? ownEnds.find((at) => at >= from) : undefined;
    const until =
      next === undefined && binding !== undefined
        ? (binding.stoppedAt ?? Infinity)
        : Math.min(end ?? next ?? Infinity, filed ?? Infinity);
    const parked = next === undefined && end !== undefined && goesOn(run);
    const own = end === undefined || parked ? until : settledEnd(end, run.settled);
    const owns = binding === undefined && run.cut !== undefined ? Math.min(own, run.cut) : own;
    return [{ from, later: !run.first, owns, run: run.id, until }];
  });
}

/** How many of a subagent's newest runs the facts of a serving keep whole: one per wake turn would
 *  grow for good. */
const RUNS_KEPT = 8;

/** The runs of one subagent the facts of a serving hold (`OmpLiveRuns`): those kept whole, how
 *  many were let go of, those of the earlier servings of its session included
 *  (`Serving.earlierRuns`), those let go of that this process saw start (`past`), the binding of
 *  this process that ran its session last, whose stop ends the records it writes there, its
 *  dispose's exit among them (`session/agent-session.ts:10036-10042`), and the subagent that
 *  spawned it, none for one of the session's own calls. */
export interface OmpLiveHeld {
  readonly runs: OmpLiveRunRecord[];
  dropped: number;
  past?: OmpLiveRunRecord[];
  binding?: OmpLiveBinder;
  readonly spawner: string | undefined;
}

/** The records of the runs of each subagent this process saw: those the facts of its servings
 *  hold (`held`), and those it keeps once those facts went, the newest `bound` of a subagent's, of
 *  as many subagents, until the binding that began their serving stops (`forget`). */
export class OmpLiveRecords {
  readonly #bound: number;
  readonly #held: (session: string, id: string) => readonly OmpLiveRunRecord[];
  #ids = 0;
  /** The records kept of each subagent, by session and subagent. */
  readonly #kept = new Map<
    string,
    { readonly session: string; readonly runs: readonly OmpLiveRunRecord[] }
  >();

  constructor(bound: number, held: (session: string, id: string) => readonly OmpLiveRunRecord[]) {
    this.#bound = bound;
    this.#held = held;
  }

  /** Adds a record of a new run `run` to `held`, with the binding of this process that runs the
   *  subagent: the run its `task` call began where it is the subagent's first and `began` says
   *  that call began it. */
  push(
    held: OmpLiveHeld,
    began: boolean,
    run: Omit<OmpLiveRunRecord, "first" | "id" | "spawner">
  ): void {
    const first = began && held.runs.length === 0 && held.dropped === 0;
    const binding = held.binding?.stoppedAt === undefined ? held.binding : undefined;
    const made = { ...run, first, spawner: held.spawner, ...(binding && { binding }) };
    this.list(held, this.#made(made));
  }

  /** Lists `run` among the runs `held` keeps where it is not there yet, letting go of the oldest
   *  past `RUNS_KEPT` (`past`, the newest `bound` of them). */
  list(held: OmpLiveHeld, run: OmpLiveRunRecord): void {
    if (held.runs.includes(run)) return;
    held.runs.push(run);
    for (const gone of held.runs.splice(0, held.runs.length - RUNS_KEPT)) {
      held.dropped += 1;
      held.past ??= [];
      held.past.push(gone);
      if (held.past.length > this.#bound) held.past.shift();
    }
  }

  /** The runs `held` keeps as the serving numbered `serving` lists them: a run another serving
   *  holds only by the end that came in this one. */
  rows(held: OmpLiveHeld, serving: number): OmpLiveRun[] {
    return held.runs.map((run, place) => {
      const current = run.serving === serving;
      return {
        current,
        first: run.first,
        index: held.dropped + place,
        source: run.source,
        ...(current && run.start !== undefined && { start: run.start }),
        ...(run.end !== undefined && { end: run.end }),
        ...(run.state !== undefined && { state: run.state }),
        ...(run.stopped === true && { stopped: true }),
        ...(run.framedEnd && { framed: true }),
        ...(run.parked === true && { parked: true }),
      };
    });
  }

  /** A record of a new run, under the next id. */
  #made(run: Omit<OmpLiveRunRecord, "id">): OmpLiveRunRecord {
    this.#ids += 1;
    return { ...run, id: this.#ids };
  }

  /** Keeps `runs`, records of the subagent `id` of `session`, with those kept of it before: none
   *  where that gives no run this process saw start and no end. */
  keep(session: string, id: string, runs: readonly OmpLiveRunRecord[]): void {
    const key = JSON.stringify([session, id]);
    const merged = mergeRuns(this.#kept.get(key)?.runs ?? [], runs).slice(-this.#bound);
    if (!merged.some((run) => run.start !== undefined || run.end !== undefined)) return;
    rememberBoundedEntry(this.#kept, key, { runs: merged, session }, this.#bound);
  }

  /** The records of the subagent `id` of `session` this process holds, oldest first. */
  records(session: string, id: string): OmpLiveRunRecord[] {
    const kept = this.#kept.get(JSON.stringify([session, id]))?.runs ?? [];
    return mergeRuns(kept, this.#held(session, id));
  }

  /** The newest run of the subagent `id` of `session`, where it goes on (`goesOn`). */
  wentOn(session: string, id: string): OmpLiveRunRecord | undefined {
    const run = this.records(session, id).at(-1);
    return run !== undefined && goesOn(run) ? run : undefined;
  }

  /** The run of the subagent `id` of `session` an end frame ends: its newest, where it goes on or
   *  no end frame judged it yet. */
  ending(session: string, id: string): OmpLiveRunRecord | undefined {
    const run = this.records(session, id).at(-1);
    return run?.start !== undefined && (goesOn(run) || !run.framedEnd) ? run : undefined;
  }

  /** Ends `run` of a subagent of `session` by an end frame at `at` that judged it `state`: then,
   *  or where the end of the run its spawner's `task` call began reaped it before, at that end
   *  (`#reaped`); a run that ended already, one the release parked at a terminal `yield` among
   *  them, it finalizes, keeping its end, and one the release went on from with a notice turn
   *  after parking it ends at the end that parked it, its last reply's, over its binding's stop. */
  endRun(session: string, run: OmpLiveRunRecord, at: number, state: AgentWorkEnd): void {
    if (run.end === undefined || run.stopped === true) {
      run.end = run.yielded ?? run.end ?? this.#reaped(session, run, at) ?? at;
    }
    run.state = state;
    run.framedEnd = true;
    run.stopped = false;
  }

  /** An end frame at `at` that no serving placed, of the subagent `id` of `session`, judged it
   *  `state`: it ends the run of it that went on, wherever this process holds it, else it is kept
   *  as an end no run this process saw start had, which a take-up of the session gives (`kept`). */
  ended(session: string, id: string, at: number, state: AgentWorkEnd): void {
    const run = this.ending(session, id);
    if (run !== undefined) {
      this.endRun(session, run, at, state);
      return;
    }
    const only = { end: at, first: false, framedEnd: true, serving: 0, spawner: undefined };
    this.keep(session, id, [this.#made({ ...only, source: "frame", state })]);
  }

  /** When the end of the run its spawner's `task` call began reaped `run`, where the spawner's
   *  `agent_end` dated that end before the frame that ends `run` came at `at`: the release reaps
   *  the jobs a subagent owns once that run settles (`task/executor.ts:5413-5425` at the pinned
   *  release), so that frame, which carries no time, tells of an end that came then. None where
   *  the spawner's end came by its own frame or its binding's stop. */
  #reaped(session: string, run: OmpLiveRunRecord, at: number): number | undefined {
    const spawner = run.spawner === undefined ? [] : this.records(session, run.spawner);
    const first = spawner.find((each) => each.first);
    if (first?.end === undefined || first.framedEnd || first.stopped === true) return undefined;
    const reaped = run.start !== undefined && run.start <= first.end && first.end <= at;
    return reaped ? first.end : undefined;
  }

  /** A move of this process away from `session` at `at` cancelled every job it owns: each run of
   *  one of its own subagents that goes on, of `held` or kept, had its job cut then, as `/new`
   *  does (`session/agent-session.ts:18246`), a `/resume` to another session (`:20584`) and a
   *  branch (`:21070`, `:21215`), a fork at an entry among them (`:18405`), through
   *  `#cancelOwnAsyncJobs` (`:5343-5356`), which aborts that run; a fork of the whole session
   *  cancels none (`fork`, `:18390`, its `session_switch` at `:18485`). */
  cut(session: string, at: number, held: Iterable<string>): void {
    const ids = new Set(held);
    for (const [key, kept] of this.#kept) {
      if (kept.session === session) ids.add((JSON.parse(key) as [string, string])[1]);
    }
    for (const id of ids) {
      for (const run of this.records(session, id)) {
        if (run.spawner === undefined && run.start !== undefined && goesOn(run)) run.cut ??= at;
      }
    }
  }

  /** How far each of `runs`, records of one subagent, reaches now (`windowsOf`). */
  windows(runs: readonly OmpLiveRunRecord[], ownEnds?: readonly number[]): OmpLiveWindow[] {
    return windowsOf(runs, ownEnds);
  }

  /** Whether a run of `runs`, the records of one subagent, holds `at`, up to its `until` for a
   *  record of its own written then, given the ends its own file recorded (`ownEnds`), up to its
   *  `owns` for the work begun then. A run held in no serving but `current` owns work only where
   *  it was a later run: the release reaps every job a subagent owns as the run its call began
   *  ends, but cancels only the turn of a later run, whose work runs on
   *  (`task/executor.ts:3553-3581`, `:5413-5425`). */
  covers(
    runs: readonly OmpLiveRunRecord[],
    at: number,
    to: "until" | "owns",
    current?: number,
    ownEnds?: readonly number[]
  ): boolean {
    const counted =
      to === "until" ? runs : runs.filter((run) => !run.first || run.serving === current);
    return windowsOf(counted, ownEnds).some((window) => window.from <= at && at <= window[to]);
  }

  /** What the records of the subagent `id` of `session` give its last run: its start where it was
   *  a later run, and its end where one came that says how it went, not its binding's stop alone;
   *  undefined where they give neither. */
  kept(session: string, id: string): OmpLiveEarlier | undefined {
    const runs = this.records(session, id);
    const last = runs.at(-1);
    const start = last?.first === false ? last.start : undefined;
    const end =
      last?.end === undefined || last.state === undefined || last.stopped === true
        ? undefined
        : { at: last.end, state: last.state };
    if (start === undefined && end === undefined) return undefined;
    const windows = windowsOf(runs);
    return {
      ...(end !== undefined && { end }),
      ...(start !== undefined && { start }),
      ...(windows.length > 0 && { windows }),
    };
  }

  /** Keeps the records kept of the session `from` under its new id `to` too. */
  rekey(from: string, to: string): void {
    for (const [key, kept] of [...this.#kept]) {
      if (kept.session !== from) continue;
      this.#kept.delete(key);
      this.keep(to, (JSON.parse(key) as [string, string])[1], kept.runs);
    }
  }

  /** Lets go of the records kept of `session`. */
  forget(session: string): void {
    for (const [key, kept] of this.#kept) if (kept.session === session) this.#kept.delete(key);
  }

  /** The sessions it keeps records of. */
  sessions(): string[] {
    return [...this.#kept.values()].map((kept) => kept.session);
  }
}
