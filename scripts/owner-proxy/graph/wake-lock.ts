import { Database } from "bun:sqlite";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { field } from "../../../skills/owner-proxy/scripts/lib/json.ts";

export type Held<T> = { held: true; value: T } | { held: false };

export async function withWakeLock<T>(state: string, body: () => Promise<T>): Promise<Held<T>> {
  await mkdir(state, { recursive: true });
  const lock = new Database(join(state, "wake.sqlite"), { create: true });
  try {
    try {
      lock.exec("BEGIN EXCLUSIVE");
    } catch (error) {
      if (field(error, "code") !== "SQLITE_BUSY") throw error;
      return { held: false };
    }
    return { held: true, value: await body() };
  } finally {
    lock.close();
  }
}
