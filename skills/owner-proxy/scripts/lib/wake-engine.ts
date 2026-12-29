import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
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
  await retryWakeReports(state);
  await runtime.reportActiveGrants?.(state);
  const delivery = runtime.githubDelivery;
  const source = delivery && runtime.sources.find((scope) => scope.kind === "code_owner_reviews");
  let cursor: number | null;
  let sources: WakeResult["sources"];
  let fullSources: string[];
  if (delivery) {
    const prior = lastOf(state.records, "cursor")?.cursor;
    cursor = typeof prior === "number" ? prior : null;
    sources = {};
    fullSources = [];
    if (source?.readGitHubEvent) {
      try {
        const item = await source.readGitHubEvent(delivery);
        const observedAt = (runtime.clock?.() ?? runtime.now).toISOString();
        if (item) await state.discover(source, item, "event", undefined, observedAt);
      } catch (error) {
        await state.report({
          kind: source.kind,
          type: "source_unreadable",
          message: `The review event for ${delivery.repository}#${delivery.number} could not be read: ${String(error)}`,
        });
      }
    }
  } else {
    const reads = startSourceReads(state);
    cursor = await replayEvents(state, reads.readGap, reads.firstSeen);
    ({ sources, fullSources } = await reads.collect());
    await runtime.beforeWork?.(state);
    await reportJudgmentFailures(state);
  }
  const remainsWithOwner = administrativeAskFilter(state.records);
  await applyOwnerHolds(state, remainsWithOwner);
  const eligibleOverdue = delivery ? new Set<string>() : await runtime.overdueWork?.(state);
  const work = await listWork(state, eligibleOverdue, remainsWithOwner);
  await reportDeadlines(state, [...work.work, ...work.in_flight]);
  const wake = await state.append({
    kind: "proxy",
    type: "wake",
    cursor,
    sources,
    ...work,
    full: fullSources.length > 0,
    full_sources: fullSources,
  });
  return { wake: wake.id, cursor, sources, ...work, reports: state.reports };
}
