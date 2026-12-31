import { observedGitHubFailure, reportGitHubRequests } from "../kinds/github/source-observation.ts";
import { asObject, field, isStrings } from "./json.ts";
import type { SourceObservation } from "./wake-checkpoint.ts";
import type { SourceReadFailures } from "./wake-source-failures.ts";
import type { SourceRead, SourceReadPath } from "./wake-source-receipts.ts";
import type { Discovery, WakeEntry, WakeScope, WakeState } from "./wake-state.ts";

export type SourceStatus = Record<string, unknown> & { ok: boolean; count: number; error?: string };
export type CompletedReads = Partial<Record<SourceReadPath, SourceRead>>;
export type SourceHistory = Pick<WakeEntry, "at"> & { sources?: unknown };

export function readStatus(
  status: Record<string, unknown> | null | undefined,
  path: SourceReadPath
) {
  if (path === "waiting_read") return asObject(status?.waiting_read) ?? status;
  return asObject(status?.[path === "gap" ? "gap_read" : path]);
}

function isGitHubSource(kind: string): boolean {
  return kind === "code_owner_reviews" || kind === "deployments";
}

export function sourceStatusHealthy(status: Record<string, unknown>): boolean {
  return status.ok === true && status.partial === undefined;
}

export async function reportGitHubSourceReads(
  state: WakeState,
  kind: string,
  status: SourceStatus,
  reads: CompletedReads
): Promise<void> {
  if (!isGitHubSource(kind)) return;
  for (const path of ["waiting_read", "reconcile"] as const) {
    const read = reads[path];
    const source = readStatus(status, path);
    if (!read || !source || (path === "reconcile" && read === reads.waiting_read)) continue;
    const exactFailures = await reportGitHubRequests(state, kind, read.at, read.requests ?? []);
    const scope = { kind, path };
    if (sourceStatusHealthy(source) && typeof source.count === "number" && source.count > 0) {
      await state.observeGitHubRead(scope, { recovered: true });
      continue;
    }
    const partialFailures = field(source.partial, "failures");
    const failures = [
      ...(isStrings(partialFailures) ? partialFailures : []),
      ...(typeof source.error === "string" ? source.error.split("\n") : []),
    ];
    for (const cause of new Set(failures)) {
      if (observedGitHubFailure(exactFailures, cause)) continue;
      await state.observeGitHubRead(scope, {
        read: cause,
        at: read.at,
        message: `The ${kind} ${path} read failed: ${cause}`,
      });
    }
  }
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
  if (!isGitHubSource(scope.kind)) {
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
  const { result, at, invalidItems } = read;
  const previousFailed = previous?.ok === false;
  if (!result.ok) return unavailable(failures, scope, path, result.error, previousFailed, at);
  const { items, ...metadata } = result;
  const priorCount = lastGood?.population_count ?? lastGood?.count;
  if (
    !invalidItems &&
    result.count === 0 &&
    !result.partial &&
    result.emptyConfirmed !== true &&
    typeof priorCount === "number" &&
    priorCount > 0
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
  if (reconcile && reconcile === waiting_read && status) {
    return { ...status, reconcile: status };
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
