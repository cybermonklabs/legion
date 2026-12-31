import { resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import {
  entrySection,
  graphRecordFormat,
  type ProxyEntry,
  parseEntry,
  renderEntry,
} from "./entry.ts";
import { datedSection, markdownLines, readMarkedEntries } from "./entry-format.ts";
import { compareDispatchRequests, requestMicros } from "./judge-request.ts";
import { DispatchLedgerCreateUnknown } from "./ledger-day-create.ts";
import { type DispatchLedgerDeps, dispatchBackend } from "./ledger-dispatch.ts";
import { fileBackend } from "./ledger-file.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export type { DispatchLedgerDeps };

export interface LedgerSnapshot {
  markdown: string;
  token: string;
}

export type InsertResult = { status: "sent" | "stale" | "ambiguous" | "rejected"; reason?: string };

export interface LedgerBackend {
  dated: boolean;
  days(from?: string, to?: string): Promise<string[]>;
  read(day: string): Promise<LedgerSnapshot>;
  insert(
    snapshot: LedgerSnapshot,
    day: string,
    section: string,
    rendered: string
  ): Promise<InsertResult>;
}

export interface Ledger {
  append(
    entry: ProxyEntry,
    options?: { ifLatest?: string | null; ifRunning?: boolean }
  ): Promise<ProxyEntry>;
  readDays(from?: string, to?: string): Promise<ProxyEntry[]>;
  openEntries(now?: Date | string): Promise<ProxyEntry[]>;
}

export class LedgerConflictError extends Error {
  override name = "LedgerConflictError";
}

export function normalizeLedgerRef(ref: string): string {
  return ref.startsWith("dispatch://") ? ref : resolve(ref);
}

function entriesOf(backend: LedgerBackend, snapshot: LedgerSnapshot, day: string): ProxyEntry[] {
  const span = backend.dated
    ? datedSection(snapshot.markdown, day)
    : { start: 0, end: snapshot.markdown.length };
  if (!span) return [];
  const text = snapshot.markdown.slice(span.start, span.end);
  const sections = new Set(
    markdownLines(text).flatMap(({ text: line, top }) => {
      const name = top && /^## ([a-z][a-z0-9_]*)\s*$/.exec(line)?.[1];
      return name && name !== "graph_records" ? [name] : [];
    })
  );
  return [...sections].flatMap((section) => {
    const result = readMarkedEntries(
      text,
      section,
      parseEntry,
      (raw) => section !== "graph_items" || graphRecordFormat(raw) !== "legacy"
    );
    if (result.bad.length) throw new Error(`Ledger ${day} ${section}: ${result.bad[0]?.why}`);
    return result.entries;
  });
}

function sameItem(a: ProxyEntry, b: ProxyEntry): boolean {
  return a.item === b.item && a.kind === b.kind && isDeepStrictEqual(a.revision, b.revision);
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
  for (const row of ordered(records.filter((record) => sameItem(record, entry)))) {
    if (!latest || compareDispatchRequests(row, latest) >= 0) latest = row;
  }
  return latest;
}

export function stopIsCurrent(entries: readonly ProxyEntry[]): boolean {
  return (
    entries.findLast((entry) => entry.type === "start" || entry.type === "stop")?.type === "stop"
  );
}

export function createLedger(backend: LedgerBackend): Ledger {
  async function readDays(from?: string, to?: string): Promise<ProxyEntry[]> {
    const days = (await backend.days(from, to)).filter(
      (day) => (!from || from <= day) && (!to || day <= to)
    );
    return ordered(
      (
        await Promise.all(days.map(async (day) => entriesOf(backend, await backend.read(day), day)))
      ).flat()
    );
  }
  return {
    readDays,
    async append(input, options) {
      const entry = parseEntry(input);
      let day = (entry.arrived ?? entry.at).slice(0, 10);
      let firstSnapshot: LedgerSnapshot | undefined;
      if (entry.item && (entry.type !== "found" || entry.arrived == null)) {
        if (entry.arrived != null) firstSnapshot = await backend.read(day);
        if (
          !firstSnapshot ||
          !entriesOf(backend, firstSnapshot, day).some((record) => sameItem(record, entry))
        ) {
          const first = (await readDays()).find((record) => sameItem(record, entry));
          const originalDay = (first?.arrived ?? first?.at)?.slice(0, 10);
          if (originalDay && originalDay !== day) {
            day = originalDay;
            firstSnapshot = undefined;
          }
        }
      }
      for (let attempt = 0; attempt < 5; attempt++) {
        const snapshot = firstSnapshot ?? (await backend.read(day));
        firstSnapshot = undefined;
        if (options?.ifRunning && stopIsCurrent(await readDays())) {
          throw new LedgerConflictError("The proxy stopped before recording the judgement");
        }
        const records = entriesOf(backend, snapshot, day);
        const existing = records.find((record) => record.id === entry.id);
        if (existing) {
          if (!isDeepStrictEqual(entry, existing))
            throw new LedgerConflictError(`Ledger conflict at entry ${entry.id}`);
          return existing;
        }
        if (options?.ifLatest !== undefined) {
          const latest = latestForItem(records, entry);
          if ((latest?.id ?? null) !== options.ifLatest)
            throw new LedgerConflictError(`Ledger claim conflict for ${entry.item}`);
        }
        let result: InsertResult;
        try {
          result = await backend.insert(snapshot, day, entrySection(entry), renderEntry(entry));
        } catch (error) {
          if (
            error instanceof WakeDeadlineExceeded ||
            error instanceof DispatchLedgerCreateUnknown ||
            error instanceof DispatchCreateRefused
          )
            throw error;
          result = { status: "ambiguous", reason: String(error) };
        }
        if (result.status === "stale") continue;
        if (result.status === "rejected") throw new Error(result.reason || "Ledger write rejected");
        let returned: ProxyEntry | undefined;
        try {
          returned = entriesOf(backend, await backend.read(day), day).find(
            (record) => record.id === entry.id
          );
        } catch (error) {
          if (error instanceof WakeDeadlineExceeded) throw error;
          throw new Error(`Ambiguous ledger write ${entry.id}: ${String(error)}`);
        }
        if (returned && isDeepStrictEqual(entry, returned)) return returned;
        if (returned) throw new LedgerConflictError(`Ledger conflict at entry ${entry.id}`);
        throw new Error(
          `Ambiguous ledger write ${entry.id}: ${result.reason ?? "entry did not read back"}`
        );
      }
      throw new LedgerConflictError(`Ledger changed repeatedly while appending ${entry.id}`);
    },
    async openEntries(now = new Date()) {
      const cutoff = new Date(now).valueOf();
      const latest: ProxyEntry[] = [];
      for (const entry of await readDays(undefined, new Date(cutoff).toISOString().slice(0, 10))) {
        if (!entry.item || Date.parse(entry.at) > cutoff) continue;
        const index = latest.findIndex((older) => sameItem(older, entry));
        if (index < 0) latest.push(entry);
        else latest[index] = entry;
      }
      return ordered(
        latest.filter(
          (entry) =>
            ![
              "verdict",
              "owner_wait",
              "confirmed",
              "unknown",
              "cancelled",
              "followed",
              "owner_answer",
            ].includes(entry.type) && entry.state !== "final"
        )
      );
    },
  };
}

export function openLedger(ref: string, options: { dispatch?: DispatchLedgerDeps } = {}): Ledger {
  return createLedger(
    ref.startsWith("dispatch://") ? dispatchBackend(ref, options.dispatch) : fileBackend(ref)
  );
}
