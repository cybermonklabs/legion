import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set";
import type { OmpLiveRun } from "./omp-jobs";

export interface OmpLiveBinder {
  stoppedAt?: number;
}

export interface OmpLiveRunRecord {
  readonly id: number;
  start?: number;
  end?: number;
  state?: AgentWorkEnd;
  settled?: number;
  first: boolean;
  source: "hook" | "frame";
  framedEnd: boolean;
  stopped?: boolean;
  parked?: boolean;
  yielded?: number;
  startRecorded?: boolean;
  serving: number;
  readonly spawner: string | undefined;
  binding?: OmpLiveBinder;
  cut?: number;
}

export interface OmpLiveWindow {
  readonly run: number;
  readonly from: number;
  readonly until: number;
  readonly owns: number;
  readonly later: boolean;
}

export interface OmpLiveEarlier {
  readonly start?: number;
  readonly end?: { readonly at: number; readonly state: AgentWorkEnd };
  readonly windows?: readonly OmpLiveWindow[];
}

export function goesOn(run: OmpLiveRunRecord): boolean {
  return run.end === undefined || (run.parked === true && !run.framedEnd);
}

export function settledEnd(end: number, settled: number | undefined): number {
  return Math.max(end, settled ?? end);
}

function mergeRuns(
  one: readonly OmpLiveRunRecord[],
  other: readonly OmpLiveRunRecord[]
): OmpLiveRunRecord[] {
  const runs = new Map([...one, ...other].map((run) => [run.id, run]));
  return [...runs.values()].sort((a, b) => a.id - b.id);
}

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

const RUNS_KEPT = 8;

export interface OmpLiveHeld {
  readonly runs: OmpLiveRunRecord[];
  dropped: number;
  past?: OmpLiveRunRecord[];
  binding?: OmpLiveBinder;
  readonly spawner: string | undefined;
}

export class OmpLiveRecords {
  readonly #bound: number;
  readonly #held: (session: string, id: string) => readonly OmpLiveRunRecord[];
  #ids = 0;
  readonly #kept = new Map<
    string,
    { readonly session: string; readonly runs: readonly OmpLiveRunRecord[] }
  >();

  constructor(bound: number, held: (session: string, id: string) => readonly OmpLiveRunRecord[]) {
    this.#bound = bound;
    this.#held = held;
  }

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

  #made(run: Omit<OmpLiveRunRecord, "id">): OmpLiveRunRecord {
    this.#ids += 1;
    return { ...run, id: this.#ids };
  }

  keep(session: string, id: string, runs: readonly OmpLiveRunRecord[]): void {
    const key = JSON.stringify([session, id]);
    const merged = mergeRuns(this.#kept.get(key)?.runs ?? [], runs).slice(-this.#bound);
    if (!merged.some((run) => run.start !== undefined || run.end !== undefined)) return;
    rememberBoundedEntry(this.#kept, key, { runs: merged, session }, this.#bound);
  }

  records(session: string, id: string): OmpLiveRunRecord[] {
    const kept = this.#kept.get(JSON.stringify([session, id]))?.runs ?? [];
    return mergeRuns(kept, this.#held(session, id));
  }

  wentOn(session: string, id: string): OmpLiveRunRecord | undefined {
    const run = this.records(session, id).at(-1);
    return run !== undefined && goesOn(run) ? run : undefined;
  }

  ending(session: string, id: string): OmpLiveRunRecord | undefined {
    const run = this.records(session, id).at(-1);
    return run?.start !== undefined && (goesOn(run) || !run.framedEnd) ? run : undefined;
  }

  endRun(session: string, run: OmpLiveRunRecord, at: number, state: AgentWorkEnd): void {
    if (run.end === undefined || run.stopped === true) {
      run.end = run.yielded ?? run.end ?? this.#reaped(session, run, at) ?? at;
    }
    run.state = state;
    run.framedEnd = true;
    run.stopped = false;
  }

  ended(session: string, id: string, at: number, state: AgentWorkEnd): void {
    const run = this.ending(session, id);
    if (run !== undefined) {
      this.endRun(session, run, at, state);
      return;
    }
    const only = { end: at, first: false, framedEnd: true, serving: 0, spawner: undefined };
    this.keep(session, id, [this.#made({ ...only, source: "frame", state })]);
  }

  #reaped(session: string, run: OmpLiveRunRecord, at: number): number | undefined {
    const spawner = run.spawner === undefined ? [] : this.records(session, run.spawner);
    const first = spawner.find((each) => each.first);
    if (first?.end === undefined || first.framedEnd || first.stopped === true) return undefined;
    const reaped = run.start !== undefined && run.start <= first.end && first.end <= at;
    return reaped ? first.end : undefined;
  }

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

  windows(runs: readonly OmpLiveRunRecord[], ownEnds?: readonly number[]): OmpLiveWindow[] {
    return windowsOf(runs, ownEnds);
  }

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

  rekey(from: string, to: string): void {
    for (const [key, kept] of [...this.#kept]) {
      if (kept.session !== from) continue;
      this.#kept.delete(key);
      this.keep(to, (JSON.parse(key) as [string, string])[1], kept.runs);
    }
  }

  forget(session: string): void {
    for (const [key, kept] of this.#kept) if (kept.session === session) this.#kept.delete(key);
  }

  sessions(): string[] {
    return [...this.#kept.values()].map((kept) => kept.session);
  }
}
