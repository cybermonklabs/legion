import type { JsonValue, WorkItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { field } from "./json.ts";
import { prefetchEvents } from "./wake-event-start.ts";
import { replayEvents } from "./wake-events.ts";
import {
  isActNotice,
  reportActNotices,
  reportDeadlines,
  reportJudgmentFailures,
} from "./wake-notices.ts";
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
    await retryWakeReports(state, isActNotice);
    await reportActNotices(state);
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
  const delivery = runtime.githubDelivery;
  const source = delivery && runtime.sources.find((scope) => scope.kind === "code_owner_reviews");
  const reviewItem =
    delivery && `https://github.com/${delivery.repository.toLowerCase()}/pull/${delivery.number}`;
  const priorHistory =
    reviewItem &&
    state.records.findLast(
      (entry) => entry.type === "wake" && field(entry.github_review_history, "item") === reviewItem
    );
  const reads = delivery ? undefined : startSourceReads(state);
  const eventPage = reads && prefetchEvents(state);
  const review =
    delivery &&
    source
      ?.readGitHubEvent?.(
        delivery,
        priorHistory ? field(priorHistory.github_review_history, "continuation") : undefined
      )
      .then(
        (result) => ({ ...result, at: (runtime.clock?.() ?? runtime.now).toISOString() }),
        (error: unknown) => ({ error })
      );
  await retryWakeReports(state);
  await reportActNotices(state);
  await runtime.reportActiveGrants?.(state);
  const priorCursor = lastOf(state.records, "cursor")?.cursor;
  let cursor = typeof priorCursor === "number" ? priorCursor : null;
  let sources: WakeResult["sources"] = {};
  let fullSources: string[] = [];
  let eventProjectAmbiguities: Record<string, readonly string[]> | undefined;
  let eventHistory: { item: string; continuation: JsonValue } | undefined;
  if (delivery) {
    if (source && review) {
      try {
        const observed = await review;
        if ("error" in observed) throw observed.error;
        if (reviewItem)
          eventHistory = { item: reviewItem, continuation: observed.continuation ?? null };
        if (observed.failure) {
          await state.report({
            kind: source.kind,
            type: "source_unreadable",
            message: `The review event for ${delivery.repository}#${delivery.number} could not read request history: ${observed.failure}`,
          });
        }
        if (observed.projectAmbiguity) {
          eventProjectAmbiguities = {
            [delivery.repository.toLowerCase()]: observed.projectAmbiguity,
          };
        }
        if (observed.item)
          await state.discover(source, observed.item, "event", undefined, observed.at);
      } catch (error) {
        await state.report({
          kind: source.kind,
          type: "source_unreadable",
          message: `The review event for ${delivery.repository}#${delivery.number} could not be read: ${String(error)}`,
        });
      }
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
  await reportDeadlines(state, [...work.work, ...work.in_flight]);
  const wake = await state.append({
    kind: "proxy",
    type: "wake",
    cursor,
    sources,
    ...(eventProjectAmbiguities && { project_ambiguities: eventProjectAmbiguities }),
    ...(eventHistory && { github_review_history: eventHistory }),
    ...work,
    full: fullSources.length > 0,
    full_sources: fullSources,
  });
  return { wake: wake.id, cursor, sources, ...work, reports: state.reports };
}
