import { Unreadable } from "../../lib/commands.ts";
import type { ProxyConfig } from "../../lib/config.ts";
import type { JsonValue, SourceItem, SourceResult } from "../registry.ts";
import type { GraphDeps } from "./deps.ts";
import type { GraphEntry } from "./entry.ts";
import { graphWake } from "./graph-wake.ts";
import { graphItemUrl } from "./keys.ts";
import { type GraphCandidate, graphCandidates } from "./listing.ts";
import { readGraphRecords } from "./records.ts";
import { withWakeLock } from "./wake-lock.ts";

// The engine lists an item when its revision changes, so the revision carries the
// kind's own reason to judge the record now. A record the kind has no work for keeps
// one revision while its hash stands, and the judge closes the engine's item at it.
export function engineRevision(
  sha256: string,
  candidate: GraphCandidate | undefined,
  mode: ProxyConfig["graph"]["mode"]
): JsonValue {
  if (candidate === undefined) return { sha256, work: null };
  const { reason, entry } = candidate;
  return { sha256, work: reason, entry: entry?.id ?? null, at: entry?.at ?? null, mode };
}

// The asks this kind made are its own (C-sources): the questions source leaves out every
// ask id one of the kind's records holds, whatever the record's state or a later verdict.
// A records read that fails throws, and the engine then leaves out no ask.
export async function graphAskClaims(
  config: ProxyConfig,
  deps: GraphDeps
): Promise<ReadonlySet<string>> {
  const entries = await readGraphRecords(deps.dispatchGet, config.graph.recordsProject);
  return new Set(
    entries.flatMap((e) => (e.act?.type === "ask" && e.act.ask_id !== null ? [e.act.ask_id] : []))
  );
}

export const WAKE_RUNNING = "another graph_items wake holds this state directory's wake lock";

// One graph read per wake: the waiting read, the reconcile read and the gap read of
// one scope all answer from it. Two wakes never read at once: the second is unreadable,
// as the removed runner's second wake was refused, and lists nothing.
export async function readGraphSource(config: ProxyConfig, deps: GraphDeps): Promise<SourceResult> {
  const held = await withWakeLock(deps.state, () => readLocked(config, deps));
  return held.held ? held.value : { ok: false, error: WAKE_RUNNING, reason: WAKE_RUNNING };
}

async function readLocked(config: ProxyConfig, deps: GraphDeps): Promise<SourceResult> {
  const graph = config.graph;
  let entries: GraphEntry[];
  try {
    entries = await readGraphRecords(deps.dispatchGet, graph.recordsProject);
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return { ok: false, error: error.message, reason: error.message };
  }
  const wake = await graphWake(graph, entries, { ...deps, get: deps.dispatchGet });
  if (wake === null) return { ok: true, count: 0, items: [] };
  const { record } = wake;
  if (!record.ok) {
    return {
      ok: false,
      error: record.reason,
      reason: record.reason,
      dispatch_actor: record.dispatch_actor,
    };
  }
  const listed = graphCandidates({ items: wake.items, entries, asks: wake.asks, now: deps.now() });
  const work = new Map(listed.candidates.map((c) => [c.item.path, c]));
  const first = new Map<string, string>();
  for (const entry of entries) if (!first.has(entry.item)) first.set(entry.item, entry.at);
  const items: SourceItem[] = wake.items.map((item) => ({
    item: graphItemUrl(graph.repository, item.path),
    project: graph.recordsProject,
    revision: engineRevision(item.sha256, work.get(item.path), graph.mode),
    arrived: first.get(item.path) ?? record.at,
    keys: [item.path],
  }));
  return {
    ok: true,
    count: items.length,
    items,
    // graphWake already checked a read that lists nothing against the records the last
    // readable wake listed; the engine takes that empty read as confirmed.
    ...(items.length === 0 ? { emptyConfirmed: true as const } : {}),
    owner: record.owner,
    waiting_on: record.waiting_on,
    listed: record.listed,
    running: record.running,
    waiting: record.waiting,
    dispatch_actor: record.dispatch_actor,
  };
}
