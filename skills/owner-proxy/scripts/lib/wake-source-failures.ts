import type { ProxyFailure } from "./failure-report.ts";
import { asObject } from "./json.ts";
import type { Discovery, WakeEntry } from "./wake-state.ts";

const unreadable = "source_unreadable";
const unreadableTwice = "source_unreadable_twice";
type NoticeType = typeof unreadable | typeof unreadableTwice;

interface Condition {
  since: string;
  attempted: Set<NoticeType>;
}

interface ReadFailure {
  cause: string;
  read: string;
  at: string;
  kind?: string;
  path: Discovery;
}

export function sourceSnapshot({ sources }: WakeEntry, kind: string) {
  return asObject(asObject(sources)?.[kind]) ?? undefined;
}

function pathSnapshot(entry: WakeEntry, { kind, path }: ReadFailure) {
  if (path === "event") return asObject(entry.dispatch_event_read);
  const source = kind && sourceSnapshot(entry, kind);
  if (!source) return;
  if (path === "waiting_read") return asObject(source.waiting_read) ?? source;
  return asObject(source[path === "gap" ? "gap_read" : path]);
}

function readConditions(
  records: readonly WakeEntry[],
  reads: ReadonlyMap<string, ReadFailure>
): Map<string, Condition> {
  const conditions = new Map<string, Condition>();
  const legacyReports: WakeEntry[] = [];
  for (const entry of records) {
    if (entry.type === "report" && entry.report_retry_of === undefined) {
      const type = entry.failure_type;
      const key = entry.attempted_key ?? entry.failure_key;
      if ((type !== unreadable && type !== unreadableTwice) || typeof key !== "string") continue;
      const prefix = `${type}:`;
      if (!key.startsWith(prefix)) continue;
      const value = key.slice(prefix.length);
      if (!value.startsWith("[")) {
        legacyReports.push(entry);
        continue;
      }
      let members: unknown;
      try {
        members = JSON.parse(value);
      } catch {
        continue;
      }
      if (!Array.isArray(members)) continue;
      for (const member of members) {
        if (!Array.isArray(member) || member.length !== 3 || typeof member[2] !== "string")
          continue;
        const identity = JSON.stringify(member.slice(0, 2));
        if (!reads.has(identity)) continue;
        const condition = conditions.get(identity) ?? {
          since: member[2],
          attempted: new Set<NoticeType>(),
        };
        if (condition.since === member[2]) condition.attempted.add(type);
        conditions.set(identity, condition);
      }
    } else if (entry.type === "wake") {
      for (const [identity, read] of reads) {
        const snapshot = pathSnapshot(entry, read);
        if (snapshot?.ok === true) conditions.delete(identity);
        if (snapshot?.ok !== false) continue;
        const at = typeof snapshot.at === "string" ? snapshot.at : entry.at;
        const condition = conditions.get(identity) ?? {
          since: at,
          attempted: new Set<NoticeType>(),
        };
        for (const report of legacyReports) {
          const key = report.attempted_key ?? report.failure_key;
          if (typeof key !== "string") continue;
          const timestampEnd = key.indexOf("Z:", unreadable.length + 1);
          if (
            report.failure_type === unreadable &&
            (key === `${unreadable}:${read.kind}:${read.path}:${at}` ||
              (timestampEnd !== -1 && key.slice(timestampEnd + 2) === snapshot.error))
          )
            condition.attempted.add(unreadable);
          if (
            report.failure_type === unreadableTwice &&
            report.failure_kind === read.kind &&
            (report.failure_at === at || snapshot.at === undefined)
          )
            condition.attempted.add(unreadableTwice);
        }
        conditions.set(identity, condition);
      }
      legacyReports.length = 0;
    }
  }
  return conditions;
}

export class SourceReadFailures {
  private readonly reads = new Map<string, ReadFailure>();
  eventRead?: { ok: boolean; at: string; error?: string };

  add(failure: ReadFailure): void {
    this.reads.set(JSON.stringify([failure.kind ?? null, failure.path]), failure);
  }

  *notices(records: readonly WakeEntry[]): Iterable<ProxyFailure> {
    if (this.reads.size === 0) return;
    const active = readConditions(records, this.reads);
    for (const type of [unreadable, unreadableTwice] as const) {
      const groups = new Map<
        string,
        { at: string; kind?: string; reads: string[]; keys: string[] }
      >();
      for (const [identity, { at, kind, path, cause, read }] of this.reads) {
        const prior = active.get(identity);
        if (prior?.attempted.has(type) || (type === unreadableTwice && !prior)) continue;
        const key = JSON.stringify([kind ?? null, path, prior?.since ?? at]);
        const group = groups.get(cause);
        if (group) {
          if (at < group.at) group.at = at;
          if (kind !== group.kind) group.kind = undefined;
          group.reads.push(read);
          group.keys.push(key);
        } else {
          groups.set(cause, { at, kind, reads: [read], keys: [key] });
        }
      }
      for (const [cause, { at, kind, reads, keys }] of groups) {
        const description =
          reads.length === 1 ? reads[0] : `${reads.length} source reads (${reads.join(", ")})`;
        yield {
          type,
          key: `${type}:[${keys.sort().join(",")}]`,
          at,
          kind,
          message: `${description} failed${type === unreadableTwice ? " on consecutive reads" : ""}: ${cause}`,
        };
      }
    }
  }
}
