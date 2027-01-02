import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { flushWakeReports } from "./report-planned-delivery.ts";
import { ReportLockContention } from "./run-report-file.ts";
import {
  discoverObservations,
  type SourceObservation,
  WakeSourceCheckpoints,
} from "./wake-checkpoint.ts";
import { checkWakeDeadline, WakeDeadlineExceeded, withWakeDeadline } from "./wake-deadline.ts";
import { initializeDispatchCursor, prefetchEvents } from "./wake-event-start.ts";
import { replayEvents } from "./wake-events.ts";
import { reportJudgmentFailures } from "./wake-judgment-failures.ts";
import { type NamedWakeRead, readNamedSource } from "./wake-named-source.ts";
import { reportDeadlines } from "./wake-notices.ts";
import { administrativeAskFilter, applyOwnerHolds } from "./wake-owner-holds.ts";
import { WakeReadObservations } from "./wake-read-observations.ts";
import { prepareWakeReports, retryWakeReports } from "./wake-reports.ts";
import { sourceStatusHealthy } from "./wake-source-status.ts";
import { type SourceStatus, startSourceReads } from "./wake-sources.ts";
import { lastOf, type WakeRuntime, WakeState } from "./wake-state.ts";
import { listWork } from "./wake-work.ts";

export { scopeSource } from "./wake-source-scope.ts";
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
  deadline_exceeded?: true;
}

export function expiredWake(state?: WakeState): WakeResult {
  const cursor = state && lastOf(state.records, "cursor")?.cursor;
  return {
    wake: null,
    cursor: typeof cursor === "number" ? cursor : null,
    sources: {},
    work: [],
    running: 0,
    limit: 4,
    reports: state ? [...state.reports] : [],
    deadline_exceeded: true,
  };
}

export async function runWake(runtime: WakeRuntime): Promise<WakeResult> {
  let state: WakeState | undefined;
  try {
    return await withWakeDeadline(runtime, async () => {
      const current = new WakeState(runtime);
      state = current;
      prepareWakeReports(current.at);
      let result: WakeResult;
      try {
        result = await runWakePhases(current);
      } catch (error) {
        if (!(error instanceof WakeDeadlineExceeded)) {
          await flushWakeReports(current).catch((failed: unknown) => console.error(String(failed)));
        }
        throw error;
      }
      const healthy = new Set<string>();
      if (result.wake && !runtime.githubDelivery) {
        for (const [kind, source] of Object.entries(result.sources)) {
          if (
            sourceStatusHealthy(source) &&
            !Object.values(source).some((read) => {
              const status = asObject(read);
              return status && "ok" in status && !sourceStatusHealthy(status);
            })
          )
            healthy.add(kind);
        }
        if (healthy.size === runtime.sources.length) healthy.add("proxy");
      }
      try {
        await flushWakeReports(current, healthy);
      } catch (error) {
        if (!(error instanceof ReportLockContention)) throw error;
      }
      return result;
    });
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) return expiredWake(state);
    throw error;
  }
}

async function runWakePhases(state: WakeState): Promise<WakeResult> {
  const { runtime } = state;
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
  const checkpoints = new WakeSourceCheckpoints(state);
  const delivery = runtime.githubDelivery;
  const readObservations = new WakeReadObservations();
  const reads = delivery ? undefined : startSourceReads(state, checkpoints, readObservations);
  const eventPage = reads && prefetchEvents(state);
  const review = delivery && readNamedSource(state, delivery, checkpoints, readObservations);
  if (review) void review.catch(() => {});
  if (reads) {
    await initializeDispatchCursor(state);
    await reads.reportRecoveredFailures();
  }
  checkWakeDeadline();
  await runtime.reportActiveGrants?.(state);
  checkWakeDeadline();
  const priorCursor = lastOf(state.records, "cursor")?.cursor;
  let cursor = typeof priorCursor === "number" ? priorCursor : null;
  let sources: WakeResult["sources"] = {};
  let fullSources: string[] = [];
  let observations: SourceObservation[] = checkpoints.resumed;
  let named: NamedWakeRead | undefined;
  if (review) {
    named = await review;
    if (named.observation) observations.push(named.observation);
  } else if (reads) {
    reads.startDeferredReads();
    cursor = await replayEvents(state, reads.readGap, eventPage);
    const collected = await reads.collect();
    ({ sources, fullSources, observations } = collected);
  }
  const recoveries = await readObservations.report(state);
  const emitted = new Set(state.reports.flatMap(({ key }) => (key ? [key] : [])));
  await retryWakeReports(state, ({ key }) => !key || !emitted.has(key));
  await discoverObservations(state, observations);
  if (delivery) await checkpoints.reportIssues();
  checkWakeDeadline();
  const askRefs = (await runtime.beforeWork?.(state)) ?? [];
  if (reads) await reportJudgmentFailures(state);
  const remainsWithOwner = administrativeAskFilter(state.records, askRefs, state.ownerHolds);
  await applyOwnerHolds(state, remainsWithOwner);
  checkWakeDeadline();
  const eligibleOverdue = delivery ? new Set<string>() : await runtime.overdueWork?.(state);
  const { pendingSamples, ...work } = await listWork(state, eligibleOverdue, remainsWithOwner);
  await reportDeadlines(state, [...work.work, ...work.in_flight]);
  const wake = await state.append({
    kind: "proxy",
    type: "wake",
    cursor,
    sources,
    ...(named?.history && { source_named_history: named.history }),
    ...(named?.ambiguities && { project_ambiguities: named.ambiguities }),
    ...(recoveries.length > 0 && { source_read_recoveries: recoveries }),
    ...work,
    ...(pendingSamples.length > 0 && { sample_pending: pendingSamples }),
    full: fullSources.length > 0,
    full_sources: fullSources,
    ...(checkpoints.ids.length && { source_checkpoints: checkpoints.ids }),
  });
  return { wake: wake.id, cursor, sources, ...work, reports: state.reports };
}
