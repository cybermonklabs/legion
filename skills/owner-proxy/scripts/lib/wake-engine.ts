import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { replayEvents } from "./wake-events.ts";
import { readSources, type SourceStatus } from "./wake-sources.ts";
import { lastOf, type WakeRuntime, WakeState } from "./wake-state.ts";
import { listWork, reportDeadlines } from "./wake-work.ts";

export type { WakeEntry, WakeRuntime, WakeScope } from "./wake-state.ts";

export interface WakeResult {
  wake: string | null;
  cursor: number | null;
  sources: Record<string, SourceStatus>;
  in_flight?: WorkItem[];
  work: WorkItem[];
  running: number;
  limit: number;
  reports: ProxyFailure[];
  stopped?: boolean;
}

export async function runWake(runtime: WakeRuntime): Promise<WakeResult> {
  const state = new WakeState(runtime);
  const start = lastOf(state.records, "start");
  const stop = lastOf(state.records, "stop");
  const stopped = stop !== undefined && (start === undefined || stop.at >= start.at);
  if (stopped || runtime.sources.length === 0) {
    const last = lastOf(state.records, "cursor")?.cursor;
    return { wake: null, cursor: typeof last === "number" ? last : null, sources: {}, work: [], running: 0, limit: 4, reports: [], stopped };
  }
  const { cursor, gap } = await replayEvents(state);
  const { sources, fullSources } = await readSources(state, gap);
  await state.applyOwnerHolds();
  const work = await listWork(state);
  await reportDeadlines(state, [...work.work, ...work.in_flight]);
  const wake = await state.append({
    kind: "proxy", type: "wake", cursor, sources, ...work, full: fullSources.length > 0, full_sources: fullSources,
  });
  return { wake: wake.id, cursor, sources, ...work, reports: state.reports };
}
