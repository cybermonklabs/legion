import type { Stats } from "node:fs";
import { chmod, lstat, readdir, rm } from "node:fs/promises";
import { isAbsolute, join } from "node:path";

export async function removeTrees(directories: readonly string[], cwd?: string): Promise<void> {
  const failures: string[] = [];
  for (let index = directories.length - 1; index >= 0; index -= 1) {
    const directory = directories[index] as string;
    try {
      const target =
        cwd === undefined || directory === "" || isAbsolute(directory)
          ? directory
          : `${cwd}/${directory}`;
      await removeTree(target);
    } catch (error) {
      failures.push(`${directory}: ${error instanceof Error ? error.message : String(error)}`);
    }
  }
  if (failures.length > 0) {
    throw new Error(`temporary directories left behind:\n  ${failures.join("\n  ")}`);
  }
}

if (import.meta.main) {
  try {
    await removeTrees(process.argv.slice(2));
  } catch (error) {
    process.stderr.write(`${error instanceof Error ? error.message : String(error)}\n`);
    process.exit(1);
  }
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
