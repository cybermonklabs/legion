import type { SourceItem, SourcePartial, SourceResult } from "../kinds/registry.ts";
import { asObject, field, isStrings } from "./json.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";
import { configuredDispatchDecide } from "./wake-grants.ts";
import {
  type Discovery,
  itemKey,
  lastOf,
  stableRevision,
  type WakeEntry,
  type WakeScope,
  type WakeState,
} from "./wake-state.ts";

export type SourceStatus = Record<string, unknown> & {
  ok: boolean;
  count: number;
  error?: string;
  partial?: SourcePartial;
};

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

function observationKey(kind: string, item: SourceItem): string {
  return JSON.stringify([kind, item.item, item.project, stableRevision(item.revision)]);
}

function sourceSnapshot({ sources }: WakeEntry, kind: string) {
  if (!sources || typeof sources !== "object") return;
  const value = (sources as Record<string, unknown>)[kind];
  if (value && typeof value === "object") return value as Record<string, unknown>;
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
  method: "full" | "waiting",
  continuation: unknown
): Promise<SourceRead> {
  let result: SourceResult;
  try {
    result = await scope[method](continuation);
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

function readFailed(snapshot: unknown): boolean {
  const failures = field(field(snapshot, "partial"), "failures");
  return field(snapshot, "ok") === false || (isStrings(failures) && failures.length > 0);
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
  const priorCount = lastGood?.population_count ?? lastGood?.count;
  if (
    items.length === 0 &&
    !result.partial &&
    result.emptyConfirmed !== true &&
    typeof priorCount === "number" &&
    priorCount > 0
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
  if (result.partial?.failures?.length) {
    state.sourceFailures.add(
      {
        at,
        kind: scope.kind,
        cause: result.partial.failures.join("\n"),
        read: `The ${scope.kind} ${path} read`,
      },
      previousFailed
    );
  }
  for (const item of items) observations.push({ scope, path, item, at });
  return { ...metadata, at };
}

export function startSourceReads(state: WakeState) {
  const firstReads = new Map<string, { path: Discovery; at: string }>();
  const legacyDispatch = process.env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN !== undefined;
  const deferredReads: (() => void)[] = [];
  const observe = async (scope: WakeScope, path: Exclude<Discovery, "event">) => {
    const full = path === "reconcile";
    const previous = state.records.findLast((entry) => {
      if (entry.type !== "wake") return false;
      const snapshot = sourceSnapshot(entry, scope.kind);
      return (full ? asObject(snapshot?.reconcile) : snapshot)?.ok === true;
    });
    const snapshot = previous && sourceSnapshot(previous, scope.kind);
    const lastGood = full ? (asObject(snapshot?.reconcile) ?? undefined) : snapshot;
    let continuation = field(lastGood?.partial, "continuation");
    if (scope.kind === "code_owner_reviews") {
      const history = new Map<string, unknown>();
      const after = previous ? state.records.lastIndexOf(previous) + 1 : 0;
      for (const entry of state.records.slice(after)) {
        const checkpoint = entry.github_review_history;
        const item = field(checkpoint, "item");
        if (entry.type === "wake" && typeof item === "string")
          history.set(item, field(checkpoint, "continuation"));
      }
      if (history.size)
        continuation = { scan: continuation, event_history: Object.fromEntries(history) };
    }
    const response = await read(state, scope, full ? "full" : "waiting", continuation);
    const { result, at } = response;
    if (result.ok && Array.isArray(result.items) && result.count === result.items.length) {
      for (const item of result.items) {
        const key = observationKey(scope.kind, item);
        const previous = firstReads.get(key);
        if (!previous || at < previous.at) firstReads.set(key, { path, at });
      }
    }
    return response;
  };
  const reads: PendingSource[] = state.runtime.sources.map((scope) => {
    let waiting: Promise<SourceRead>;
    const kind = DISPATCH_KINDS.find((kind) => kind === scope.kind);
    if (kind && (legacyDispatch || configuredDispatchDecide(kind, state.runtime.config))) {
      const { promise, resolve } = Promise.withResolvers<SourceRead>();
      deferredReads.push(() => resolve(observe(scope, "waiting_read")));
      waiting = promise;
    } else {
      waiting = observe(scope, "waiting_read");
    }
    const full = needsFullRead(state, scope)
      ? scope.fullFromWaiting
        ? waiting
        : waiting.then(() => observe(scope, "reconcile"))
      : undefined;
    return { scope, waiting, full };
  });
  state.firstSourceObservation = (kind, item, at) => {
    const first = firstReads.get(observationKey(kind, item));
    return first && first.at <= at ? first : undefined;
  };
  return {
    startDeferredReads() {
      for (const start of deferredReads) start();
    },
    readGap() {
      for (const source of reads) {
        if (DISPATCH_KINDS.some((kind) => kind === source.scope.kind)) {
          source.gap ??= source.waiting.then(() => observe(source.scope, "gap"));
        }
      }
    },
    collect: () => collectSources(state, reads),
  };
}

async function collectSources(state: WakeState, reads: readonly PendingSource[]) {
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
      readFailed(asObject(last?.waiting_read) ?? last),
      lastGood,
      observations
    );
    if (gap) {
      const recovered = accept(
        state,
        scope,
        "gap",
        await gap,
        readFailed(last?.gap_read),
        waiting.ok ? waiting : lastGood,
        observations
      );
      waiting = { ...recovered, waiting_read: waiting, gap_read: recovered };
    }
    if (fullRead) {
      const full = scope.fullFromWaiting
        ? waiting
        : accept(
            state,
            scope,
            "reconcile",
            await fullRead,
            readFailed(last?.reconcile),
            waiting.ok ? waiting : lastGood,
            observations
          );
      if (full.ok && !full.partial) fullSources.push(scope.kind);
      waiting = { ...waiting, reconcile: full };
    }
    sources[scope.kind] = waiting;
  }
  for (const failure of state.sourceFailures.notices(state.at)) await state.report(failure);
  for (const { scope, path, item, at } of observations) {
    const key = itemKey(scope.kind, item.item);
    const observedAt = Date.parse(at);
    if (observedAt < (latestObservation.get(key) ?? -Infinity)) continue;
    await state.discover(scope, item, path, undefined, at);
    latestObservation.set(key, observedAt);
  }
  return { sources, fullSources };
}
