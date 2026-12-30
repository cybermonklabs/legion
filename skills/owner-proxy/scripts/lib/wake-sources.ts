import type { SourcePartial, SourceResult } from "../kinds/registry.ts";
import { asObject, field } from "./json.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";
import {
  type Discovery,
  lastOf,
  sourceSnapshot,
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
  scope: WakeScope,
  method: "full" | "waiting",
  previousGood?: Record<string, unknown>
): Promise<SourceResult> {
  try {
    return await scope[method](field(previousGood?.partial, "continuation"));
  } catch (error) {
    return { ok: false, error: error instanceof Error ? error.message : String(error) };
  }
}

async function unavailable(
  state: WakeState,
  scope: WakeScope,
  path: Discovery,
  reason: string,
  previous: Record<string, unknown> | undefined
): Promise<SourceStatus> {
  await state.report({
    type: "source_unreadable",
    kind: scope.kind,
    key: `source_unreadable:${scope.kind}:${path}:${state.at}`,
    message: `The ${scope.kind} ${path} read failed: ${reason}`,
  });
  if (previous?.ok === false) {
    await state.report({
      type: "source_unreadable_twice",
      kind: scope.kind,
      key: `source_unreadable_twice:${scope.kind}:${state.at}`,
      message: `${scope.kind} failed twice in succession. Its current ${path} read failed: ${reason}`,
    });
  }
  return { ok: false, count: 0, error: reason, at: state.at };
}

async function accept(
  state: WakeState,
  scope: WakeScope,
  path: Discovery,
  result: SourceResult,
  previous: Record<string, unknown> | undefined,
  lastGood: Record<string, unknown> | undefined
): Promise<SourceStatus> {
  if (!result.ok) return unavailable(state, scope, path, result.error, previous);
  const { items, ...metadata } = result;
  if (!Array.isArray(items) || result.count !== items.length) {
    return unavailable(state, scope, path, "Source count does not match its keys", previous);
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
      previous
    );
  }
  for (const item of items) await state.discover(scope, item, path);
  return { ...metadata, at: state.at };
}

export async function readSources(state: WakeState, gap: boolean) {
  const sources: Record<string, SourceStatus> = {};
  const fullSources: string[] = [];
  const previousWakes = state.records.filter(({ type }) => type === "wake");
  for (const scope of state.runtime.sources) {
    const snapshots = previousWakes.map((entry) => sourceSnapshot(entry, scope.kind));
    const last = snapshots.findLast((result) => result !== undefined);
    const lastGood = snapshots.findLast((result) => result?.ok === true);
    const recovered =
      gap && DISPATCH_KINDS.some((kind) => kind === scope.kind)
        ? await accept(state, scope, "gap", await read(scope, "waiting", lastGood), last, lastGood)
        : undefined;
    let waiting = await accept(
      state,
      scope,
      "waiting_read",
      await read(scope, "waiting", recovered?.ok ? recovered : lastGood),
      recovered ?? last,
      recovered?.ok ? recovered : lastGood
    );
    if (recovered) waiting = { ...waiting, gap_read: recovered };
    if (needsFullRead(state, scope)) {
      const lastFull = snapshots
        .map((snapshot) => asObject(snapshot?.reconcile))
        .findLast((snapshot) => snapshot?.ok === true);
      const full = scope.fullFromWaiting
        ? waiting
        : await accept(
            state,
            scope,
            "reconcile",
            await read(scope, "full", lastFull ?? undefined),
            waiting,
            waiting.ok ? waiting : lastGood
          );
      if (full.ok && !full.partial) fullSources.push(scope.kind);
      waiting = { ...waiting, reconcile: full };
    }
    sources[scope.kind] = waiting;
  }
  return { sources, fullSources };
}
