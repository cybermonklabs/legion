import { resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  entrySection,
  graphRecordFormat,
  type ProxyEntry,
  parseEntry,
  renderEntry,
} from "./entry.ts";
import { datedDays, datedSection, markdownLines, readMarkedEntries } from "./entry-format.ts";
import { type DispatchLedgerDeps, dispatchBackend } from "./ledger-dispatch.ts";
import { fileBackend } from "./ledger-file.ts";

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
  serializeControl?<T>(action: () => Promise<T>, waitForRelease: boolean): Promise<T>;
  insert(
    snapshot: LedgerSnapshot,
    day: string,
    section: string,
    rendered: string
  ): Promise<InsertResult>;
}

export interface LedgerAppendOptions {
  ifLatest?: string | null;
  ifLatestAct?: string;
  ifRunning?: boolean;
  validateSnapshot?: (records: readonly ProxyEntry[]) => void | Promise<void>;
}

export interface Ledger {
  append(entry: ProxyEntry, options?: LedgerAppendOptions): Promise<ProxyEntry>;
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

export function sameItem(a: ProxyEntry, b: ProxyEntry): boolean {
  return a.item === b.item && a.kind === b.kind && isDeepStrictEqual(a.revision, b.revision);
}

function ordered(entries: ProxyEntry[]): ProxyEntry[] {
  return entries.sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || a.id.localeCompare(b.id));
}

export function stopIsCurrent(entries: readonly ProxyEntry[]): boolean {
  return (
    entries.findLast((entry) => entry.type === "start" || entry.type === "stop")?.type === "stop"
  );
}

const authorityEntries = new Set([
  "start",
  "stop",
  "grant_status",
  "round",
  "shadow_report",
  "mode_hold",
  "mode_hold_cleared",
  "principle_line",
  "principle_retired",
]);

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
  async function insertHistory(snapshot: LedgerSnapshot, day: string): Promise<ProxyEntry[]> {
    if (backend.dated)
      return ordered(
        datedDays(snapshot.markdown).flatMap((dated) => entriesOf(backend, snapshot, dated))
      );
    const otherDays = (await backend.days()).filter((other) => other !== day);
    const otherEntries = await Promise.all(
      otherDays.map(async (other) => entriesOf(backend, await backend.read(other), other))
    );
    return ordered([...entriesOf(backend, snapshot, day), ...otherEntries.flat()]);
  }

  async function append(input: ProxyEntry, options?: LedgerAppendOptions) {
    const entry = parseEntry(input);
    const first =
      entry.item && entry.arrived == null
        ? (await readDays()).find((record) => sameItem(record, entry))
        : undefined;
    const day = (entry.arrived ?? first?.arrived ?? first?.at ?? entry.at).slice(0, 10);
    for (let attempt = 0; attempt < 5; attempt++) {
      const snapshot = await backend.read(day);
      const validate = options?.validateSnapshot;
      const checked = validate ? await insertHistory(snapshot, day) : undefined;
      if (options?.ifRunning && stopIsCurrent(checked ?? (await readDays()))) {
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
        const latest = ordered(records).findLast((record) => sameItem(record, entry));
        if ((latest?.id ?? null) !== options.ifLatest)
          throw new LedgerConflictError(`Ledger claim conflict for ${entry.item}`);
      }
      if (options?.ifLatestAct !== undefined) {
        const latest = ordered(records).findLast(
          (record) => sameItem(record, entry) && record.intent_id === entry.intent_id
        );
        if (!entry.intent_id || latest?.id !== options.ifLatestAct)
          throw new LedgerConflictError(`Ledger act conflict for ${entry.item}`);
      }
      if (checked) await validate?.(checked);
      let result: InsertResult;
      try {
        result = await backend.insert(snapshot, day, entrySection(entry), renderEntry(entry));
      } catch (error) {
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
        throw new Error(`Ambiguous ledger write ${entry.id}: ${String(error)}`);
      }
      if (returned && isDeepStrictEqual(entry, returned)) return returned;
      if (returned) throw new LedgerConflictError(`Ledger conflict at entry ${entry.id}`);
      throw new Error(
        `Ambiguous ledger write ${entry.id}: ${result.reason ?? "entry did not read back"}`
      );
    }
    throw new LedgerConflictError(`Ledger changed repeatedly while appending ${entry.id}`);
  }

  return {
    readDays,
    append(input, options) {
      const control =
        options?.ifRunning || options?.validateSnapshot || authorityEntries.has(input.type);
      return control && backend.serializeControl
        ? backend.serializeControl(() => append(input, options), input.type === "stop")
        : append(input, options);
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
