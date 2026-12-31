import type { ShadowDispatchFallback } from "../kinds/dispatch/shadow-compat.ts";
import { GitHubSourceDeadline } from "../kinds/github/source-deadline.ts";
import { observedGitHubFailure, reportGitHubRequests } from "../kinds/github/source-observation.ts";
import {
  type GitHubReadObservation,
  type JsonValue,
  registeredKind,
  type Source,
  sourceScopeForMode,
  type WorkItem,
} from "../kinds/registry.ts";
import { effectiveMode, KINDS, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { field } from "./json.ts";
import { discoverObservations, WakeSourceCheckpoints } from "./wake-checkpoint.ts";
import { checkWakeDeadline, WakeDeadlineExceeded, withWakeDeadline } from "./wake-deadline.ts";
import { initializeDispatchCursor, prefetchEvents } from "./wake-event-start.ts";
import { replayEvents } from "./wake-events.ts";
import { reportDeadlines, reportJudgmentFailures } from "./wake-notices.ts";
import { administrativeAskFilter, applyOwnerHolds } from "./wake-owner-holds.ts";
import { retryWakeReports } from "./wake-reports.ts";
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
    waiting: (continuation, observeGitHubRead) =>
      source.readWaiting({ ...scope, observeGitHubRead }, continuation),
    full: (continuation, observeGitHubRead) =>
      source.readFull({ ...scope, observeGitHubRead }, continuation),
    fullFromWaiting: source.fullFromWaiting,
    fromEvent: fromEvent ? (event) => fromEvent(event, scope) : undefined,
    readGitHubEvent: readGitHubEvent
      ? (delivery, continuation, observeGitHubRead) =>
          readGitHubEvent({ ...scope, observeGitHubRead }, delivery, continuation)
      : undefined,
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
  const reviewItem =
    delivery && `https://github.com/${delivery.repository.toLowerCase()}/pull/${delivery.number}`;
  const priorHistory = reviewItem
    ? state.records.findLast(
        (entry) =>
          entry.type === "wake" && field(entry.github_review_history, "item") === reviewItem
      )
    : undefined;
  const priorContinuation = field(priorHistory?.github_review_history, "continuation");
  const reads = delivery ? undefined : startSourceReads(state, checkpoints);
  const eventPage = reads && prefetchEvents(state);
  checkWakeDeadline();
  const requests: GitHubReadObservation[] = [];
  const review =
    delivery && source?.readGitHubEvent
      ? source
          .readGitHubEvent(delivery, priorContinuation, (read) => requests.push(read))
          .then(
            async (result) => {
              checkWakeDeadline();
              const at = (runtime.clock?.() ?? runtime.now).toISOString();
              if (result.item) await checkpoints.save(source, "event", at, [result.item]);
              return { ...result, at };
            },
            (error: unknown) => ({ error, at: (runtime.clock?.() ?? runtime.now).toISOString() })
          )
      : undefined;
  if (review) void review.catch(() => {});
  if (reads) await initializeDispatchCursor(state);
  await retryWakeReports(state);
  checkWakeDeadline();
  await runtime.reportActiveGrants?.(state);
  checkWakeDeadline();
  const priorCursor = lastOf(state.records, "cursor")?.cursor;
  let cursor = typeof priorCursor === "number" ? priorCursor : null;
  let sources: WakeResult["sources"] = {};
  let fullSources: string[] = [];
  let eventProjectAmbiguities: Record<string, readonly string[]> | undefined;
  let eventHistory: { item: string; continuation: JsonValue } | undefined;
  if (delivery) {
    const observed = await review;
    checkWakeDeadline();
    const observations = checkpoints.resumed;
    if (source && reviewItem && observed) {
      const read = `The review event for ${delivery.repository}#${delivery.number}`;
      const readScope = { kind: source.kind, path: "event" as const, item: reviewItem };
      const exactFailures = await reportGitHubRequests(
        state,
        source.kind,
        observed.at,
        requests,
        reviewItem
      );
      if ("error" in observed) {
        if (observed.error instanceof WakeDeadlineExceeded) throw observed.error;
        const reason =
          observed.error instanceof Error ? observed.error.message : String(observed.error);
        const skipped =
          observed.error instanceof GitHubSourceDeadline && observed.error.path === undefined;
        if (!skipped && !observedGitHubFailure(exactFailures, reason)) {
          await state.observeGitHubRead(readScope, {
            read: "callback",
            at: observed.at,
            message: `${read} could not be read: ${reason}`,
          });
        }
      } else {
        eventHistory = { item: reviewItem, continuation: observed.continuation ?? null };
        if (observed.failure && !observedGitHubFailure(exactFailures, observed.failure)) {
          const revision = observed.item?.revision ?? field(observed.continuation, "revision");
          const history =
            observed.continuation ??
            (revision === field(priorContinuation, "revision") ? priorContinuation : undefined);
          const page = field(history, "page");
          await state.observeGitHubRead(readScope, {
            read: [
              "history",
              typeof revision === "string" ? revision : null,
              typeof page === "number" ? page : 1,
            ],
            at: observed.at,
            message: `${read} could not read request history: ${observed.failure}`,
          });
        } else if (!observed.failure && observed.item?.arrived && !observed.continuation) {
          await state.observeGitHubRead(readScope, { recovered: true });
        }
        if (observed.projectAmbiguity) {
          eventProjectAmbiguities = {
            [delivery.repository.toLowerCase()]: observed.projectAmbiguity,
          };
        }
        if (observed.item) {
          observations.push({ scope: source, item: observed.item, at: observed.at, path: "event" });
        }
      }
    }
    await discoverObservations(state, observations);
  } else if (reads) {
    reads.startDeferredReads();
    cursor = await replayEvents(state, reads.readGap, eventPage);
    ({ sources, fullSources } = await reads.collect());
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
  const wake = await state.append({
    kind: "proxy",
    type: "wake",
    cursor,
    sources,
    ...(eventProjectAmbiguities && { project_ambiguities: eventProjectAmbiguities }),
    ...(eventHistory && { github_review_history: eventHistory }),
    ...(state.githubReadRecoveries.length > 0 && {
      github_read_recoveries: state.githubReadRecoveries,
    }),
    ...work,
    full: fullSources.length > 0,
    full_sources: fullSources,
    ...(checkpoints.ids.length && { source_checkpoints: checkpoints.ids }),
  });
  return { wake: wake.id, cursor, sources, ...work, reports: state.reports };
}
