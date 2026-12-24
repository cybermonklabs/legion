import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { jobRecord } from "./omp-jobs";
import { storedTextFrom } from "./omp-session-file";
import { fields, text } from "./omp-tool-kinds";
import { SESSION_EXIT } from "./omp-turn-rules";

const EXIT_MARK = JSON.stringify(SESSION_EXIT);

export class StoredExits {
  readonly #key: () => string | undefined;
  readonly #storage: () => HostSessionStorage | undefined;
  readonly #found: (at: number) => void;
  #read: { readonly key: string; offset: number } | undefined;
  readonly #exits = new Map<string, number>();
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

  restore(branch: readonly unknown[], entries: readonly unknown[]): number[] {
    this.#branch = exitIds(branch);
    for (const entry of entries) this.#keep(entry);
    return [...this.#exits].flatMap(([id, at]) => (this.#branch.has(id) ? [] : [at]));
  }

  moved(branch: readonly unknown[], entries: readonly unknown[]): number[] {
    this.#branch = exitIds(branch);
    return entries
      .flatMap((entry) => {
        const exit = this.#keep(entry);
        return exit === undefined || this.#branch.has(exit.id) ? [] : [exit.at];
      })
      .sort((one, other) => one - other);
  }

  #keep(entry: unknown): SessionExit | undefined {
    const exit = exitOf(entry);
    if (exit === undefined || this.#exits.has(exit.id)) return undefined;
    this.#exits.set(exit.id, exit.at);
    return exit;
  }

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

function exitIds(branch: readonly unknown[]): Set<string> {
  const held = new Set<string>();
  for (const entry of branch) {
    const id = exitId(entry);
    if (id !== undefined) held.add(id);
  }
  return held;
}

function exitId(entry: unknown): string | undefined {
  const found = fields(entry);
  if (found?.type !== "custom" || found.customType !== SESSION_EXIT) return undefined;
  return text(found.id);
}

interface SessionExit {
  readonly id: string;
  readonly at: number;
}

function exitOf(entry: unknown): SessionExit | undefined {
  const id = exitId(entry);
  const record = id === undefined ? undefined : jobRecord(entry);
  if (id === undefined || record?.kind !== "exit" || record.at === undefined) return undefined;
  return { at: record.at, id };
}
