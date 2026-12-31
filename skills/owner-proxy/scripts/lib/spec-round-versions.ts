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

export function compareSpecTimes(a: string, b: string): number {
  const whole = Date.parse(a) - Date.parse(b);
  if (whole !== 0) return whole;
  const fraction = (time: string) => {
    const digits = /\.(\d+)(?:Z|[+-]\d\d:\d\d)$/.exec(time)?.[1] ?? "";
    return Number(digits.padEnd(9, "0").slice(3, 9));
  };
  return fraction(a) - fraction(b);
}

export function measuredSpecSet(entry: ProxyEntry) {
  const at = entry.spec_guidance_at;
  const versions = asObject(asObject(entry.spec_versions)?.current);
  if (typeof at === "string" && Number.isFinite(Date.parse(at)) && versions)
    return { at, versions };
}

export function latestHistoricalRound(previous: ProxyEntry | undefined, row: ProxyEntry) {
  if (!previous) return row;
  const prior = measuredSpecSet(previous);
  const next = measuredSpecSet(row);
  if (prior && !next) return previous;
  if (next && !prior) return row;
  const order = compareSpecTimes(next?.at ?? row.at, prior?.at ?? previous.at);
  if (order !== 0) return order > 0 ? row : previous;
  if (prior && (previous.state === "met") !== (row.state === "met"))
    return row.state === "met" ? previous : row;
  return compareSpecTimes(row.at, previous.at) >= 0 ? row : previous;
}

export function firstSpecReviewAfter(editedAt: string, reviewAt: string): string {
  const schedule = /^([01]\d|2[0-3]):([0-5]\d)Z$/.exec(reviewAt);
  const slot = new Date(editedAt);
  if (!schedule || !Number.isFinite(slot.getTime())) {
    throw new Error("Expected an approved edit time and a UTC review_at such as 03:00Z");
  }
  slot.setUTCHours(Number(schedule[1]), Number(schedule[2]), 0, 0);
  if (compareSpecTimes(slot.toISOString(), editedAt) <= 0) slot.setUTCDate(slot.getUTCDate() + 1);
  return slot.toISOString();
}
