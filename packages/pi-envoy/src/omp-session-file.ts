// An Oh My Pi session file's active branch, read whole, or read on from where the last read ended.
import { open } from "node:fs/promises";
import path from "node:path";
import type { AgentWork } from "@legion/pi-shared/agent-work";
import {
  type BranchCall,
  BranchCalls,
  type ChildKeeper,
  type ChildTimes,
  entryTime,
  noteWork,
} from "./omp-jobs";
import { fields, text } from "./omp-tool-kinds";

/** The entries of an Oh My Pi session file a branch is made of, in file order: each with an id,
 *  apart from the file's header; and when its first record that has a time was written, the
 *  header, else its first entry. */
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

/** The active branch of `entries`, root first: the path from the last entry back through each
 *  parent. */
function branchOf(entries: readonly Record<string, unknown>[]): unknown[] {
  const byId = new Map<string, Record<string, unknown>>();
  for (const entry of entries) byId.set(text(entry.id) ?? "", entry);
  const branch: unknown[] = [];
  for (let entry = entries.at(-1); entry !== undefined; ) {
    branch.push(entry);
    const parent = text(entry.parentId);
    entry = parent === undefined ? undefined : byId.get(parent);
    // A cycle in a damaged file ends the walk.
    if (branch.length > byId.size) break;
  }
  return branch.reverse();
}

/** The entries of an Oh My Pi session file's active branch, root first. */
export function sessionBranch(jsonl: string): unknown[] {
  return branchOf(journalEntries(jsonl).entries);
}

/** The file Oh My Pi keeps a subagent's own session in: beside the parent's file, in the directory
 *  named after it (`<session dir>/<child id>.jsonl`). Undefined for an id that is no plain name. */
export function childSessionFile(sessionFile: string, id: string): string | undefined {
  if (!sessionFile.endsWith(".jsonl") || path.basename(id) !== id || id.startsWith(".")) {
    return undefined;
  }
  return path.join(sessionFile.slice(0, -".jsonl".length), `${id}.jsonl`);
}

/**
 * The calls of a session file's active branch (`BranchCalls`), each read reading only
 * what the file gained since the last: an entry that follows the branch's newest goes on the
 * branch. An entry that starts another branch, or a file that shrank, has the whole file read
 * again, and the work the old branch recorded is forgotten first (`AgentWork.clear` of the file's
 * child). The file's records are events on `work` under `scope`, the file's own scope, root first
 * and the file's child last; each child they start is kept as `keeper` keeps it, and its first
 * record, the child's start, is an event too (`noteWork`'s `opened`). Reads run one at a time, in
 * the order asked.
 */
export class SessionFileCalls<T extends ChildTimes> {
  readonly #file: string;
  readonly #keeper: ChildKeeper<T>;
  readonly #work: AgentWork<T>;
  readonly #scope: readonly string[];
  #offset = 0;
  /** The bytes after the last line break read: a line still being written. */
  #rest = Buffer.alloc(0);
  readonly #ids = new Set<string>();
  #leaf: string | undefined;
  #walk: BranchCalls<T>;
  /** Whether the next read reads the whole file again: one doing so was cut off before it was
   *  done. */
  #readWhole = false;
  /** Whether the file's first record that has a time was read. */
  #opened = false;
  #reads: Promise<unknown> = Promise.resolve();

  constructor(file: string, work: AgentWork<T>, keeper: ChildKeeper<T>, scope: readonly string[]) {
    this.#file = file;
    this.#work = work;
    this.#keeper = keeper;
    this.#scope = scope;
    this.#walk = new BranchCalls(work, keeper, scope);
  }

  /** The newest `count` calls, else all of them, once what the file gained is read; undefined,
   *  with no event given to the work, where `current` says the read no longer matters, and the
   *  next read reads what this one would have. */
  read(count: number | undefined, current: () => boolean): Promise<BranchCall[] | undefined> {
    const read = this.#reads.then(() => this.#read(count, current));
    this.#reads = read.catch(() => undefined);
    return read;
  }

  async #read(
    count: number | undefined,
    current: () => boolean
  ): Promise<BranchCall[] | undefined> {
    const child = this.#scope.at(-1);
    const offset = this.#offset;
    const rest = this.#rest;
    const gained = this.#readWhole ? undefined : await this.#gained();
    if (!current()) {
      this.#offset = offset;
      this.#rest = rest;
      return undefined;
    }
    const read = gained === undefined ? undefined : journalEntries(gained);
    if (read !== undefined) this.#open(read.firstAt);
    if (read === undefined || !this.#extend(read.entries)) {
      this.#readWhole = true;
      this.#offset = 0;
      this.#rest = Buffer.alloc(0);
      const whole = journalEntries((await this.#gained()) ?? "");
      if (!current()) return undefined;
      this.#readWhole = false;
      this.#open(whole.firstAt);
      this.#ids.clear();
      if (child !== undefined) this.#work.clear(child);
      this.#walk = new BranchCalls(this.#work, this.#keeper, this.#scope);
      for (const entry of branchOf(whole.entries)) this.#walk.add(entry);
      for (const entry of whole.entries) this.#ids.add(text(entry.id) ?? "");
      this.#leaf = text(whole.entries.at(-1)?.id);
    }
    return this.#walk.calls(count);
  }

  /** Gives the work the file's first record, written at `at`, once. */
  #open(at: number | undefined): void {
    if (this.#opened || at === undefined) return;
    this.#opened = true;
    noteWork(this.#work, { at, kind: "opened" }, this.#keeper, this.#scope);
  }

  /** The whole lines the file gained since the last read, or undefined for a file that shrank. */
  async #gained(): Promise<string | undefined> {
    const handle = await open(this.#file, "r");
    try {
      const { size } = await handle.stat();
      if (size < this.#offset) return undefined;
      const bytes = Buffer.alloc(size - this.#offset);
      const { bytesRead } = await handle.read(bytes, 0, bytes.length, this.#offset);
      this.#offset += bytesRead;
      const read = Buffer.concat([this.#rest, bytes.subarray(0, bytesRead)]);
      const end = read.lastIndexOf(0x0a) + 1;
      this.#rest = read.subarray(end);
      return read.subarray(0, end).toString("utf8");
    } finally {
      await handle.close();
    }
  }

  /** Puts `entries` on the branch; false at the first that does not follow the branch's newest. */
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
