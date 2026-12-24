import { copyFile, mkdtemp, rm } from "node:fs/promises";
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
  const natives = await fillNativesCache(root, binary);
  const kept = parseCacheOf(natives);
  await warmParseCache(binary, natives, kept, extensions);
  await copyFile(kept, parseCacheOf(path.join(output, path.basename(natives))));
} finally {
  await rm(root, { recursive: true, force: true });
}
