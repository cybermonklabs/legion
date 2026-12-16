/** What the generator tests share: the check of a committed file. */
import { readFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { firstDifference } from "./plans";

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
