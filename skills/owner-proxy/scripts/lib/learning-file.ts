import { randomUUID } from "node:crypto";
import { open, readFile, rename, stat, unlink } from "node:fs/promises";
import { dirname } from "node:path";
import { captureCommand } from "./commands.ts";
import { replacePrinciple } from "./learning-types.ts";

async function update(path: string, line: string, previous?: string, remove = false) {
  const current = await readFile(path, "utf8");
  const ending = current.includes("\r\n") ? "\r\n" : "\n";
  const lines = current.split(/\r?\n/);
  let next: string;
  if (remove) {
    const index = lines.indexOf(line);
    if (index < 0) {
      if (previous && !lines.includes(previous))
        throw new Error("Neither reviewed version of the principle is in the file");
      return;
    }
    if (index !== lines.lastIndexOf(line))
      throw new Error("The reviewed line occurs twice in the file");
    lines.splice(index, 1, ...(previous ? [previous] : []));
    next = lines.join(ending);
  } else {
    next = replacePrinciple(current, line, previous);
  }
  if (next === current) return;
  const tmp = `${path}.${randomUUID()}.learn`;
  const handle = await open(tmp, "wx", (await stat(path)).mode & 0o777);
  try {
    await handle.writeFile(next);
    await handle.sync();
    await handle.close();
    if ((await readFile(path, "utf8")) !== current)
      throw new Error("The principles file changed during the edit");
    await rename(tmp, path);
    const directory = await open(dirname(path), "r");
    try {
      await directory.sync();
    } finally {
      await directory.close();
    }
    return;
  } finally {
    await handle.close();
    await unlink(tmp).catch((error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw error;
    });
  }
}

if (import.meta.main) {
  try {
    const path = process.argv[2];
    if (!path) throw new Error("A principles path is required");
    const { line, previous, remove } = JSON.parse(await Bun.stdin.text());
    await update(path, line, previous, remove);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}

export async function updatePrinciplesFile(
  path: string,
  line: string,
  previous?: string,
  remove = false
) {
  const result = await captureCommand(
    ["flock", "--exclusive", "--no-fork", `${path}.lock`, process.execPath, import.meta.path, path],
    {
      stdin: JSON.stringify({ line, previous, remove }),
      timeoutMs: 30_000,
    }
  );
  if (result.code !== 0)
    throw new Error(
      `Could not edit the principles file: ${result.stderr.trim() || "write did not finish"}`
    );
}
