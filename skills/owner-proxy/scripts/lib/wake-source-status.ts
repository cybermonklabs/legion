import { asObject } from "./json.ts";
import type { SourceObservation } from "./wake-checkpoint.ts";
import type { SourceReadFailures } from "./wake-source-failures.ts";
import type { SourceRead, SourceReadPath } from "./wake-source-receipts.ts";
import type { Discovery, WakeEntry, WakeScope } from "./wake-state.ts";

export type SourceStatus = Record<string, unknown> & { ok: boolean; count: number; error?: string };
export type CompletedReads = Partial<Record<SourceReadPath, SourceRead>>;
export type SourceHistory = Pick<WakeEntry, "at"> & { sources?: unknown };

function readStatus(status: Record<string, unknown> | null | undefined, path: SourceReadPath) {
  if (path === "waiting_read") return asObject(status?.waiting_read) ?? status;
  return asObject(status?.[path === "gap" ? "gap_read" : path]);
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
  at: string
): SourceStatus {
  failures.add(
    { at, kind: scope.kind, cause: reason, read: `The ${scope.kind} ${path} read` },
    previousFailed
  );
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
  const { result, at, invalidItems } = read;
  const previousFailed = previous?.ok === false;
  if (!result.ok) return unavailable(failures, scope, path, result.error, previousFailed, at);
  const { items, ...metadata } = result;
  if (
    !invalidItems &&
    result.count === 0 &&
    result.emptyConfirmed !== true &&
    typeof lastGood?.count === "number" &&
    lastGood.count > 0
  ) {
    return unavailable(
      failures,
      scope,
      path,
      "Source returned no items after a populated read",
      previousFailed,
      at
    );
  }
  if (observations) observe(scope, path, read, previous, observations);
  if (typeof result.partialError === "string") {
    const failure = unavailable(failures, scope, path, result.partialError, previousFailed, at);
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
  const lastGood = snapshots.findLast((result) => result?.ok === true) ?? undefined;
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
  if (gap) {
    const recovered = accept(
      failures,
      scope,
      "gap",
      gap,
      readStatus(last, "gap"),
      status?.ok ? status : lastGood,
      observations
    );
    status = status ? { ...recovered, waiting_read: status, gap_read: recovered } : recovered;
  }
  if (reconcile) {
    const full = accept(
      failures,
      scope,
      "reconcile",
      reconcile,
      readStatus(last, "reconcile"),
      status?.ok ? status : lastGood,
      observations
    );
    status = { ...(status ?? full), reconcile: full };
  }
  return status;
}
