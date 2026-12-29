import { type ProxyEntry, utcTime } from "./entry.ts";
import { asObject } from "./json.ts";

export interface DecisionInterval {
  lower: string;
  upper: string;
  pending_receipt: string;
  reviewed_receipt: string;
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
    if (Date.parse(lower) < Date.parse(upper)) {
      return { lower, upper, pending_receipt, reviewed_receipt };
    }
  } catch {
    return;
  }
}

type CoverScope = { kind: string; project: string };

export function coverCutoff(records: readonly ProxyEntry[], scope: CoverScope): number | undefined {
  const projectKey = /^[A-Z][A-Z0-9]*$/;
  if (!projectKey.test(scope.project)) return;
  const scopes = new Set<string | undefined>();
  let firstCutoff: number | undefined;
  for (const entry of records) {
    if (entry.type !== "cover_cutoff" || entry.kind !== scope.kind) continue;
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
      !retained.every((key) => typeof key === "string" && projectKey.test(key)) ||
      scopes.has(project)
    )
      return;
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
