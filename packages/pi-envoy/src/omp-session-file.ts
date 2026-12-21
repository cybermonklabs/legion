// An Oh My Pi session's active branch: read off the live session of its binding in this process,
// or through the release's session storage, whole or on from where the last read ended, and
// followed there as it grows.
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

/** The entries of an Oh My Pi session transcript a branch is made of, in order: each with an id,
 *  apart from the header; and when its first record that has a time was written, the header,
 *  else its first entry. */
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

/** Each of `entries` by its id. */
function entriesById(
  entries: readonly Record<string, unknown>[]
): Map<string, Record<string, unknown>> {
  const byId = new Map<string, Record<string, unknown>>();
  for (const entry of entries) byId.set(text(entry.id) ?? "", entry);
  return byId;
}

/** The active branch of `entries`, root first: the path from the last entry back through each
 *  parent. */
function branchOf(
  entries: readonly Record<string, unknown>[],
  byId = entriesById(entries)
): unknown[] {
  const branch: unknown[] = [];
  for (let entry = entries.at(-1); entry !== undefined; ) {
    branch.push(entry);
    const parent = text(entry.parentId);
    entry = parent === undefined ? undefined : byId.get(parent);
    // A cycle in a damaged transcript ends the walk.
    if (branch.length > byId.size) break;
  }
  return branch.reverse();
}

/** The key the release keeps a subagent's own session at, in the storage of the session that
 *  spawned it: that session's key without `.jsonl`, then `/<id>.jsonl` (`task/executor.ts:
 *  4416-4426`, `task/structured-subagent.ts:795-804`), as `artifactKey` joins them
 *  (`session/session-storage.ts:2870-2872`), the same under file and SQL storage for a key the
 *  release spells as a normalized path; a subagent's own subagent sits one level down, under the
 *  subagent's key (`task/structured-subagent.ts:814-821`). Undefined for an id that is no plain
 *  name. */
export function childSessionKey(sessionKey: string, id: string): string | undefined {
  if (!sessionKey.endsWith(".jsonl") || path.basename(id) !== id || id.startsWith(".")) {
    return undefined;
  }
  return `${sessionKey.slice(0, -".jsonl".length)}/${id}.jsonl`;
}

/** Where a child's own session is read: the active branch its own binding in this process holds
 *  (`live`), while one reports it, with any entry of that session by its id, one off the branch
 *  included (`entry`), when that session's header was written (`openedAt`), and the call results
 *  that binding heard end, which the branch may not hold yet (`results`), and which a read that
 *  finds one there lets go of (`confirmed`), else the session's storage at the child's key, whose
 *  first line is that header. */
export interface SessionSource {
  readonly live: () => readonly unknown[] | undefined;
  readonly entry: (id: string) => unknown;
  readonly openedAt: () => number | undefined;
  readonly results: () => Iterable<CallResult>;
  readonly confirmed: (toolCallId: string) => void;
  readonly storage: () => HostSessionStorage | undefined;
}

/** A session's active branch, root first, and any entry of the session by its id, one off the
 *  branch included (`transcriptMessages`' `entryOf`). */
export interface SessionRecords {
  readonly branch: readonly unknown[];
  readonly entryOf: (id: string) => unknown;
}

/** The records of the session `source` gives at `key`: its binding's own, else the transcript its
 *  storage holds. */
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

/** Follows a child's own session that no binding of this process reports, another process's run
 *  or a worker thread's, for `OmpAgentStreamHost.watch`. The release's storage has no change event
 *  (`session/session-storage.ts:474-910`), so a poll every 250 ms of the size it holds at the key
 *  puts a record the session gains in the bar within a second, also one made after the watch
 *  began: `readStoredSize` under SQL storage, a fresh read that sees every process's appends
 *  (`session/indexed-session-storage.ts:1529-1542`), else the size a read from past the end
 *  gives, one stat under file storage (`session/session-storage.ts:2234-2239`). */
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

/** The size `storage` holds at `key`, undefined where it holds none there yet. */
async function storedSize(storage: HostSessionStorage, key: string): Promise<number | undefined> {
  try {
    if (storage.readStoredSize !== undefined) return await storage.readStoredSize(key);
    return (await storedTextFrom(storage, key, Number.MAX_SAFE_INTEGER)).size;
  } catch {
    return undefined;
  }
}

/** Whether `storage` holds a session at `key`. */
export async function sessionStored(storage: HostSessionStorage, key: string): Promise<boolean> {
  return ((await storedSize(storage, key)) ?? 0) > 0;
}

/** The text `storage` holds at `key` past the byte `from`, with the size the read saw. */
export async function storedTextFrom(
  storage: HostSessionStorage,
  key: string,
  from: number
): Promise<{ readonly text: string; readonly size: number }> {
  if (storage.readTextFrom !== undefined) return storage.readTextFrom(key, from);
  const bytes = Buffer.from(await storage.readText(key));
  return { size: bytes.length, text: bytes.subarray(from).toString("utf8") };
}

/**
 * The calls of a session's active branch (`BranchCalls`), each read reading only what the branch
 * gained since the last: off the live session of its binding while one reports it, each call
 * result that binding heard end added where the branch holds none of it yet (`BranchCalls.heard`),
 * else through the storage at its key, where an entry that follows the branch's newest goes on
 * the branch. An entry that starts another branch, a transcript that shrank, or a move between
 * the two sources has the whole branch read again, and the work the old reading recorded is
 * forgotten first (`AgentWork.clear` of the session's child). The records are events on `work`
 * under `scope`, the session's own scope, root first and its child last; each child they start is
 * kept as `keeper` keeps it, and its first record, the child's start, is an event too
 * (`noteWork`'s `opened`). Reads run one at a time, in the order asked.
 */
export class SessionFileCalls<T extends ChildTimes> {
  readonly #key: string;
  readonly #source: SessionSource;
  readonly #keeper: ChildKeeper<T>;
  readonly #work: AgentWork<T>;
  readonly #scope: readonly string[];
  /** What the last read read: the live branch, or the storage. */
  #from: "live" | "stored" | undefined;
  /** The bytes of whole lines read through the storage. */
  #offset = 0;
  /** How many entries of the live branch were read. */
  #liveCount = 0;
  readonly #ids = new Set<string>();
  #leaf: string | undefined;
  #walk: BranchCalls<T>;
  /** Whether the next read through the storage reads the whole transcript again: one doing so was
   *  cut off before it was done. */
  #readWhole = false;
  /** Whether the session's first record that has a time was read. */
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

  /** Reads what the branch gained since the last read: false, with no event given to the work,
   *  where `current` says the read no longer matters, and the next read reads what this one would
   *  have. */
  read(current: () => boolean): Promise<boolean> {
    return this.#serial(() => this.#read(current));
  }

  /** The branch's calls, oldest first, once what it gained is read (`read`); undefined where
   *  `current` says the read no longer matters. */
  calls(current: () => boolean): Promise<BranchCall[] | undefined> {
    return this.#serial(async () => ((await this.#read(current)) ? this.#walk.calls() : undefined));
  }

  /** The `task` calls the branch read so far holds no result of. */
  openTasks(): OpenTaskCall[] {
    return this.#walk.openTasks();
  }

  /** Runs `work` once every read asked before it ended. */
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

  /** Reads the live branch `entries` on from the last read of it, or whole where it no longer
   *  follows that read. */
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

  /** Starts reading the branch anew from `from`, forgetting what the last reading recorded. */
  #restart(from: "live" | "stored"): void {
    this.#from = from;
    this.#ids.clear();
    const child = this.#scope.at(-1);
    if (child !== undefined) this.#work.clear(child);
    this.#walk = new BranchCalls(this.#work, this.#keeper, this.#scope);
  }

  /** Gives the work the session's first record, written at `at`, once. */
  #open(at: number | undefined): void {
    if (this.#opened || at === undefined) return;
    this.#opened = true;
    noteWork(this.#work, { at, kind: "opened" }, this.#keeper, this.#scope);
  }

  /** The whole lines the storage holds at the key past the byte `from`, or undefined for a
   *  transcript that shrank; a line still being written is read with the next. */
  async #gained(from: number): Promise<string | undefined> {
    const storage = this.#source.storage();
    if (storage === undefined) return "";
    const { size, text: gained } = await storedTextFrom(storage, this.#key, from);
    if (size < from) return undefined;
    const whole = gained.slice(0, gained.lastIndexOf("\n") + 1);
    this.#offset = from + Buffer.byteLength(whole);
    return whole;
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
