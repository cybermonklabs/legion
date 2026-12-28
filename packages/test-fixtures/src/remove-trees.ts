import type { Stats } from "node:fs";
import { chmod, lstat, readdir, rm } from "node:fs/promises";
import { join } from "node:path";

if (import.meta.main) {
  if (process.argv[2] === "--serve") {
    process.on("message", async (directories: string[]) => {
      process.send?.({ error: await removeTrees(directories) });
    });
  } else {
    const failure = await removeTrees(process.argv.slice(2));
    if (failure !== null) {
      process.stderr.write(`${failure}\n`);
      process.exit(1);
    }
  }
}

async function removeTrees(directories: string[]): Promise<string | null> {
  const failures: string[] = [];
  for (const directory of directories.reverse()) {
    try {
      await removeTree(directory);
    } catch (error) {
      failures.push(`${directory}: ${error instanceof Error ? error.message : String(error)}`);
    }
  }
  return failures.length === 0 ? null : `temporary directories left behind:\n  ${failures.join("\n  ")}`;
}

async function removeTree(directory: string): Promise<void> {
  await makeWritable(directory);
  await rm(directory, { recursive: true, force: true });
}

async function makeWritable(path: string): Promise<void> {
  const entry = await makeSelfWritable(path);
  if (entry === undefined || !entry.isDirectory()) return;
  let entries: string[];
  try {
    entries = await readdir(path);
  } catch {
    return;
  }
  for (const name of entries) await makeWritable(join(path, name));
}

async function makeSelfWritable(path: string): Promise<Stats | undefined> {
  let entry: Stats;
  try {
    entry = await lstat(path);
  } catch {
    return undefined;
  }
  if (entry.isSymbolicLink()) return undefined;
  if (!entry.isDirectory()) return entry;
  const mode = entry.mode & 0o7777;
  const wanted = mode | 0o700;
  if (wanted !== mode) {
    try {
      await chmod(path, wanted);
    } catch {}
  }
  return entry;
}
