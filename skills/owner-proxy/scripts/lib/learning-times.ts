import { type ProxyEntry, utcTime } from "./entry.ts";
import { asObject } from "./json.ts";

export interface DecisionInterval {
  lower: string;
  upper: string;
  pending_receipt: string;
  reviewed_receipt: string;
  pending_read_at?: string;
  reviewed_read_at?: string;
}

export function decisionInterval(value: unknown): DecisionInterval | undefined {
  const input = asObject(value);
  if (!input) return;
  const { pending_receipt, reviewed_receipt } = input;
  if (
    typeof pending_receipt !== "string" ||
    !pending_receipt.trim() ||
    typeof reviewed_receipt !== "string" ||
    !reviewed_receipt.trim()
  )
    return;
  try {
    const lower = utcTime(input.lower, "decision.interval.lower");
    const upper = utcTime(input.upper, "decision.interval.upper");
    const pending_read_at =
      input.pending_read_at === undefined
        ? undefined
        : utcTime(input.pending_read_at, "decision.interval.pending_read_at");
    const reviewed_read_at =
      input.reviewed_read_at === undefined
        ? undefined
        : utcTime(input.reviewed_read_at, "decision.interval.reviewed_read_at");
    const start = Date.parse(lower);
    const end = Date.parse(upper);
    const observedPending = pending_read_at === undefined ? start : Date.parse(pending_read_at);
    if (
      start < end &&
      start <= observedPending &&
      observedPending <= end &&
      (reviewed_read_at === undefined || Date.parse(reviewed_read_at) === end)
    ) {
      return {
        lower,
        upper,
        pending_receipt,
        reviewed_receipt,
        ...(pending_read_at === undefined ? {} : { pending_read_at }),
        ...(reviewed_read_at === undefined ? {} : { reviewed_read_at }),
      };
    }
  } catch {
    return;
  }
}

type CoverScope = { kind: string; project: string };

export function coverCutoff(records: readonly ProxyEntry[], scope: CoverScope): number | undefined {
  const projectKey = /^[A-Z][A-Z0-9]*$/;
  if (!projectKey.test(scope.project)) return;
  const cutoffs = records
    .filter((entry) => entry.type === "cover_cutoff" && entry.kind === scope.kind)
    .sort(
      (left, right) => Date.parse(left.at) - Date.parse(right.at) || left.id.localeCompare(right.id)
    );
  const scopes = new Set<string | undefined>();
  let firstCutoff: number | undefined;
  for (const entry of cutoffs) {
    const { actor, project, session, retained_projects } = entry;
    const cutoff = Date.parse(entry.at);
    const retained = retained_projects === undefined ? [] : retained_projects;
    if (
      actor !== "manual_cover" ||
      typeof session !== "string" ||
      !session.trim() ||
      !Number.isFinite(cutoff) ||
      new Date(cutoff).toISOString() !== entry.at ||
      (project !== undefined && (!projectKey.test(project) || retained_projects !== undefined)) ||
      !Array.isArray(retained) ||
      !retained.every((key) => typeof key === "string" && projectKey.test(key))
    )
      return;
    if (scopes.has(project)) continue;
    scopes.add(project);
    if (project === scope.project || (project === undefined && !retained.includes(scope.project))) {
      firstCutoff = Math.min(firstCutoff ?? Infinity, cutoff);
    }
  }
  return firstCutoff;
}

export function coverHadStopped(
  records: readonly ProxyEntry[],
  decision: CoverScope & { at: string }
) {
  const cutoff = coverCutoff(records, decision);
  return cutoff !== undefined && cutoff < Date.parse(decision.at);
}
