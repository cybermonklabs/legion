import { randomUUID } from "node:crypto";
import { mkdir, open, readFile, rename, unlink } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { datedDays, insertInDay } from "./entry-format.ts";
import type { InsertResult, LedgerBackend } from "./ledger.ts";
import { checkWakeDeadline, wakeDeadlineSignal } from "./wake-deadline.ts";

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

if (import.meta.main) {
  const path = process.argv[2] as string;
  const input = JSON.parse(await Bun.stdin.text());
  console.log(
    JSON.stringify(await insertFile(path, input.token, input.day, input.section, input.rendered))
  );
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
      checkWakeDeadline();
      const child = Bun.spawn(
        [
          "flock",
          "--exclusive",
          "--wait",
          "5",
          "--conflict-exit-code",
          "75",
          "--no-fork",
          `${path}.lock`,
          process.execPath,
          import.meta.path,
          path,
        ],
        {
          stdin: new Blob([JSON.stringify({ token: snapshot.token, day, section, rendered })]),
          stdout: "pipe",
          stderr: "pipe",
          signal: wakeDeadlineSignal(),
        }
      );
      const [end, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      checkWakeDeadline();
      if (end === 75) return { status: "rejected", reason: "The ledger file lock stayed busy" };
      return end === 0
        ? (JSON.parse(stdout) as InsertResult)
        : { status: "ambiguous", reason: stderr.trim() };
    },
  };
}
