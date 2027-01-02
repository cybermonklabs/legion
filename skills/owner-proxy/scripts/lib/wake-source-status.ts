import { asObject } from "./json.ts";
import type { SourceObservation } from "./wake-checkpoint.ts";
import { hasSourceReadFailure } from "./wake-read-observations.ts";
import type { SourceReadFailures } from "./wake-source-failures.ts";
import type { SourceRead, SourceReadPath } from "./wake-source-receipts.ts";
import type { Discovery, WakeEntry, WakeScope } from "./wake-state.ts";

export type SourceStatus = Record<string, unknown> & { ok: boolean; count: number; error?: string };
export type CompletedReads = Partial<Record<SourceReadPath, SourceRead>>;
export type SourceHistory = Pick<WakeEntry, "at"> & {
  sources?: unknown;
  source_named_history?: unknown;
};

export function readStatus(
  status: Record<string, unknown> | null | undefined,
  path: SourceReadPath
) {
  if (path === "waiting_read") return asObject(status?.waiting_read) ?? status;
  return asObject(status?.[path === "gap" ? "gap_read" : path]);
}

export function sourceStatusHealthy(
  status: Record<string, unknown> | null | undefined
): status is Record<string, unknown> & { ok: true } {
  return status?.ok === true && status.partial === undefined;
}

export function collectRecoveredObservations(
  scope: WakeScope,
  path: SourceReadPath,
  read: SourceRead,
  history: readonly SourceHistory[],
  observations: SourceObservation[]
): void {
  const last = history
    .map(({ sources }) => asObject(asObject(sources)?.[scope.kind]))
    .findLast((status) => status !== null);
  observe(scope, path, read, readStatus(last, path), observations);
}

function observe(
  scope: WakeScope,
  path: SourceReadPath,
  { result, at, startedAt }: SourceRead,
  previous: Record<string, unknown> | undefined | null,
  observations: SourceObservation[]
): void {
  if (!result.ok) return;
  const sourceFailure =
    previous?.ok === false && typeof previous.error === "string" ? previous.error : undefined;
  for (const item of result.items) {
    if (scope.mode(item.project) !== "off") {
      observations.push({ scope, path, item, at, startedAt, sourceFailure });
    }
  }
}

function unavailable(
  failures: SourceReadFailures,
  scope: WakeScope,
  path: Discovery,
  reason: string,
  previousFailed: boolean,
  at: string,
  requests: SourceRead["requests"]
): SourceStatus {
  if (!hasSourceReadFailure(requests, reason)) {
    failures.add(
      { at, kind: scope.kind, cause: reason, read: `The ${scope.kind} ${path} read` },
      previousFailed
    );
  }
  return { ok: false, count: 0, error: reason, at };
}

function accept(
  failures: SourceReadFailures,
  scope: WakeScope,
  path: SourceReadPath,
  read: SourceRead,
  previous: Record<string, unknown> | undefined | null,
  lastGood: Record<string, unknown> | undefined,
  observations?: SourceObservation[]
): SourceStatus {
  const { result, at, invalidItems, requests } = read;
  const previousFailed = previous?.ok === false || previous?.partial !== undefined;
  if (!result.ok)
    return unavailable(failures, scope, path, result.error, previousFailed, at, requests);
  const { items, ...metadata } = result;
  const population = result.population_count ?? result.count;
  const priorPopulation = lastGood?.population_count ?? lastGood?.count;
  if (
    !result.partial &&
    !invalidItems &&
    population === 0 &&
    result.emptyConfirmed !== true &&
    typeof priorPopulation === "number" &&
    priorPopulation > 0
  ) {
    return unavailable(
      failures,
      scope,
      path,
      "Source returned no items after a populated read",
      previousFailed,
      at,
      requests
    );
  }
  if (observations) observe(scope, path, read, previous, observations);
  for (const reason of new Set(result.partial?.failures)) {
    unavailable(failures, scope, path, reason, previousFailed, at, requests);
  }
  if (typeof result.partialError === "string") {
    const failure = unavailable(
      failures,
      scope,
      path,
      result.partialError,
      previousFailed,
      at,
      requests
    );
    return { ...metadata, ...failure, count: result.count };
  }
  if (invalidItems)
    return { ...metadata, ok: false, error: "Source checkpoint has invalid items", at };
  return { ...metadata, at };
}

export function summarizeSource(
  scope: WakeScope,
  reads: CompletedReads,
  history: readonly SourceHistory[],
  failures: SourceReadFailures,
  observations?: SourceObservation[]
) {
  const snapshots = history.map((entry) => asObject(asObject(entry.sources)?.[scope.kind]));
  const last = snapshots.findLast((result) => result !== null);
  const lastGood = snapshots.findLast(sourceStatusHealthy);
  const { waiting_read, gap, reconcile } = reads;
  let status =
    waiting_read &&
    accept(
      failures,
      scope,
      "waiting_read",
      waiting_read,
      readStatus(last, "waiting_read"),
      lastGood,
      observations
    );
  const waitingStatus = status;
  if (gap) {
    const recovered = accept(
      failures,
      scope,
      "gap",
      gap,
      readStatus(last, "gap"),
      sourceStatusHealthy(status) ? status : lastGood,
      observations
    );
    status = status ? { ...recovered, waiting_read: status, gap_read: recovered } : recovered;
  }
  if (reconcile) {
    if (reconcile === waiting_read && waitingStatus)
      return { ...(status ?? waitingStatus), reconcile: waitingStatus };
    const full = accept(
      failures,
      scope,
      "reconcile",
      reconcile,
      readStatus(last, "reconcile"),
      sourceStatusHealthy(status) ? status : lastGood,
      observations
    );
    status = { ...(status ?? full), reconcile: full };
  }
  return status;
}
