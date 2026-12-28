import { readdirSync } from "node:fs";
import { open, readFile } from "node:fs/promises";
import path from "node:path";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";

export function keysIn(keys: Iterable<string>, dir: string, pattern: string): string[] {
  const suffix = pattern.slice(1);
  return [...keys].filter((key) => path.dirname(key) === dir && key.endsWith(suffix));
}

export const fileSessionStorage: HostSessionStorage = {
  listFilesSync: (dir, pattern) => {
    try {
      return keysIn(
        readdirSync(dir).map((name) => path.join(dir, name)),
        dir,
        pattern
      );
    } catch {
      return [];
    }
  },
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

export class RowSessionStorage implements HostSessionStorage {
  readonly rows = new Map<string, string>();
  readonly read = new Set<string>();
  readonly held = new Map<string, Promise<void>>();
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

  readonly listFilesSync = (dir: string, pattern: string): string[] =>
    keysIn(this.rows.keys(), dir, pattern);
}
