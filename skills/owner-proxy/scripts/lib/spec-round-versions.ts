import { compareDatedTimes, datedNanoseconds } from "./dated-time.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";

export interface SpecVersion {
  ref: string;
  artifact: string;
  version: number;
}

export function specVersionRef(document: SpecVersion): string {
  if (!Number.isSafeInteger(document.version) || document.version < 1) {
    throw new Error(`Invalid approved version for ${document.ref}`);
  }
  const reference = document.ref.replace(/\/spec$/, `/artifact/${document.artifact}`);
  return `${reference}@v${document.version}`;
}

export { compareDatedTimes as compareSpecTimes } from "./dated-time.ts";

export interface MeasuredSpecSet {
  at: string;
  versions: Record<string, unknown>;
}

export function measuredSpecSet(entry: ProxyEntry): MeasuredSpecSet | undefined {
  const at = entry.spec_guidance_at;
  const versions = asObject(asObject(entry.spec_versions)?.current);
  if (typeof at === "string" && datedNanoseconds(at) !== null && versions) return { at, versions };
}

export function compareHistoricalRounds(a: ProxyEntry, b: ProxyEntry): number {
  const left = datedNanoseconds(a.measured_at) ?? datedNanoseconds(a.at);
  const right = datedNanoseconds(b.measured_at) ?? datedNanoseconds(b.at);
  if (left !== null && right !== null && left !== right) return left > right ? 1 : -1;
  return compareDatedTimes(a.at, b.at);
}

export function latestHistoricalRound(previous: ProxyEntry | undefined, row: ProxyEntry) {
  return !previous || compareHistoricalRounds(row, previous) >= 0 ? row : previous;
}

export function firstSpecReviewAfter(editedAt: string, reviewAt: string): string {
  const schedule = /^([01]\d|2[0-3]):([0-5]\d)Z$/.exec(reviewAt);
  const slot = new Date(editedAt);
  if (!schedule || !Number.isFinite(slot.getTime())) {
    throw new Error("Expected an approved edit time and a UTC review_at such as 03:00Z");
  }
  slot.setUTCHours(Number(schedule[1]), Number(schedule[2]), 0, 0);
  if (compareDatedTimes(slot.toISOString(), editedAt) <= 0) slot.setUTCDate(slot.getUTCDate() + 1);
  return slot.toISOString();
}
