import type { SourceItem, SourceResult } from "../kinds/registry.ts";
import { asObject } from "./json.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";
import {
  type Discovery,
  itemKey,
  lastOf,
  sourceSnapshot,
  stableRevision,
  type WakeScope,
  type WakeState,
} from "./wake-state.ts";

export type SourceStatus = Record<string, unknown> & { ok: boolean; count: number; error?: string };

const RECONCILE_MS = 24 * 60 * 60_000;

interface SourceRead {
  result: SourceResult;
  at: string;
}

interface PendingSource {
  scope: WakeScope;
  waiting: Promise<SourceRead>;
  full?: Promise<SourceRead>;
  gap?: Promise<SourceRead>;
}

interface SourceObservation {
  scope: WakeScope;
  path: Discovery;
  item: SourceItem;
  at: string;
}

type FirstSeen = (kind: string, item: SourceItem, at: string) => string;

function observationKey(kind: string, item: SourceItem): string {
  return JSON.stringify([kind, item.item, item.project, stableRevision(item.revision)]);
}

function needsFullRead(state: WakeState, scope: WakeScope): boolean {
  if (state.runtime.reconcile) return true;
  const start = lastOf(state.records, "start");
  const previous = state.records.findLast((entry) => {
    if (entry.type !== "wake" || entry.full !== true) return false;
    if (Array.isArray(entry.full_sources)) return entry.full_sources.includes(scope.kind);
    return true;
  });
  if (!previous || (start && start.at > previous.at)) return true;
  return state.runtime.now.getTime() - Date.parse(previous.at) >= RECONCILE_MS;
}

async function read(
  { runtime }: WakeState,
  scope: WakeScope,
  method: "full" | "waiting"
): Promise<SourceRead> {
  let result: SourceResult;
  try {
    result = await scope[method]();
  } catch (error) {
    result = { ok: false, error: error instanceof Error ? error.message : String(error) };
  }
  return { result, at: (runtime.clock?.() ?? runtime.now).toISOString() };
}

function unavailable(
  state: WakeState,
  scope: WakeScope,
  path: Discovery,
  reason: string,
  previousFailed: boolean,
  at: string
): SourceStatus {
  state.sourceFailures.add(
    { at, kind: scope.kind, cause: reason, read: `The ${scope.kind} ${path} read` },
    previousFailed
  );
  return { ok: false, count: 0, error: reason, at };
}

function accept(
  state: WakeState,
  scope: WakeScope,
  path: Discovery,
  { result, at }: SourceRead,
  previousFailed: boolean,
  lastGood: Record<string, unknown> | undefined,
  observations: SourceObservation[]
): SourceStatus {
  if (!result.ok) return unavailable(state, scope, path, result.error, previousFailed, at);
  const { items, ...metadata } = result;
  if (!Array.isArray(items) || result.count !== items.length) {
    return unavailable(
      state,
      scope,
      path,
      "Source count does not match its keys",
      previousFailed,
      at
    );
  }
  if (
    items.length === 0 &&
    result.emptyConfirmed !== true &&
    typeof lastGood?.count === "number" &&
    lastGood.count > 0
  ) {
    return unavailable(
      state,
      scope,
      path,
      "Source returned no items after a populated read",
      previousFailed,
      at
    );
  }
  for (const item of items) observations.push({ scope, path, item, at });
  return { ...metadata, at };
}

export function startSourceReads(state: WakeState) {
  const observations = new Map<string, string>();
  const observe = async (scope: WakeScope, method: "full" | "waiting") => {
    const response = await read(state, scope, method);
    const { result, at } = response;
    if (result.ok && Array.isArray(result.items) && result.count === result.items.length) {
      for (const item of result.items) {
        const key = observationKey(scope.kind, item);
        const previous = observations.get(key);
        if (previous === undefined || at < previous) observations.set(key, at);
      }
    }
    return response;
  };
  const reads: PendingSource[] = state.runtime.sources.map((scope) => {
    const waiting = observe(scope, "waiting");
    const full = needsFullRead(state, scope)
      ? waiting.then(() => observe(scope, "full"))
      : undefined;
    return { scope, waiting, full };
  });
  const firstSeen: FirstSeen = (kind, item, at) => {
    const sourceAt = observations.get(observationKey(kind, item));
    return sourceAt !== undefined && sourceAt < at ? sourceAt : at;
  };
  return {
    readGap() {
      for (const source of reads) {
        if (DISPATCH_KINDS.some((kind) => kind === source.scope.kind)) {
          source.gap ??= source.waiting.then(() => observe(source.scope, "waiting"));
        }
      }
    },
    firstSeen,
    collect: () => collectSources(state, reads, firstSeen),
  };
}

async function collectSources(
  state: WakeState,
  reads: readonly PendingSource[],
  firstSeen: FirstSeen
) {
  const sources: Record<string, SourceStatus> = {};
  const fullSources: string[] = [];
  const previousWakes = state.records.filter(({ type }) => type === "wake");
  const observations: SourceObservation[] = [];
  const latestObservation = new Map<string, number>();
  for (const entry of state.records) {
    if (
      entry.type !== "handled" ||
      typeof entry.item !== "string" ||
      typeof entry.event_at !== "string"
    )
      continue;
    const key = itemKey(entry.kind, entry.item);
    const at = Date.parse(entry.event_at);
    if (Number.isFinite(at) && at > (latestObservation.get(key) ?? -Infinity)) {
      latestObservation.set(key, at);
    }
  }
  for (const { scope, waiting: waitingRead, full: fullRead, gap } of reads) {
    const snapshots = previousWakes.map((entry) => sourceSnapshot(entry, scope.kind));
    const last = snapshots.findLast((result) => result !== undefined);
    const lastGood = snapshots.findLast((result) => result?.ok === true);
    let waiting = accept(
      state,
      scope,
      "waiting_read",
      await waitingRead,
      (asObject(last?.waiting_read) ?? last)?.ok === false,
      lastGood,
      observations
    );
    if (gap) {
      const recovered = accept(
        state,
        scope,
        "gap",
        await gap,
        asObject(last?.gap_read)?.ok === false,
        waiting.ok ? waiting : lastGood,
        observations
      );
      waiting = { ...recovered, waiting_read: waiting, gap_read: recovered };
    }
    if (fullRead) {
      const full = accept(
        state,
        scope,
        "reconcile",
        await fullRead,
        asObject(last?.reconcile)?.ok === false,
        waiting.ok ? waiting : lastGood,
        observations
      );
      if (full.ok) fullSources.push(scope.kind);
      waiting = { ...waiting, reconcile: full };
    }
    sources[scope.kind] = waiting;
  }
  for (const failure of state.sourceFailures.notices(state.at)) await state.report(failure);
  for (const { scope, path, item, at } of observations) {
    const key = itemKey(scope.kind, item.item);
    const observedAt = Date.parse(at);
    if (observedAt < (latestObservation.get(key) ?? -Infinity)) continue;
    await state.discover(scope, item, path, undefined, firstSeen(scope.kind, item, at));
    latestObservation.set(key, observedAt);
  }
  return { sources, fullSources };
}
