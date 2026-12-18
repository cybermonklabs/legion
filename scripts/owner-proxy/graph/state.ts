// The files of the runner's state directory, which the wake, the report and the audit each read.
// It imports neither the wake nor SQLite, so a reader of the state does not load them.
import { appendFile, readFile } from "node:fs/promises";
import { join } from "node:path";
import { type GraphEntry, parseGraphEntry } from "./entry.ts";
import { asObject, field, isStrings, stringField } from "./json.ts";

/** Who Dispatch records the runner's writes as, in the shape of a Dispatch event's `actor`. */
export interface DispatchActor {
  kind: string;
  id: string;
}

/**
 * What one wake read and listed, one JSON line of `wakes.jsonl`. `dispatch_actor` is null on a
 * wake that could not read it, which wrote nothing.
 */
export type WakeRecord = {
  at: string;
  source: "graph_items";
  dispatch_actor: DispatchActor | null;
} & (
  | { ok: false; reason: string }
  | {
      ok: true;
      owner: string[];
      waiting_on: string[];
      items: number;
      listed: string[];
      running: number;
      waiting: number;
    }
);

export type ReadableWake = Extract<WakeRecord, { ok: true }>;

/** True for a read that failed only because the file or directory does not exist yet. */
export function absent(error: unknown): boolean {
  return field(error, "code") === "ENOENT";
}

async function readLines(path: string): Promise<unknown[]> {
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch (error) {
    if (absent(error)) return [];
    throw error;
  }
  return text
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line));
}

/** The runner's entries, one JSON line each in `entries.jsonl`; none when the file is absent. */
export async function readStateEntries(state: string): Promise<GraphEntry[]> {
  return (await readLines(join(state, "entries.jsonl"))).map(parseGraphEntry);
}

function badWake(n: number, what: string): never {
  throw new Error(`wakes.jsonl record ${n}: ${what}`);
}

/** One record of `wakes.jsonl`. The empty-read check compares with it, so a guess is refused. */
function parseWake(value: unknown, i: number): WakeRecord {
  const raw = asObject(value);
  if (raw === null) return badWake(i + 1, "not an object");
  const { at, source, ok, reason, owner, waiting_on, items, listed, running, waiting } = raw;
  if (typeof at !== "string" || source !== "graph_items") {
    return badWake(i + 1, "not a graph_items wake");
  }
  const actor = raw.dispatch_actor ?? null;
  const kind = stringField(actor, "kind");
  const id = stringField(actor, "id");
  if (actor !== null && (kind === "" || id === "")) {
    return badWake(i + 1, "a dispatch_actor without its kind and id");
  }
  const dispatch_actor = actor === null ? null : { kind, id };
  if (ok === false) {
    if (typeof reason !== "string") return badWake(i + 1, "an unreadable wake with no reason");
    return { at, source, ok, reason, dispatch_actor };
  }
  if (
    ok !== true ||
    !isStrings(owner) ||
    !isStrings(waiting_on) ||
    !isStrings(listed) ||
    typeof items !== "number" ||
    typeof running !== "number" ||
    typeof waiting !== "number"
  ) {
    return badWake(i + 1, "a readable wake without its paths and counts");
  }
  return { at, source, ok, owner, waiting_on, items, listed, running, waiting, dispatch_actor };
}

export async function readWakes(state: string): Promise<WakeRecord[]> {
  return (await readLines(join(state, "wakes.jsonl"))).map(parseWake);
}

export function lastReadable(wakes: readonly WakeRecord[]): ReadableWake | undefined {
  return wakes.filter((w): w is ReadableWake => w.ok).at(-1);
}

/**
 * The days whose record document Dispatch refused an entry of as too large to store, one line each
 * of the state's `record-full.jsonl`. The document is at Dispatch's limit, where a smaller insert
 * may still fit but each try reads the whole document again, every wake; so the runner sends that
 * document nothing more, on this wake or a later one. The entries stay in `entries.jsonl`, and the
 * report and the audit count them as missing from the record.
 */
export class FullRecords {
  private constructor(
    private readonly path: string,
    private readonly days: Set<string>
  ) {}

  static async read(state: string): Promise<FullRecords> {
    const path = join(state, "record-full.jsonl");
    const days = (await readLines(path)).map((value, i) => {
      const day = field(value, "day");
      if (typeof day !== "string" || !/^\d{4}-\d{2}-\d{2}$/.test(day)) {
        throw new Error(`record-full.jsonl record ${i + 1}: no day`);
      }
      return day;
    });
    return new FullRecords(path, new Set(days));
  }

  has(day: string): boolean {
    return this.days.has(day);
  }

  /** The full days from `day` on, in order. */
  since(day: string): string[] {
    return [...this.days].filter((d) => d >= day).sort();
  }

  async add(day: string, at: string, reason: string): Promise<void> {
    if (this.days.has(day)) return;
    this.days.add(day);
    await appendFile(this.path, `${JSON.stringify({ day, at, reason })}\n`);
  }
}
