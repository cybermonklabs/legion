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
import { datedDays, datedSection, markdownLines, readMarkedEntries } from "./entry-format.ts";
import { DispatchLedgerCreateUnknown } from "./ledger-day-create.ts";
import { type DispatchLedgerDeps, dispatchBackend } from "./ledger-dispatch.ts";
import { fileBackend } from "./ledger-file.ts";
import { latestForItem, matchesBoundContinuation, ordered, sameItem } from "./ledger-order.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export type { DispatchLedgerDeps };

export interface LedgerSnapshot {
  markdown: string;
  token: string;
}

export interface LedgerInsert {
  day: string;
  section: string;
  rendered: string;
}

export type InsertResult = { status: "sent" | "stale" | "ambiguous" | "rejected"; reason?: string };

export interface LedgerBackend {
  dated: boolean;
  reuseWriteSnapshot?: boolean;
  days(from?: string, to?: string): Promise<string[]>;
  read(day: string): Promise<LedgerSnapshot>;
  insert(
    snapshot: LedgerSnapshot,
    day: string,
    section: string,
    rendered: string
  ): Promise<InsertResult>;
  insertBatch?(snapshot: LedgerSnapshot, inserts: readonly LedgerInsert[]): Promise<InsertResult>;
}

export interface Ledger {
  append(
    entry: ProxyEntry,
    options?: { ifLatest?: string | null; ifRunning?: boolean }
  ): Promise<ProxyEntry>;
  appendBatch(entries: readonly ProxyEntry[]): Promise<ProxyEntry[]>;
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
export function stopIsCurrent(entries: readonly ProxyEntry[]): boolean {
  return (
    entries.findLast((entry) => entry.type === "start" || entry.type === "stop")?.type === "stop"
  );
}

export function createLedger(backend: LedgerBackend): Ledger {
  let verifiedWrite: { day: string; snapshot: LedgerSnapshot; entries: ProxyEntry[] } | undefined;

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

  async function projectBatchDay(entries: readonly ProxyEntry[]): Promise<string> {
    const staged: { entry: ProxyEntry; day: string }[] = [];
    const snapshots = new Map<string, ProxyEntry[]>();
    let history: ProxyEntry[] | undefined;
    for (const entry of entries) {
      let day = (entry.arrived ?? entry.at).slice(0, 10);
      if (entry.item && (entry.type !== "found" || entry.arrived == null)) {
        const earlier = staged.find((record) => sameItem(record.entry, entry));
        let sameDay = earlier?.day === day;
        if (!sameDay && entry.arrived != null) {
          let rows = snapshots.get(day);
          if (!rows) {
            rows = entriesOf(backend, await backend.read(day), day);
            snapshots.set(day, rows);
          }
          sameDay = rows.some((record) => sameItem(record, entry));
        }
        if (!sameDay) {
          history ??= await readDays();
          const first = history.find((record) => sameItem(record, entry));
          day = (first?.arrived ?? first?.at)?.slice(0, 10) ?? earlier?.day ?? day;
        }
      }
      if (staged.length && day !== staged[0]?.day)
        throw new Error("An atomic project ledger batch must use one daily document");
      staged.push({ entry, day });
    }
    return staged[0]?.day ?? "";
  }
  return {
    readDays,
    async append(input, options) {
      const entry = parseEntry(input);
      let day = (entry.arrived ?? entry.at).slice(0, 10);
      const prior = verifiedWrite;
      verifiedWrite = undefined;
      const findOriginalDay = entry.item && (entry.type !== "found" || entry.arrived == null);
      // A stale token forces a fresh read. Claims and duplicate receipts always read fresh.
      const canReuse =
        prior?.day === day &&
        !options &&
        !prior.entries.some((record) => record.id === entry.id) &&
        (!findOriginalDay ||
          (entry.arrived != null && prior.entries.some((record) => sameItem(record, entry))));
      let firstSnapshot = canReuse ? prior.snapshot : undefined;
      if (findOriginalDay && !firstSnapshot) {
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
          if (
            (latest?.id ?? null) !== options.ifLatest ||
            (latest && !matchesBoundContinuation(latest, entry))
          )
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
        let after: LedgerSnapshot;
        let entries: ProxyEntry[];
        try {
          after = await backend.read(day);
          entries = entriesOf(backend, after, day);
        } catch (error) {
          if (error instanceof WakeDeadlineExceeded) throw error;
          throw new Error(`Ambiguous ledger write ${entry.id}: ${String(error)}`);
        }
        const returned = entries.find((record) => record.id === entry.id);
        if (returned && isDeepStrictEqual(entry, returned)) {
          if (backend.reuseWriteSnapshot) verifiedWrite = { day, snapshot: after, entries };
          return returned;
        }

        if (returned) throw new LedgerConflictError(`Ledger conflict at entry ${entry.id}`);
        throw new Error(
          `Ambiguous ledger write ${entry.id}: ${result.reason ?? "entry did not read back"}`
        );
      }
      throw new LedgerConflictError(`Ledger changed repeatedly while appending ${entry.id}`);
    },
    async appendBatch(input) {
      const entries = input.map(parseEntry);
      if (!entries.length) return [];
      if (!backend.insertBatch) throw new Error("This ledger does not support atomic batches");
      verifiedWrite = undefined;
      const firstDay = backend.dated
        ? (entries[0].arrived ?? entries[0].at).slice(0, 10)
        : await projectBatchDay(entries);
      const readBatch = (snapshot: LedgerSnapshot) =>
        new Map(
          (backend.dated ? datedDays(snapshot.markdown) : [firstDay]).flatMap((day) =>
            entriesOf(backend, snapshot, day).map((entry) => [entry.id, { entry, day }] as const)
          )
        );
      for (let attempt = 0; attempt < 5; attempt++) {
        const snapshot = await backend.read(firstDay);
        const existing = readBatch(snapshot);
        const inserts: LedgerInsert[] = [];
        for (const entry of entries) {
          const saved = existing.get(entry.id);
          if (saved) {
            if (!isDeepStrictEqual(saved.entry, entry))
              throw new LedgerConflictError(`Ledger conflict at entry ${entry.id}`);
            continue;
          }
          let day = backend.dated ? (entry.arrived ?? entry.at).slice(0, 10) : firstDay;
          if (backend.dated && entry.item && (entry.type !== "found" || entry.arrived == null)) {
            const matches = [...existing.values()].filter(({ entry: row }) => sameItem(row, entry));
            if (entry.arrived == null || !matches.some((row) => row.day === day)) {
              const first = ordered(matches.map(({ entry }) => entry))[0];
              if (first) day = (first.arrived ?? first.at).slice(0, 10);
            }
          }
          inserts.push({ day, section: entrySection(entry), rendered: renderEntry(entry) });
          existing.set(entry.id, { day, entry });
        }
        if (!inserts.length) return entries;
        let result: InsertResult;
        try {
          result = await backend.insertBatch(snapshot, inserts);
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
        if (result.status === "rejected") throw new Error(result.reason || "Ledger batch rejected");
        let stored: ReturnType<typeof readBatch>;
        try {
          stored = readBatch(await backend.read(firstDay));
        } catch (error) {
          if (error instanceof WakeDeadlineExceeded) throw error;
          throw new Error(`Ambiguous ledger batch: ${String(error)}`);
        }
        return entries.map((entry) => {
          const saved = stored.get(entry.id)?.entry;
          if (!saved)
            throw new Error(
              `Ambiguous ledger write ${entry.id}: ${result.reason ?? "entry did not read back"}`
            );
          if (!isDeepStrictEqual(entry, saved))
            throw new LedgerConflictError(`Ledger conflict at entry ${entry.id}`);
          return saved;
        });
      }
      throw new LedgerConflictError("Ledger changed repeatedly while appending the batch");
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
