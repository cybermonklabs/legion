import { randomUUID } from "node:crypto";
import { mkdir, open, readFile, rename, unlink } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { datedDays, insertInDay } from "./entry-format.ts";
import { acquireExclusiveFlock } from "./file-flock.ts";
import type { InsertResult, LedgerBackend, LedgerInsert } from "./ledger.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

async function read(path: string): Promise<string> {
  checkWakeDeadline();
  try {
    return await readFile(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return "";
    throw error;
  }
}

async function insertFile(
  path: string,
  token: string,
  inserts: readonly LedgerInsert[]
): Promise<InsertResult> {
  const current = await read(path);
  if (current !== token) return { status: "stale" };
  const temporary = `${path}.${randomUUID()}.new`;
  const file = await open(temporary, "wx", 0o600);
  try {
    const markdown = inserts.reduce(
      (text, { day, section, rendered }) => insertInDay(text, day, section, rendered),
      current
    );
    await file.writeFile(markdown);
    await file.sync();
    await file.close();
    checkWakeDeadline();
    await rename(temporary, path);
    const directory = await open(dirname(path), "r");
    try {
      await directory.sync();
    } finally {
      await directory.close();
    }
    return { status: "sent" };
  } finally {
    await file.close();
    await unlink(temporary).catch((error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw error;
    });
  }
}

export function fileBackend(ref: string): LedgerBackend {
  const path = resolve(ref);
  const insertBatch: NonNullable<LedgerBackend["insertBatch"]> = async (snapshot, inserts) => {
    checkWakeDeadline();
    await mkdir(dirname(path), { recursive: true, mode: 0o700 });
    const lock = await open(`${path}.lock`, "a", 0o600);
    try {
      if (!(await acquireExclusiveFlock(lock.fd, 5_000)))
        return { status: "rejected", reason: "The ledger file lock stayed busy" };
      return await insertFile(path, snapshot.token, inserts);
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      return { status: "ambiguous", reason: String(error) };
    } finally {
      await lock.close();
    }
  };
  return {
    dated: true,
    async days() {
      return datedDays(await read(path));
    },
    async read() {
      const markdown = await read(path);
      return { token: markdown, markdown };
    },
    insert(snapshot, day, section, rendered) {
      return insertBatch(snapshot, [{ day, section, rendered }]);
    },
    insertBatch,
  };
}
