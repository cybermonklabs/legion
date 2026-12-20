// The `session_exit` entries of an Oh My Pi session's own stored transcript that its active branch
// does not hold: an exit the session's earlier process wrote after this process took the session
// up, which the release keeps as a side branch, the leaf staying this process's
// (`session/session-manager.ts:3500-3546`, `:3548-3560` at 18.18.6-sami.20261219-064046).
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { jobRecord, SESSION_EXIT } from "./omp-jobs";
import { storedTextFrom } from "./omp-session-file";
import { fields, text } from "./omp-tool-kinds";

/** The marker each `session_exit` line holds, which saves parsing every other line. */
const EXIT_MARK = JSON.stringify(SESSION_EXIT);

/**
 * Follows a session's own stored transcript through the release's storage, file and SQL alike, for
 * the exits of the processes before this one: each read reads the whole lines the storage gained
 * since the last, and `found` hears each exit the branch the records are read along does not hold,
 * with the time that exit recorded, once. Reads run one at a time; one asked during a read runs
 * after it.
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

  /** The branch the records are read along is `branch` now: the times of the exits read before
   *  that it does not hold, for the work read again to take. An entry's kind is read off the
   *  entry alone, since a message behind a compaction's cut reads its body from the release's
   *  store. */
  restore(branch: readonly unknown[]): number[] {
    const held = new Set<string>();
    for (const raw of branch) {
      const entry = fields(raw);
      const id = text(entry?.id);
      if (id !== undefined && entry?.type === "custom" && entry.customType === SESSION_EXIT) {
        held.add(id);
      }
    }
    this.#branch = held;
    return [...this.#exits].flatMap(([id, at]) => (held.has(id) ? [] : [at]));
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
      const id = text(fields(entry)?.id);
      const record = jobRecord(entry);
      if (id === undefined || record?.kind !== "exit" || record.at === undefined) continue;
      if (this.#exits.has(id)) continue;
      this.#exits.set(id, record.at);
      if (!this.#branch.has(id)) this.#found(record.at);
    }
  }
}
