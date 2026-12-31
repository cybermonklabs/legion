import type { ShadowDispatchFallback } from "../kinds/dispatch/shadow-compat.ts";
import {
  registeredKind,
  type Source,
  sourceScopeForMode,
  type WorkItem,
} from "../kinds/registry.ts";
import { effectiveMode, KINDS, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { discoverObservations, WakeSourceCheckpoints } from "./wake-checkpoint.ts";
import { checkWakeDeadline, WakeDeadlineExceeded, withWakeDeadline } from "./wake-deadline.ts";
import { initializeDispatchCursor, prefetchEvents } from "./wake-event-start.ts";
import { replayEvents } from "./wake-events.ts";
import { reportDeadlines, reportJudgmentFailures } from "./wake-notices.ts";
import { administrativeAskFilter, applyOwnerHolds } from "./wake-owner-holds.ts";
import { beginWakeReports, flushWakeReports, retryWakeReports } from "./wake-reports.ts";
import { type SourceStatus, startSourceReads } from "./wake-sources.ts";
import { lastOf, type WakeRuntime, type WakeScope, WakeState } from "./wake-state.ts";
import { listWork } from "./wake-work.ts";

export type { WakeEntry, WakeRuntime, WakeScope } from "./wake-state.ts";

export function scopeSource(
  source: Source,
  config: ProxyConfig,
  records: () => readonly ProxyEntry[],
  claimedGraphAsks: () => Promise<ReadonlySet<string>>,
  dispatchFallback: ShadowDispatchFallback | undefined
): WakeScope | undefined {
  const kind = KINDS.find((candidate) => candidate === source.kind);
  const registration = registeredKind(source.kind);
  const mode: WakeScope["mode"] = kind
    ? (project) => effectiveMode(config, records(), kind, project)
    : () => (source.kind === "graph_items" ? config.graph.mode : "off");
  const scope = sourceScopeForMode(config, mode);
  if (source.kind === "approvals" || source.kind === "questions")
    scope.dispatchFallback = dispatchFallback;
  if (source.kind === "questions") scope.claimedGraphAsks = claimedGraphAsks;
  if (scope.projects?.length === 0) return undefined;
  const fromEvent = source.fromEvents;
  const readGitHubEvent = source.readGitHubEvent;
  const due = registration?.verdictDueMs;
  return {
    kind: source.kind,
    mode,
    cap: registration?.cap,
    verdictDueMs: typeof due === "function" ? due(config) : due,
    waiting: () => source.readWaiting(scope),
    full: () => source.readFull(scope),
    fromEvent: fromEvent ? (event) => fromEvent(event, scope) : undefined,
    readGitHubEvent: readGitHubEvent ? (delivery) => readGitHubEvent(scope, delivery) : undefined,
    allowsWork: source.scopeWork?.(scope),
  };
}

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
    return await withWakeDeadline(runtime, () => {
      state = new WakeState(runtime);
      beginWakeReports(state);
      return runWakePhases(state);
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
  const source = delivery && runtime.sources.find((scope) => scope.kind === "code_owner_reviews");
  const reads = delivery ? undefined : startSourceReads(state, checkpoints);
  const eventPage = reads && prefetchEvents(state);
  const review =
    delivery && source?.readGitHubEvent
      ? source.readGitHubEvent(delivery).then(
          async (item) => {
            const at = (runtime.clock?.() ?? runtime.now).toISOString();
            const [validItem] = item ? await checkpoints.save(source, "event", at, [item]) : [];
            return { item: validItem, at };
          },
          (error: unknown) => ({ error })
        )
      : undefined;
  if (review) void review.catch(() => {});
  if (reads) {
    await initializeDispatchCursor(state);
    await reads.reportRecoveredFailures();
  } else {
    await retryWakeReports(state);
  }
  checkWakeDeadline();
  await runtime.reportActiveGrants?.(state);
  checkWakeDeadline();
  const priorCursor = lastOf(state.records, "cursor")?.cursor;
  let cursor = typeof priorCursor === "number" ? priorCursor : null;
  let sources: WakeResult["sources"] = {};
  let fullSources: string[] = [];
  if (delivery) {
    const observed = await review;
    if (source && observed && "error" in observed) {
      if (observed.error instanceof WakeDeadlineExceeded) throw observed.error;
      await state.report({
        kind: source.kind,
        type: "source_unreadable",
        message: `The review event for ${delivery.repository}#${delivery.number} could not be read: ${String(observed.error)}`,
      });
    }
    const observations = checkpoints.resumed;
    if (source && observed && "item" in observed && observed.item) {
      observations.push({ scope: source, item: observed.item, at: observed.at, path: "event" });
    }
    await discoverObservations(state, observations);
    await checkpoints.reportIssues();
  } else if (reads) {
    reads.startDeferredReads();
    cursor = await replayEvents(state, reads.readGap, eventPage);
    const collected = await reads.collect();
    ({ sources, fullSources } = collected);
    const emitted = new Set(state.reports.flatMap(({ key }) => (key ? [key] : [])));
    await retryWakeReports(state, ({ key }) => !key || !emitted.has(key));
    await discoverObservations(state, collected.observations);
    checkWakeDeadline();
    await runtime.beforeWork?.(state);
    await reportJudgmentFailures(state);
  }
  const remainsWithOwner = administrativeAskFilter(state.records);
  await applyOwnerHolds(state, remainsWithOwner);
  checkWakeDeadline();
  const eligibleOverdue = delivery ? new Set<string>() : await runtime.overdueWork?.(state);
  const work = await listWork(state, eligibleOverdue, remainsWithOwner);
  await reportDeadlines(state, [...work.work, ...work.in_flight]);
  await flushWakeReports(state);
  const wake = await state.append({
    kind: "proxy",
    type: "wake",
    cursor,
    sources,
    ...work,
    full: fullSources.length > 0,
    full_sources: fullSources,
    ...(checkpoints.ids.length && { source_checkpoints: checkpoints.ids }),
  });
  return { wake: wake.id, cursor, sources, ...work, reports: state.reports };
}
