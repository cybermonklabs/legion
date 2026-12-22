import { readFile, realpath, stat } from "node:fs/promises";
import { isAbsolute, join, relative, sep } from "node:path";
import type { z } from "zod";

export type ReadText = (file: string) => Promise<string>;

/** Read a completed private capture on an immutable mount, not paths outside that capture. */
export async function evidenceFiles(dir: string): Promise<ReadText> {
  const root = await realpath(dir);
  return async (file) => {
    try {
      const path = await realpath(join(root, file));
      const within = relative(root, path);
      if (within === ".." || within.startsWith(`..${sep}`) || isAbsolute(within))
        throw new Error("path leaves the run directory");
      if (!(await stat(path)).isFile()) throw new Error("not a regular file");
      return await readFile(path, "utf8");
    } catch {
      throw new Error(`missing or unreadable evidence file: ${file}`);
    }
  };
}

export async function read<T>(source: ReadText, file: string, schema: z.ZodType<T>): Promise<T> {
  const text = await source(file);
  try {
    return schema.parse(JSON.parse(text));
  } catch {
    throw new Error(`invalid evidence file: ${file}`);
  }
}
