// The `session_exit` entries of an Oh My Pi session's own stored transcript that its active branch
// does not hold: an exit the session's earlier process wrote after this process took the session
// up, which the release keeps as a side branch, the leaf staying this process's
// (`session/session-manager.ts:3500-3546`, `:3548-3560` at 18.18.6-sami.20261219-064046).
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { jobRecord } from "./omp-jobs";
import { storedTextFrom } from "./omp-session-file";
import { fields, text } from "./omp-tool-kinds";
import { SESSION_EXIT } from "./omp-turn-rules";

/** The marker each `session_exit` line holds, which saves parsing every other line. */
const EXIT_MARK = JSON.stringify(SESSION_EXIT);

/**
 * Follows a session's own stored transcript through the release's storage, file and SQL alike, for
 * the exits of the processes before this one: each read reads the whole lines the storage gained
 * since the last, and `found` hears each exit the branch the records are read along does not hold,
 * with the time that exit recorded, once. Reads run one at a time; one asked during a read runs
 * after it. The entries of the session's file the host holds give their exits at once, at a
 * restore and at a move back (`restore`, `moved`), so the work they end is never drawn without
 * them.
 */
export class StoredExits {
  readonly #key: () => string | undefined;
  readonly #storage: () => HostSessionStorage | undefined;
  readonly #found: (at: number) => void;
  /** The key read, and the bytes of whole lines read of it. */
  #read: { readonly key: string; offset: number } | undefined;
  /** Each exit read, by its entry's id, with the time it recorded. */
  readonly #exits = new Map<string, number>();
  /** The exits the branch the records are read along holds, which its records give in order. */
  #branch: ReadonlySet<string> = new Set();
  #reading = false;
  #again = false;

  constructor(
    key: () => string | undefined,
    storage: () => HostSessionStorage | undefined,
    found: (at: number) => void
  ) {
    this.#key = key;
    this.#storage = storage;
    this.#found = found;
  }

  /** The branch the records are read along is `branch` now, and `entries` every entry of the
   *  session's file the host holds, each branch's: keeps each exit among them, and gives the times
   *  of every exit read that `branch` does not hold, for the work read again to take. */
  restore(branch: readonly unknown[], entries: readonly unknown[]): number[] {
    this.#branch = exitIds(branch);
    for (const entry of entries) this.#keep(entry);
    return [...this.#exits].flatMap(([id, at]) => (this.#branch.has(id) ? [] : [at]));
  }

  /** The host moved back to the session, whose work kept what it read: as `restore`, but gives
   *  only the exits off `branch` that no read gave before, oldest first. */
  moved(branch: readonly unknown[], entries: readonly unknown[]): number[] {
    this.#branch = exitIds(branch);
    return entries
      .flatMap((entry) => {
        const exit = this.#keep(entry);
        return exit === undefined || this.#branch.has(exit.id) ? [] : [exit.at];
      })
      .sort((one, other) => one - other);
  }

  /** Keeps `entry` where it is an exit no read gave before, by its id with the time it recorded:
   *  that exit, else none. */
  #keep(entry: unknown): SessionExit | undefined {
    const exit = exitOf(entry);
    if (exit === undefined || this.#exits.has(exit.id)) return undefined;
    this.#exits.set(exit.id, exit.at);
    return exit;
  }

  /** Reads what the storage gained since the last read. */
  read(): void {
    if (this.#reading) {
      this.#again = true;
      return;
    }
    this.#reading = true;
    void (async () => {
      try {
        do {
          this.#again = false;
          await this.#readOnce();
        } while (this.#again);
      } catch {
        // A transcript the storage holds none of yet, a fresh session's, is read at the next ask.
      } finally {
        this.#reading = false;
      }
    })();
  }

  async #readOnce(): Promise<void> {
    const key = this.#key();
    const storage = this.#storage();
    if (key === undefined || storage === undefined) return;
    if (this.#read?.key !== key) this.#read = { key, offset: 0 };
    const read = this.#read;
    const { size, text: gained } = await storedTextFrom(storage, key, read.offset);
    if (size < read.offset) {
      read.offset = 0;
      this.#again = true;
      return;
    }
    const whole = gained.slice(0, gained.lastIndexOf("\n") + 1);
    read.offset += Buffer.byteLength(whole);
    for (const line of whole.split("\n")) {
      if (!line.includes(EXIT_MARK)) continue;
      let entry: unknown;
      try {
        entry = JSON.parse(line);
      } catch {
        continue;
      }
      const exit = this.#keep(entry);
      if (exit !== undefined && !this.#branch.has(exit.id)) this.#found(exit.at);
    }
  }
}

/** The ids of the `session_exit` entries of `branch`. */
function exitIds(branch: readonly unknown[]): Set<string> {
  const held = new Set<string>();
  for (const entry of branch) {
    const id = exitId(entry);
    if (id !== undefined) held.add(id);
  }
  return held;
}

/** The id of `entry` where it is a `session_exit`, read off the entry alone, since a message
 *  behind a compaction's cut reads its body from the release's store. */
function exitId(entry: unknown): string | undefined {
  const found = fields(entry);
  if (found?.type !== "custom" || found.customType !== SESSION_EXIT) return undefined;
  return text(found.id);
}

/** A `session_exit` entry: its id, and the time it recorded. */
interface SessionExit {
  readonly id: string;
  readonly at: number;
}

/** The exit `entry` holds; none for any other entry and for one that gives no time. */
function exitOf(entry: unknown): SessionExit | undefined {
  const id = exitId(entry);
  const record = id === undefined ? undefined : jobRecord(entry);
  if (id === undefined || record?.kind !== "exit" || record.at === undefined) return undefined;
  return { at: record.at, id };
}
