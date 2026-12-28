import path from "node:path";
import type { AgentWork } from "@legion/pi-shared/agent-work";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import {
  type BranchCall,
  BranchCalls,
  type ChildKeeper,
  type ChildTimes,
  noteWork,
  type OpenTaskCall,
} from "./omp-jobs";
import { fields, text } from "./omp-tool-kinds";
import { type CallResult, entryTime } from "./omp-turn-rules";

function journalEntries(jsonl: string): {
  readonly entries: Record<string, unknown>[];
  readonly firstAt: number | undefined;
} {
  const entries: Record<string, unknown>[] = [];
  let firstAt: number | undefined;
  for (const line of jsonl.split("\n")) {
    if (line.trim() === "") continue;
    let entry: Record<string, unknown> | undefined;
    try {
      entry = fields(JSON.parse(line));
    } catch {
      continue;
    }
    firstAt ??= entryTime(entry);
    if (entry === undefined || text(entry.id) === undefined || entry.type === "session") continue;
    entries.push(entry);
  }
  return { entries, firstAt };
}

function entriesById(
  entries: readonly Record<string, unknown>[]
): Map<string, Record<string, unknown>> {
  const byId = new Map<string, Record<string, unknown>>();
  for (const entry of entries) byId.set(text(entry.id) ?? "", entry);
  return byId;
}

function branchOf(
  entries: readonly Record<string, unknown>[],
  byId = entriesById(entries)
): unknown[] {
  const branch: unknown[] = [];
  for (let entry = entries.at(-1); entry !== undefined; ) {
    branch.push(entry);
    const parent = text(entry.parentId);
    entry = parent === undefined ? undefined : byId.get(parent);
    if (branch.length > byId.size) break;
  }
  return branch.reverse();
}

export function childSessionKey(sessionKey: string, id: string): string | undefined {
  if (!sessionKey.endsWith(".jsonl") || path.basename(id) !== id || id.startsWith(".")) {
    return undefined;
  }
  return `${sessionKey.slice(0, -".jsonl".length)}/${id}.jsonl`;
}

export interface SessionSource {
  readonly live: () => readonly unknown[] | undefined;
  readonly entry: (id: string) => unknown;
  readonly openedAt: () => number | undefined;
  readonly results: () => Iterable<CallResult>;
  readonly confirmed: (toolCallId: string) => void;
  readonly storage: () => HostSessionStorage | undefined;
}

export interface SessionRecords {
  readonly branch: readonly unknown[];
  readonly entryOf: (id: string) => unknown;
}

export async function readSessionRecords(
  key: string,
  source: SessionSource
): Promise<SessionRecords | undefined> {
  const live = source.live();
  if (live !== undefined) return { branch: live, entryOf: source.entry };
  const storage = source.storage();
  if (storage === undefined) return undefined;
  const { entries } = journalEntries(await storage.readText(key));
  const byId = entriesById(entries);
  return { branch: branchOf(entries, byId), entryOf: (id) => byId.get(id) };
}

export function watchChildSession(
  storage: () => HostSessionStorage | undefined,
  key: string,
  changed: () => void
): () => void {
  let size: number | undefined;
  let polling = false;
  const timer = setInterval(() => {
    const read = storage();
    if (read === undefined || polling) return;
    polling = true;
    void storedSize(read, key)
      .then((now) => {
        if (now === undefined || now === size) return;
        size = now;
        changed();
      })
      .finally(() => {
        polling = false;
      });
  }, 250);
  timer.unref?.();
  return () => clearInterval(timer);
}

async function storedSize(storage: HostSessionStorage, key: string): Promise<number | undefined> {
  try {
    if (storage.readStoredSize !== undefined) return await storage.readStoredSize(key);
    return (await storedTextFrom(storage, key, Number.MAX_SAFE_INTEGER)).size;
  } catch {
    return undefined;
  }
}

export async function sessionStored(storage: HostSessionStorage, key: string): Promise<boolean> {
  return ((await storedSize(storage, key)) ?? 0) > 0;
}

export async function storedTextFrom(
  storage: HostSessionStorage,
  key: string,
  from: number
): Promise<{ readonly text: string; readonly size: number }> {
  if (storage.readTextFrom !== undefined) return storage.readTextFrom(key, from);
  const bytes = Buffer.from(await storage.readText(key));
  return { size: bytes.length, text: bytes.subarray(from).toString("utf8") };
}

export class SessionFileCalls<T extends ChildTimes> {
  readonly #key: string;
  readonly #source: SessionSource;
  readonly #keeper: ChildKeeper<T>;
  readonly #work: AgentWork<T>;
  readonly #scope: readonly string[];
  #from: "live" | "stored" | undefined;
  #offset = 0;
  #liveCount = 0;
  readonly #ids = new Set<string>();
  #leaf: string | undefined;
  #walk: BranchCalls<T>;
  #readWhole = false;
  #opened = false;
  #reads: Promise<unknown> = Promise.resolve();

  constructor(
    key: string,
    source: SessionSource,
    work: AgentWork<T>,
    keeper: ChildKeeper<T>,
    scope: readonly string[]
  ) {
    this.#key = key;
    this.#source = source;
    this.#work = work;
    this.#keeper = keeper;
    this.#scope = scope;
    this.#walk = new BranchCalls(work, keeper, scope);
  }

  read(current: () => boolean): Promise<boolean> {
    return this.#serial(() => this.#read(current));
  }

  calls(current: () => boolean): Promise<BranchCall[] | undefined> {
    return this.#serial(async () => ((await this.#read(current)) ? this.#walk.calls() : undefined));
  }

  openTasks(): OpenTaskCall[] {
    return this.#walk.openTasks();
  }

  #serial<R>(work: () => Promise<R>): Promise<R> {
    const run = this.#reads.then(work);
    this.#reads = run.catch(() => undefined);
    return run;
  }

  async #read(current: () => boolean): Promise<boolean> {
    const live = this.#source.live();
    if (live !== undefined) {
      if (!current()) return false;
      this.#readLive(live);
      for (const result of this.#source.results()) {
        if (this.#walk.holds(result.toolCallId)) this.#source.confirmed(result.toolCallId);
        else this.#walk.heard(result);
      }
      return true;
    }
    const offset = this.#offset;
    const gained =
      this.#readWhole || this.#from !== "stored" ? undefined : await this.#gained(offset);
    if (!current()) {
      this.#offset = offset;
      return false;
    }
    const read = gained === undefined ? undefined : journalEntries(gained);
    if (read !== undefined) this.#open(read.firstAt);
    if (read === undefined || !this.#extend(read.entries)) {
      this.#readWhole = true;
      this.#offset = 0;
      const whole = journalEntries((await this.#gained(0)) ?? "");
      if (!current()) return false;
      this.#readWhole = false;
      this.#restart("stored");
      this.#open(whole.firstAt);
      for (const entry of branchOf(whole.entries)) this.#walk.add(entry);
      for (const entry of whole.entries) this.#ids.add(text(entry.id) ?? "");
      this.#leaf = text(whole.entries.at(-1)?.id);
    }
    return true;
  }

  #readLive(entries: readonly unknown[]): void {
    const follows =
      this.#from === "live" &&
      entries.length >= this.#liveCount &&
      (this.#liveCount === 0 || text(fields(entries[this.#liveCount - 1])?.id) === this.#leaf);
    if (!follows) {
      this.#restart("live");
      this.#liveCount = 0;
    }
    this.#open(this.#source.openedAt() ?? entryTime(entries[0]));
    for (let index = this.#liveCount; index < entries.length; index += 1) {
      this.#walk.add(entries[index]);
    }
    this.#liveCount = entries.length;
    this.#leaf = text(fields(entries.at(-1))?.id);
  }

  #restart(from: "live" | "stored"): void {
    this.#from = from;
    this.#ids.clear();
    const child = this.#scope.at(-1);
    if (child !== undefined) this.#work.clear(child);
    this.#walk = new BranchCalls(this.#work, this.#keeper, this.#scope);
  }

  #open(at: number | undefined): void {
    if (this.#opened || at === undefined) return;
    this.#opened = true;
    noteWork(this.#work, { at, kind: "opened" }, this.#keeper, this.#scope);
  }

  async #gained(from: number): Promise<string | undefined> {
    const storage = this.#source.storage();
    if (storage === undefined) return "";
    const { size, text: gained } = await storedTextFrom(storage, this.#key, from);
    if (size < from) return undefined;
    const whole = gained.slice(0, gained.lastIndexOf("\n") + 1);
    this.#offset = from + Buffer.byteLength(whole);
    return whole;
  }

  #extend(entries: readonly Record<string, unknown>[]): boolean {
    for (const entry of entries) {
      const id = text(entry.id) ?? "";
      if (text(entry.parentId) !== this.#leaf || this.#ids.has(id)) return false;
      this.#ids.add(id);
      this.#leaf = id;
      this.#walk.add(entry);
    }
    return true;
  }
}
