// What this Oh My Pi process keeps of the servings of each session it left, past those servings'
// facts (`OmpLiveRuns`): when each began and ended, the jobs its moves away cut, what its events
// gave each subagent's last run, and when a move last cancelled every job the session owned. No
// record holds them, so a later take-up of the session in this process reads them here.

import type { AgentWorkEnd, AgentWorkServed } from "@legion/pi-shared/agent-work";
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set";

/** A run of a subagent this process saw start, by the id this process gave it (`run`), which stays
 *  as a later record moves its start: from its start until this process last ran it, `Infinity`
 *  while it runs it still, its records written then being this process's own (`until`); until
 *  when it owns the work begun in it (`owns`); and whether it was a later run (a wake's or a
 *  revive's) rather than the one its `task` call began. */
export interface OmpLiveWindow {
  readonly run: number;
  readonly from: number;
  readonly until: number;
  readonly owns: number;
  readonly later: boolean;
}

/** `older` windows of the runs `newer` holds none of, with `newer`, oldest first: a run's window
 *  given later is the newer, though its start moved since. */
function mergeWindows(
  older: readonly OmpLiveWindow[],
  newer: readonly OmpLiveWindow[]
): OmpLiveWindow[] {
  const runs = new Set(newer.map(({ run }) => run));
  return [...older.filter(({ run }) => !runs.has(run)), ...newer].sort(
    (one, other) => one.from - other.from
  );
}

/** The windows this process ran a subagent in, by its runs, oldest first, that this process saw
 *  start (`OmpLiveWindow`): each from its start to its end, or to the start of the run after it
 *  where its end was not heard; the last one to `lastUntil` where that is given, the stop of the
 *  binding that ran it, the release writing its records, its dispose's exit among them, until
 *  then, else to its end, its end frame for one no binding of this process ran, which the release
 *  sends once it disposed the session. Each owns the work begun in it to its window's end, but
 *  one that ended, unless it is the last and the release parked it at a terminal `yield` that no
 *  end frame finalized and goes on from it, only to its end, or to when it settled (`settled`)
 *  where that came later: only its binding goes on past its end, and the release can end a run
 *  past the calls of its last reply, whose time its end keeps, which begin their work after that
 *  reply. A run whose start this process did not hear gives none. */
export function runWindows(runs: readonly RunOfWindow[], lastUntil?: number): OmpLiveWindow[] {
  return runs.flatMap(({ end, first, framedEnd, id, parked, settled, start }, place) => {
    if (start === undefined) return [];
    const last = place === runs.length - 1;
    const until =
      (last ? (lastUntil ?? end) : (end ?? runs[place + 1]?.start)) ?? Number.POSITIVE_INFINITY;
    const goesOn = end === undefined || (parked === true && framedEnd !== true);
    const owns = (last && goesOn) || end === undefined ? until : Math.max(end, settled ?? end);
    return [{ from: start, later: !first, owns, run: id, until }];
  });
}

interface RunOfWindow {
  readonly id: number;
  readonly start?: number;
  readonly end?: number;
  readonly settled?: number;
  readonly first: boolean;
  readonly parked?: boolean;
  readonly framedEnd?: boolean;
}

/** The windows this process ran a subagent in by the runs `facts` hold (`runWindows`), those of the
 *  runs let go of first (`past`): the last to its binding's stop where a binding of this process
 *  ran it (`bound`, `stoppedAt`), its records written until then being this process's own, though
 *  the work it owns ends with that run. None for no facts, or none of a run it saw start. */
export function heldWindows(
  facts:
    | {
        readonly runs: readonly RunOfWindow[];
        readonly past?: readonly OmpLiveWindow[];
        readonly bound?: boolean;
        readonly stoppedAt?: number;
      }
    | undefined
): OmpLiveWindow[] {
  if (facts === undefined) return [];
  const stopped = facts.bound === true ? (facts.stoppedAt ?? Number.POSITIVE_INFINITY) : undefined;
  const windows = runWindows(facts.runs, stopped);
  return facts.past === undefined ? windows : [...facts.past, ...windows];
}

/** What the events of this process gave of a subagent's last run in a serving whose facts went:
 *  the start of that run where it was a later run (a wake's or a revive's), when and how it ended,
 *  and the windows of the runs of it this process saw start, which an end frame that came after
 *  the facts went closes. */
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
  /** Of each subagent of a serving whose facts went, by session and subagent: what this process's
   *  events gave its last run, or the end frame of a run a move cut gave after them. */
  readonly #earlierEnds = new Map<string, OmpLiveEarlier & { readonly session: string }>();
  /** When a move of this process last left each session with a cancel of every job it owns: the
   *  runs of the session's own subagents that started by then ended with their jobs
   *  (`session/agent-session.ts:5310-5323`). */
  readonly #cancelled = new Map<string, number>();

  constructor(bound: number) {
    this.#bound = bound;
  }

  /** Keeps the serving of `session` that began at `start` as ended at `end`. */
  end(session: string, start: number, end: number): void {
    const ended = [...(this.#ended.get(session) ?? []), { end, start }].slice(-this.#bound);
    rememberBoundedEntry(this.#ended, session, ended, this.#bound);
  }

  /** The servings of `session` this process ended, oldest first. */
  earlier(session: string): AgentWorkServed["earlier"] {
    return this.#ended.get(session) ?? [];
  }

  /** A move of this process left `session` at `at` with a cancel of every job it owns. */
  cancelled(session: string, at: number): void {
    rememberBoundedEntry(this.#cancelled, session, at, this.#bound);
  }

  /** When a move of this process last left `session` with a cancel of every job it owns; never
   *  where none did. */
  cancelledAt(session: string): number {
    return this.#cancelled.get(session) ?? Number.NEGATIVE_INFINITY;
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

  /** Keeps `earlier` of the subagent `id` of `session`, over what was kept of it before: windows
   *  of runs kept before that it does not hold stay, each apart, the newest `bound` of them, so no
   *  window spans the time between two runs, which another process may have served the session
   *  in; and `closed` closes each window kept that is open then, its work at `closed.owns` and
   *  its records at `closed.until` (`ended`, `started`). */
  keep(
    session: string,
    id: string,
    earlier: OmpLiveEarlier,
    closed?: { readonly owns: number; readonly until?: number }
  ): void {
    const key = JSON.stringify([session, id]);
    const kept = this.#earlierEnds.get(key);
    const end = earlier.end ?? kept?.end;
    const start = earlier.start ?? kept?.start;
    const windows = mergeWindows(kept?.windows ?? [], earlier.windows ?? [])
      .slice(-this.#bound)
      .map((window) => {
        if (closed === undefined || window.from > closed.owns) return window;
        const open = Number.POSITIVE_INFINITY;
        const until = window.until === open ? (closed.until ?? open) : window.until;
        return { ...window, owns: window.owns === open ? closed.owns : window.owns, until };
      });
    if (windows.length === 0 && end === undefined) return;
    const now = {
      session,
      ...(end !== undefined && { end }),
      ...(start !== undefined && { start }),
      ...(windows.length > 0 && { windows }),
    };
    rememberBoundedEntry(this.#earlierEnds, key, now, this.#bound);
  }

  /** The run of the subagent `id` of `session` that went on ended by `at`, as `state` says where
   *  an end frame gave it: it owns no work begun after that, and wrote no record of its own since
   *  but where a binding of this process runs it (`bound`), which writes its records, its
   *  dispose's exit among them, until it stops, as a kept-alive subagent's later run sends its end
   *  frame before that (`task/executor.ts:3232-3243`, `:3949-3953`). */
  ended(session: string, id: string, at: number, bound: boolean, state?: AgentWorkEnd): void {
    const closed = { owns: at, ...(!bound && { until: at }) };
    this.keep(session, id, state === undefined ? {} : { end: { at, state } }, closed);
  }

  /** A run of the subagent `id` of `session` started at `at`: every run of it kept here ended by
   *  then, though no end of theirs came. */
  started(session: string, id: string, at: number): void {
    this.keep(session, id, {}, { owns: at, until: at });
  }

  /** Keeps what `runs`, the subagent `id`'s runs in a serving of `session`, give its last run,
   *  but an end its binding's stop gave, since that says nothing of how the run went, and
   *  `windows`, when this process ran it, those of the runs it let go of among them. */
  keepLast(
    session: string,
    id: string,
    runs: readonly {
      readonly start?: number;
      readonly end?: number;
      readonly state?: AgentWorkEnd;
      readonly stopped?: boolean;
      readonly first: boolean;
    }[],
    windows: readonly OmpLiveWindow[]
  ): void {
    const last = runs.at(-1);
    this.keep(session, id, {
      ...(last?.end !== undefined &&
        last.state !== undefined &&
        last.stopped !== true && { end: { at: last.end, state: last.state } }),
      ...(last?.first === false && last.start !== undefined && { start: last.start }),
      windows,
    });
  }

  /** Whether a run of the subagent `id` of `session` this process saw start holds `at`, up to its
   *  `until` for a record of its own written then, up to its `owns` for the work begun then: one of
   *  `held`, the windows of the runs its facts in the session's serving hold, which holds every run
   *  of a subagent's own subagent an earlier serving saw that goes on, or one kept here but for a
   *  run `held` holds, whose facts are the newer. Of the kept ones only a later run owns work: the
   *  release reaps every job a subagent owns as the run its call began ends, but cancels only the
   *  turn of a later run, whose work runs on (`task/executor.ts:3553-3581`, `:5413-5425`). */
  covers(
    session: string,
    id: string,
    held: readonly OmpLiveWindow[],
    at: number,
    to: "until" | "owns"
  ): boolean {
    const windows = this.#earlierEnds.get(JSON.stringify([session, id]))?.windows ?? [];
    const kept = windows.filter(({ later }) => later || to === "until");
    return mergeWindows(kept, held).some((window) => window.from <= at && at <= window[to]);
  }

  /** What was kept of the subagent `id` of `session` (`keep`); undefined where it gives neither a
   *  start nor an end. */
  kept(session: string, id: string): OmpLiveEarlier | undefined {
    const kept = this.#earlierEnds.get(JSON.stringify([session, id]));
    if (kept === undefined || (kept.end === undefined && kept.start === undefined)) {
      return undefined;
    }
    const { session: _session, ...earlier } = kept;
    return earlier;
  }

  /** Keeps what was kept of the session `from` under its new id `to` too: its ended servings,
   *  whose records the session under `to` holds, and its subagents' earlier ends. */
  rekey(from: string, to: string): void {
    const ended = this.#ended.get(from) ?? [];
    const kept = this.#ended.get(to) ?? [];
    const starts = new Set(kept.map(({ start }) => start));
    const merged = [...kept, ...ended.filter(({ start }) => !starts.has(start))];
    if (merged.length > 0) {
      merged.sort((one, other) => one.start - other.start);
      rememberBoundedEntry(this.#ended, to, merged, this.#bound);
    }
    for (const [old, earlier] of this.#earlierEnds) {
      if (earlier.session !== from) continue;
      this.#earlierEnds.delete(old);
      const [, id] = JSON.parse(old) as [string, string];
      this.keep(to, id, earlier);
    }
  }

  /** Lets go of all that was kept of `session`. */
  forget(session: string): void {
    this.#ended.delete(session);
    this.#cancelled.delete(session);
    for (const [key, cut] of this.#cuts) if (cut.session === session) this.#cuts.delete(key);
    for (const [key, earlier] of this.#earlierEnds) {
      if (earlier.session === session) this.#earlierEnds.delete(key);
    }
  }

  /** The sessions it keeps an ended serving, a cut or an earlier end of. */
  sessions(): Set<string> {
    return new Set([
      ...this.#ended.keys(),
      ...[...this.#cuts.values()].map((cut) => cut.session),
      ...[...this.#earlierEnds.values()].map((earlier) => earlier.session),
    ]);
  }
}
