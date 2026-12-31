import { randomUUID } from "node:crypto";
import { mkdir, open, readFile, rename, unlink } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { datedDays, insertInDay } from "./entry-format.ts";
import type { InsertResult, LedgerBackend } from "./ledger.ts";
import { checkWakeDeadline, WakeDeadlineExceeded, wakeDeadlineSignal } from "./wake-deadline.ts";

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
  day: string,
  section: string,
  rendered: string
): Promise<InsertResult> {
  const current = await read(path);
  if (current !== token) return { status: "stale" };
  const temporary = `${path}.${randomUUID()}.new`;
  const file = await open(temporary, "wx", 0o600);
  try {
    await file.writeFile(insertInDay(current, day, section, rendered));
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
  return {
    dated: true,
    async days() {
      return datedDays(await read(path));
    },
    async read() {
      const markdown = await read(path);
      return { token: markdown, markdown };
    },
    async insert(snapshot, day, section, rendered) {
      checkWakeDeadline();
      await mkdir(dirname(path), { recursive: true, mode: 0o700 });
      const lock = await open(`${path}.lock`, "a", 0o600);
      try {
        checkWakeDeadline();
        const child = Bun.spawn(
          ["flock", "--exclusive", "--wait", "5", "--conflict-exit-code", "75", "0"],
          {
            stdin: lock.fd,
            stdout: "ignore",
            stderr: "pipe",
            signal: wakeDeadlineSignal(),
          }
        );
        const [end, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
        checkWakeDeadline();
        if (end === 75) return { status: "rejected", reason: "The ledger file lock stayed busy" };
        if (end !== 0) return { status: "ambiguous", reason: stderr.trim() };
        // flock leaves the lock on our open file description until this handle closes.
        return await insertFile(path, snapshot.token, day, section, rendered);
      } catch (error) {
        if (error instanceof WakeDeadlineExceeded) throw error;
        return { status: "ambiguous", reason: String(error) };
      } finally {
        await lock.close();
      }
    },
  };
}
