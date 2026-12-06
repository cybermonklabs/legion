/** What the tests of the generators share: scratch directories and the check of a committed file. */
import { afterEach } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import { firstDifference } from "./plans";

/**
 * A function that makes a scratch directory under the temporary directory, its name starting with
 * `prefix`. Called at the top level of a test file, it removes after each test the directories
 * that the test made.
 */
export function scratchDirectories(prefix: string): () => Promise<string> {
  const made: string[] = [];
  afterEach(async () => {
    await Promise.all(
      made.splice(0).map((directory) => rm(directory, { recursive: true, force: true }))
    );
  });
  return async () => {
    const directory = await mkdtemp(join(tmpdir(), prefix));
    made.push(directory);
    return directory;
  };
}

/**
 * Throws at the first line where a committed file of `committedDir` differs from the file of one
 * name that a generator wrote into `outDir`, for each of `files`, naming the command that writes
 * the committed file.
 */
export async function expectCommitted(
  outDir: string,
  committedDir: string,
  files: string[],
  command: string
): Promise<void> {
  for (const file of files) {
    const d = firstDifference(
      await readFile(join(outDir, file), "utf8"),
      await readFile(join(committedDir, file), "utf8")
    );
    if (d !== undefined) {
      throw new Error(
        `${basename(committedDir)}/${file}:${d.line} differs from the script's output; run ${command}\n` +
          `  committed: ${JSON.stringify(d.have)}\n  script:    ${JSON.stringify(d.want)}`
      );
    }
  }
}
