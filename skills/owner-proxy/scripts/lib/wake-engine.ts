import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { prefetchEvents } from "./wake-event-start.ts";
import { replayEvents } from "./wake-events.ts";
import { reportDeadlines, reportJudgmentFailures } from "./wake-notices.ts";
import { administrativeAskFilter, applyOwnerHolds } from "./wake-owner-holds.ts";
import { retryWakeReports } from "./wake-reports.ts";
import { type SourceStatus, startSourceReads } from "./wake-sources.ts";
import { lastOf, type WakeRuntime, WakeState } from "./wake-state.ts";
import { listWork } from "./wake-work.ts";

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
  if (!start || stopped || runtime.sources.length === 0) {
    const last = lastOf(state.records, "cursor")?.cursor;
    return {
      wake: null,
      cursor: typeof last === "number" ? last : null,
      sources: {},
      work: [],
      running: 0,
      limit: 4,
      reports: [],
      stopped,
    };
  }
  const delivery = runtime.githubDelivery;
  const source = delivery && runtime.sources.find((scope) => scope.kind === "code_owner_reviews");
  const reads = delivery ? undefined : startSourceReads(state);
  const eventPage = reads && prefetchEvents(state);
  const review =
    delivery &&
    source?.readGitHubEvent?.(delivery).then(
      (item) => ({ item, at: (runtime.clock?.() ?? runtime.now).toISOString() }),
      (error: unknown) => ({ error, at: (runtime.clock?.() ?? runtime.now).toISOString() })
    );
  await retryWakeReports(state);
  await runtime.reportActiveGrants?.(state);
  const priorCursor = lastOf(state.records, "cursor")?.cursor;
  let cursor = typeof priorCursor === "number" ? priorCursor : null;
  let sources: WakeResult["sources"] = {};
  let fullSources: string[] = [];
  if (delivery) {
    if (source && review) {
      const observed = await review;
      const path = `github_event:${delivery.repository.toLowerCase()}#${delivery.number}` as const;
      try {
        if ("error" in observed) throw observed.error;
        if (observed.item)
          await state.discover(source, observed.item, "event", undefined, observed.at);
        state.sourceFailures.recordRead(source.kind, path, observed.at);
      } catch (error) {
        state.sourceFailures.recordRead(source.kind, path, observed.at, {
          cause: String(error),
          read: `The review event for ${delivery.repository}#${delivery.number}`,
        });
      }
      await state.sourceFailures.flush(state);
    }
  } else if (reads) {
    reads.startDeferredReads();
    cursor = await replayEvents(state, reads.readGap, eventPage);
    ({ sources, fullSources } = await reads.collect());
    await runtime.beforeWork?.(state);
    await reportJudgmentFailures(state);
  }
  const remainsWithOwner = administrativeAskFilter(state.records);
  await applyOwnerHolds(state, remainsWithOwner);
  const eligibleOverdue = delivery ? new Set<string>() : await runtime.overdueWork?.(state);
  const work = await listWork(state, eligibleOverdue, remainsWithOwner);
  await state.sourceFailures.flush(state);
  await reportDeadlines(state, [...work.work, ...work.in_flight]);
  const wake = await state.append({
    kind: "proxy",
    type: "wake",
    cursor,
    sources,
    ...(state.sourceFailures.eventRead && { dispatch_event_read: state.sourceFailures.eventRead }),
    ...state.sourceFailures.wakeFields(),
    ...work,
    full: fullSources.length > 0,
    full_sources: fullSources,
  });
  return { wake: wake.id, cursor, sources, ...work, reports: state.reports };
}
