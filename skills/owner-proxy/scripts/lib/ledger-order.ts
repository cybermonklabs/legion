import { isDeepStrictEqual } from "node:util";
import { isLifecycleEntry, type ProxyEntry } from "./entry.ts";
import { compareDispatchReplies, compareDispatchRequests, requestMicros } from "./judge-request.ts";
import { sameRequestInstance } from "./request-binding.ts";

export function sameItemRevision(a: ProxyEntry, b: ProxyEntry): boolean {
  return a.item === b.item && isDeepStrictEqual(a.revision, b.revision);
}

export function matchesLifecycleItem(record: ProxyEntry, entry: ProxyEntry): boolean {
  return isLifecycleEntry(record) && record.kind === entry.kind && sameItemRevision(record, entry);
}

type Timestamped = { at: string };

export function ledgerAppendId(entry: object): number {
  if (!("ledger_append_id" in entry)) return 0;
  const id = entry.ledger_append_id;
  if (typeof id !== "number" || !Number.isSafeInteger(id) || id < 1) {
    throw new Error("entry.ledger_append_id needs a positive safe integer");
  }
  return id;
}

export function compareEntryTimes(a: Timestamped, b: Timestamped): number {
  const millis = Date.parse(a.at) - Date.parse(b.at);
  if (millis) return millis;
  const left = requestMicros(a.at);
  const right = requestMicros(b.at);
  if (left !== undefined && right !== undefined && left !== right) return left < right ? -1 : 1;
  return 0;
}

function ordered<T extends Timestamped>(entries: T[]): T[] {
  return entries.sort((a, b) => compareEntryTimes(a, b) || ledgerAppendId(a) - ledgerAppendId(b));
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
  return (
    !continuing ||
    (compareDispatchReplies(entry.last_reply_at, latest.last_reply_at) === 0 &&
      (!bound || sameRequestInstance(latest, entry)))
  );
}

export { latestForItem, ordered };
