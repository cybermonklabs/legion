import { isDeepStrictEqual } from "node:util";
import type { ProxyEntry } from "./entry.ts";
import { compareDispatchRequests, requestMicros } from "./judge-request.ts";
import { sameRequestInstance } from "./request-binding.ts";

export function sameItemRevision(a: ProxyEntry, b: ProxyEntry): boolean {
  return a.item === b.item && isDeepStrictEqual(a.revision, b.revision);
}

export function matchesLifecycleItem(record: ProxyEntry, entry: ProxyEntry): boolean {
  return (
    record.type !== "sample_draw" && record.kind === entry.kind && sameItemRevision(record, entry)
  );
}

function requestSequence(entry: ProxyEntry): number {
  return typeof entry.request_seq === "number" && Number.isSafeInteger(entry.request_seq)
    ? entry.request_seq
    : 0;
}

function ordered(entries: ProxyEntry[]): ProxyEntry[] {
  return entries.sort((a, b) => {
    const millis = Date.parse(a.at) - Date.parse(b.at);
    if (millis) return millis;
    const left = requestMicros(a.at);
    const right = requestMicros(b.at);
    if (left !== undefined && right !== undefined && left !== right) return left < right ? -1 : 1;
    const item = (a.item ?? "").localeCompare(b.item ?? "") || a.kind.localeCompare(b.kind);
    if (item) return item;
    const sequence = requestSequence(a) - requestSequence(b);
    if (sequence) return sequence;
    const aRequest = requestMicros(a.revision_arrived ?? a.arrived) ?? 0n;
    const bRequest = requestMicros(b.revision_arrived ?? b.arrived) ?? 0n;
    if (aRequest !== bRequest) return aRequest < bRequest ? -1 : 1;
    return a.id.localeCompare(b.id);
  });
}

function latestForItem(records: readonly ProxyEntry[], entry: ProxyEntry): ProxyEntry | undefined {
  let latest: ProxyEntry | undefined;
  for (const row of ordered(records.filter((record) => matchesLifecycleItem(record, entry)))) {
    if (!latest || compareDispatchRequests(row, latest) >= 0) latest = row;
  }
  return latest;
}

export function matchesBoundContinuation(latest: ProxyEntry, entry: ProxyEntry): boolean {
  const bound = latest.revision_arrived !== undefined || latest.request_seq !== undefined;
  const continuing = ["retry", "cancelled", "verdict_before", "verdict"].includes(entry.type);
  return !bound || !continuing || sameRequestInstance(latest, entry);
}

export { latestForItem, ordered };
