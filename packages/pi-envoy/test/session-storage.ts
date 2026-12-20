// Stand-ins for the release's session storage (`HostSessionStorage`): one over files on disk, as
// file storage keeps a session, and one over rows held in memory, as SQL storage keeps it, with no
// file anywhere.
import { open, readFile } from "node:fs/promises";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";

/** Sessions kept as files at their keys, with the methods the release's file storage has
 *  (`readText`, `readTextFrom`; `session/session-storage.ts:2207-2239`). */
export const fileSessionStorage: HostSessionStorage = {
  readText: (key) => readFile(key, "utf8"),
  readTextFrom: async (key, offset) => {
    const handle = await open(key, "r");
    try {
      const { size } = await handle.stat();
      if (offset >= size) return { size, text: "" };
      const bytes = Buffer.alloc(size - offset);
      const { bytesRead } = await handle.read(bytes, 0, bytes.length, offset);
      return { size, text: bytes.subarray(0, bytesRead).toString("utf8") };
    } finally {
      await handle.close();
    }
  },
};

/** Sessions kept as rows in memory under their keys, as SQL storage keeps them: nothing is
 *  written to disk, so only a read through the storage finds a session. */
export class RowSessionStorage implements HostSessionStorage {
  readonly rows = new Map<string, string>();
  /** The keys read, each once. */
  readonly read = new Set<string>();
  /** Reads of each key held back until its promise settles, for a row that orders a late read. */
  readonly held = new Map<string, Promise<void>>();
  /** Reads of each key that find no row there, failed only once its promise settles: a read begun
   *  before the session's first write that ends after it, as a read of a file not yet made can. */
  readonly missing = new Map<string, Promise<void>>();

  append(key: string, text: string): void {
    this.rows.set(key, (this.rows.get(key) ?? "") + text);
  }

  readonly readText = async (key: string): Promise<string> => {
    await this.held.get(key);
    this.read.add(key);
    const row = this.rows.get(key);
    if (row === undefined) {
      await this.missing.get(key);
      throw new Error(`no session row at ${key}`);
    }
    return row;
  };

  readonly readTextFrom = async (
    key: string,
    offset: number
  ): Promise<{ readonly text: string; readonly size: number }> => {
    const bytes = Buffer.from(await this.readText(key));
    return { size: bytes.length, text: bytes.subarray(offset).toString("utf8") };
  };

  readonly readStoredSize = async (key: string): Promise<number> =>
    Buffer.byteLength(await this.readText(key));
}
