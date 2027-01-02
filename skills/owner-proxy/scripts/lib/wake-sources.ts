import type { ProxyFailure } from "./failure-report.ts";
import { asObject } from "./json.ts";
import {
  observationKey,
  type SourceObservation,
  type WakeSourceCheckpoints,
} from "./wake-checkpoint.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";
import { configuredDispatchDecide } from "./wake-grants.ts";
import type { WakeReadObservations } from "./wake-read-observations.ts";
import { SourceReadFailures } from "./wake-source-failures.ts";
import { scopedRead } from "./wake-source-inputs.ts";
import { priorSourceRead, readPopulation } from "./wake-source-progress.ts";
import type { SourceRead, SourceReadPath } from "./wake-source-receipts.ts";
import {
  type CompletedReads,
  collectRecoveredObservations,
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

function needsFullRead(
  state: WakeState,
  scope: WakeScope,
  history: readonly SourceHistory[]
): boolean {
  if (state.runtime.reconcile || priorSourceRead(scope.kind, "reconcile", history).incomplete)
    return true;
  const start = lastOf(state.records, "start");
  const previous = state.records.findLast((entry) => {
    if (entry.type !== "wake" || entry.full !== true) return false;
    if (Array.isArray(entry.full_sources)) return entry.full_sources.includes(scope.kind);
    return true;
  });
  if (!previous || (start && start.at > previous.at)) return true;
  return state.runtime.now.getTime() - Date.parse(previous.at) >= RECONCILE_MS;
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
  for (const [at, recovered] of [...wakes].sort(([a], [b]) => a.localeCompare(b))) {
    const failures = new SourceReadFailures();
    const sources: Record<string, SourceStatus> = {};
    const previous = history.filter((entry) => entry.at <= at);
    for (const scope of state.runtime.sources) {
      const reads = recovered.get(scope.kind);
      if (!reads) continue;
      const status = summarizeSource(scope, reads, previous, failures);
      if (status) sources[scope.kind] = status;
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
  return notices;
}

export function startSourceReads(
  state: WakeState,
  checkpoints: WakeSourceCheckpoints,
  readObservations: WakeReadObservations
) {
  const history: SourceHistory[] = state.records.filter(({ type }) => type === "wake");
  const observations = [...checkpoints.resumed];
  const recoveredNotices = recoverReads(state, checkpoints, history, observations);
  for (const receipt of checkpoints.resumedReads) {
    readObservations.add(receipt.kind, receipt.at, receipt.requests ?? []);
  }
  const firstReads = new Map<string, { path: Discovery; at: string }>();
  const remember = ({ scope, item, path, at }: SourceObservation) => {
    const key = observationKey(scope.kind, item);
    const previous = firstReads.get(key);
    if (!previous || at < previous.at) firstReads.set(key, { path, at });
  };
  for (const observation of observations) remember(observation);
  const legacyDispatch = process.env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN !== undefined;
  const deferredReads: (() => void)[] = [];
  const observe = async (scope: WakeScope, path: SourceReadPath) => {
    const { read: response } = scopedRead(
      scope,
      await readPopulation(state.runtime, scope, path, history, async (items, at, startedAt) => {
        for (const item of await checkpoints.save(scope, path, at, items, startedAt))
          remember({ scope, path, item, at });
      })
    );
    const { result, at } = response;
    readObservations.add(scope.kind, at, response.requests ?? []);
    if (result.ok) {
      for (const item of result.items) remember({ scope, path, item, at });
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
    const full = needsFullRead(state, scope, history)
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
      for (const failure of recoveredNotices) await state.report(failure);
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
    if (status) sources[scope.kind] = status;
    if (fullRead && sourceStatusHealthy(asObject(status?.reconcile))) fullSources.push(scope.kind);
  }
  for (const failure of state.sourceFailures.notices(state.at)) await state.report(failure);
  return { sources, fullSources, observations };
}
