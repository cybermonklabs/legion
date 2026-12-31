import { asObject } from "./json.ts";
import type { SourceObservation } from "./wake-checkpoint.ts";
import type { SourceReadFailures } from "./wake-source-failures.ts";
import type { SourceRead, SourceReadPath } from "./wake-source-receipts.ts";
import type { Discovery, WakeEntry, WakeScope } from "./wake-state.ts";

export type SourceStatus = Record<string, unknown> & { ok: boolean; count: number; error?: string };
export type CompletedReads = Partial<Record<SourceReadPath, SourceRead>>;
export type SourceHistory = Pick<WakeEntry, "at"> & { sources?: unknown };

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
  path: Discovery,
  { result, at, startedAt, invalidItems }: SourceRead,
  previousFailed: boolean,
  lastGood: Record<string, unknown> | undefined,
  observations?: SourceObservation[]
): SourceStatus {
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
  if (observations) {
    for (const item of items) {
      if (scope.mode(item.project) !== "off") observations.push({ scope, path, item, at, startedAt });
    }
  }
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
      (asObject(last?.waiting_read) ?? last)?.ok === false,
      lastGood,
      observations
    );
  if (gap) {
    const recovered = accept(
      failures,
      scope,
      "gap",
      gap,
      asObject(last?.gap_read)?.ok === false,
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
      asObject(last?.reconcile)?.ok === false,
      status?.ok ? status : lastGood,
      observations
    );
    status = { ...(status ?? full), reconcile: full };
  }
  return status;
}
