import { copyFile, mkdtemp, rename, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { fillNativesCache, parseCacheOf } from "./omp-natives";
import { warmParseCache } from "./omp-parse-cache";

const extensions = process.argv.slice(2);
const output = extensions.pop();
const binary = Bun.which("omp");
if (output === undefined || extensions.length === 0 || binary === null) {
  throw new Error(
    "usage: bun warm-omp-cache.ts <extension>... <output>, with the pinned omp first on PATH"
  );
}

const root = await mkdtemp(path.join(tmpdir(), "omp-natives-"));
try {
  const natives = await fillNativesCache(root, binary, { everyVariant: true });
  await warmParseCache(binary, natives, extensions);
  const into = path.join(output, path.basename(natives));
  await copyFile(parseCacheOf(natives), parseCacheOf(into));
  await rename(natives, into);
} finally {
  await rm(root, { recursive: true, force: true });
}
