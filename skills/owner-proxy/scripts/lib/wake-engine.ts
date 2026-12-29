import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { replayEvents } from "./wake-events.ts";
import {
  isActNotice,
  reportActNotices,
  reportDeadlines,
  reportJudgmentFailures,
} from "./wake-notices.ts";
import { administrativeAskFilter, applyOwnerHolds } from "./wake-owner-holds.ts";
import { retryWakeReports } from "./wake-reports.ts";
import { readSources, type SourceStatus } from "./wake-sources.ts";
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
  const idle = stopped || runtime.sources.length === 0;
  await retryWakeReports(state, idle ? isActNotice : undefined);
  await reportActNotices(state);
  if (idle) {
    const last = lastOf(state.records, "cursor")?.cursor;
    return {
      wake: null,
      cursor: typeof last === "number" ? last : null,
      sources: {},
      work: [],
      running: 0,
      limit: 4,
      reports: state.reports,
      stopped,
    };
  }
  await runtime.reportActiveGrants?.(state);
  const delivery = runtime.githubDelivery;
  const source = delivery && runtime.sources.find((scope) => scope.kind === "code_owner_reviews");
  let cursor: number | null;
  let sources: WakeResult["sources"];
  let fullSources: string[];
  let eventProjectAmbiguities: Record<string, readonly string[]> | undefined;
  if (delivery) {
    const prior = lastOf(state.records, "cursor")?.cursor;
    cursor = typeof prior === "number" ? prior : null;
    sources = {};
    fullSources = [];
    if (source?.readGitHubEvent) {
      try {
        const { item, projectAmbiguity } = await source.readGitHubEvent(delivery);
        if (projectAmbiguity) {
          eventProjectAmbiguities = { [delivery.repository.toLowerCase()]: projectAmbiguity };
        }
        if (item) await state.discover(source, item, "event");
      } catch (error) {
        await state.report({
          kind: source.kind,
          type: "source_unreadable",
          message: `The review event for ${delivery.repository}#${delivery.number} could not be read: ${String(error)}`,
        });
      }
    }
  } else {
    const replay = await replayEvents(state);
    cursor = replay.cursor;
    ({ sources, fullSources } = await readSources(state, replay.gap));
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
    ...(eventProjectAmbiguities && { project_ambiguities: eventProjectAmbiguities }),
    ...work,
    full: fullSources.length > 0,
    full_sources: fullSources,
  });
  return { wake: wake.id, cursor, sources, ...work, reports: state.reports };
}
