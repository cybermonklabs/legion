import type { GitHubReadObservation, SourceResult } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { asObject, field } from "./json.ts";
import {
  observationKey,
  type SourceObservation,
  type WakeSourceCheckpoints,
} from "./wake-checkpoint.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";
import { configuredDispatchDecide } from "./wake-grants.ts";
import { SourceReadFailures } from "./wake-source-failures.ts";
import { scopedRead } from "./wake-source-inputs.ts";
import type { SourceRead, SourceReadPath } from "./wake-source-receipts.ts";
import {
  type CompletedReads,
  collectRecoveredObservations,
  readStatus,
  reportGitHubSourceReads,
  type SourceHistory,
  type SourceStatus,
  sourceStatusHealthy,
  summarizeSource,
} from "./wake-source-status.ts";
import { type Discovery, lastOf, type WakeScope, type WakeState } from "./wake-state.ts";

export type { SourceStatus } from "./wake-source-status.ts";

const RECONCILE_MS = 24 * 60 * 60_000;

interface PendingSource {
  scope: WakeScope;
  waiting: Promise<SourceRead>;
  full?: Promise<SourceRead>;
  gap?: Promise<SourceRead>;
}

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

function priorContinuation(
  state: WakeState,
  scope: WakeScope,
  path: SourceReadPath,
  history: readonly SourceHistory[]
): unknown {
  const previous = history.findLast(
    ({ sources }) => readStatus(asObject(asObject(sources)?.[scope.kind]), path)?.ok === true
  );
  const lastGood = readStatus(asObject(asObject(previous?.sources)?.[scope.kind]), path);
  const scan = field(lastGood?.partial, "continuation");
  if (scope.kind !== "code_owner_reviews") return scan;

  const after = previous ? state.records.findLastIndex((entry) => entry === previous) : -1;
  const eventHistory = new Map<string, unknown>();
  for (const entry of state.records.slice(after + 1)) {
    if (entry.type !== "wake" || (after === -1 && previous && entry.at < previous.at)) continue;
    const checkpoint = entry.github_review_history;
    const item = field(checkpoint, "item");
    if (typeof item === "string") eventHistory.set(item, field(checkpoint, "continuation"));
  }
  return eventHistory.size ? { scan, event_history: Object.fromEntries(eventHistory) } : scan;
}

async function read(
  { runtime }: WakeState,
  scope: WakeScope,
  method: "full" | "waiting",
  continuation: unknown
): Promise<SourceRead> {
  checkWakeDeadline();
  const startedAt = (runtime.clock?.() ?? runtime.now).toISOString();
  const requests: GitHubReadObservation[] = [];
  let result: SourceResult;
  try {
    result = await scope[method](continuation, (observation) => requests.push(observation));
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    result = { ok: false, error: error instanceof Error ? error.message : String(error) };
  }
  checkWakeDeadline();
  const at = (runtime.clock?.() ?? runtime.now).toISOString();
  if (result.ok && (!Array.isArray(result.items) || result.count !== result.items.length)) {
    result = { ok: false, error: "Source count does not match its keys" };
  }
  return { result, at, startedAt, ...(requests.length > 0 && { requests }) };
}

function recoverReads(
  state: WakeState,
  checkpoints: WakeSourceCheckpoints,
  history: SourceHistory[],
  observations: SourceObservation[]
) {
  const wakes = new Map<string, Map<string, CompletedReads>>();
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  for (const receipt of checkpoints.resumedReads.sort((a, b) => a.at.localeCompare(b.at))) {
    const sources = wakes.get(receipt.wakeAt) ?? new Map<string, CompletedReads>();
    const reads = sources.get(receipt.kind) ?? {};
    reads[receipt.path] = receipt;
    sources.set(receipt.kind, reads);
    wakes.set(receipt.wakeAt, sources);
  }
  const notices: ProxyFailure[] = [];
  const statuses: { kind: string; reads: CompletedReads; status: SourceStatus }[] = [];
  for (const [at, recovered] of [...wakes].sort(([a], [b]) => a.localeCompare(b))) {
    const failures = new SourceReadFailures();
    const sources: Record<string, SourceStatus> = {};
    const previous = history.filter((entry) => entry.at <= at);
    for (const scope of state.runtime.sources) {
      const reads = recovered.get(scope.kind);
      if (!reads) continue;
      const status = summarizeSource(scope, reads, previous, failures);
      if (status) {
        sources[scope.kind] = status;
        statuses.push({ kind: scope.kind, reads, status });
      }
    }
    history.push({ at, sources });
    history.sort((a, b) => a.at.localeCompare(b.at));
    notices.push(...failures.notices(at));
  }
  for (const receipt of checkpoints.resumedReads) {
    const scope = scopes.get(receipt.kind);
    if (!scope) continue;
    const previous = history.filter(({ at }) => at < receipt.wakeAt);
    collectRecoveredObservations(scope, receipt.path, receipt, previous, observations);
  }
  return { notices, statuses };
}

export function startSourceReads(state: WakeState, checkpoints: WakeSourceCheckpoints) {
  const history: SourceHistory[] = state.records.filter(({ type }) => type === "wake");
  const observations = [...checkpoints.resumed];
  const recovered = recoverReads(state, checkpoints, history, observations);
  const firstReads = new Map<string, { path: Discovery; at: string }>();
  for (const { scope, item, path, at } of observations) {
    const key = observationKey(scope.kind, item);
    const previous = firstReads.get(key);
    if (!previous || at < previous.at) firstReads.set(key, { path, at });
  }
  const legacyDispatch = process.env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN !== undefined;
  const deferredReads: (() => void)[] = [];
  const observe = async (scope: WakeScope, path: SourceReadPath) => {
    const { read: response } = scopedRead(
      scope,
      await read(
        state,
        scope,
        path === "reconcile" ? "full" : "waiting",
        priorContinuation(state, scope, path, history)
      )
    );
    const { result, at } = response;
    if (result.ok) {
      for (const item of result.items) {
        const key = observationKey(scope.kind, item);
        const previous = firstReads.get(key);
        if (!previous || at < previous.at) firstReads.set(key, { path, at });
      }
    }
    await checkpoints.capture(scope, path, response);
    return response;
  };
  const reads: PendingSource[] = state.runtime.sources.map((scope) => {
    let waiting: Promise<SourceRead>;
    const kind = DISPATCH_KINDS.find((kind) => kind === scope.kind);
    if (kind && (legacyDispatch || configuredDispatchDecide(kind, state.runtime.config))) {
      const { promise, resolve } = Promise.withResolvers<SourceRead>();
      deferredReads.push(() => resolve(observe(scope, "waiting_read")));
      waiting = promise;
    } else {
      waiting = observe(scope, "waiting_read");
    }
    const full = needsFullRead(state, scope)
      ? scope.fullFromWaiting
        ? waiting
        : waiting.then(() => observe(scope, "reconcile"))
      : undefined;
    void waiting.catch(() => {});
    void full?.catch(() => {});
    return { scope, waiting, full };
  });
  state.firstSourceObservation = (kind, item, at) => {
    const first = firstReads.get(observationKey(kind, item));
    return first && first.at <= at ? first : undefined;
  };
  return {
    startDeferredReads() {
      for (const start of deferredReads) start();
    },
    readGap() {
      for (const source of reads) {
        if (DISPATCH_KINDS.some((kind) => kind === source.scope.kind)) {
          source.gap ??= source.waiting.then(() => observe(source.scope, "gap"));
          void source.gap.catch(() => {});
        }
      }
    },
    async reportRecoveredFailures() {
      await checkpoints.reportIssues();
      for (const { kind, reads, status } of recovered.statuses) {
        await reportGitHubSourceReads(state, kind, status, reads);
      }
      for (const failure of recovered.notices) await state.report(failure);
    },
    async collect() {
      const result = await collectSources(state, reads, history, observations);
      await checkpoints.reportIssues();
      return result;
    },
  };
}

async function collectSources(
  state: WakeState,
  reads: readonly PendingSource[],
  history: readonly SourceHistory[],
  observations: SourceObservation[]
) {
  const sources: Record<string, SourceStatus> = {};
  const fullSources: string[] = [];
  for (const { scope, waiting: waitingRead, full: fullRead, gap } of reads) {
    const completed = {
      waiting_read: await waitingRead,
      gap: await gap,
      reconcile: await fullRead,
    };
    const status = summarizeSource(scope, completed, history, state.sourceFailures, observations);
    if (status) {
      sources[scope.kind] = status;
      await reportGitHubSourceReads(state, scope.kind, status, completed);
      const reconciled = asObject(status.reconcile);
      if (reconciled && sourceStatusHealthy(reconciled)) fullSources.push(scope.kind);
    }
  }
  for (const failure of state.sourceFailures.notices(state.at)) await state.report(failure);
  return { sources, fullSources, observations };
}
