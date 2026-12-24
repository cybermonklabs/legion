import { mkdir, mkdtemp, rm, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fillNativesCache, linkTree } from "./omp-natives";
import { keepParseCache } from "./omp-parse-cache";

const extensions = process.argv.slice(2);
const output = extensions.pop();
const binary = Bun.which("omp");
if (output === undefined || extensions.length === 0 || binary === null) {
  throw new Error(
    "usage: bun warm-omp-cache.ts <extension>... <output>, with the pinned omp first on PATH"
  );
}

const natives = await fillNativesCache(output, binary);
const kept = `${natives}.parse-cache.db`;
const home = await mkdtemp(path.join(tmpdir(), "omp-warm-"));
try {
  await mkdir(path.join(home, ".omp", "agent"), { recursive: true });
  await linkTree(natives, path.join(home, ".omp", "natives"));
  const load = Bun.spawn(
    [
      binary,
      "models",
      "anthropic",
      "--json",
      "--kind",
      "all",
      "--no-extensions",
      ...extensions.flatMap((extension) => ["-e", path.resolve(extension)]),
    ],
    {
      cwd: home,
      env: {
        ...bunCacheOff,
        HOME: home,
        PATH: "/usr/local/bin:/usr/bin:/bin",
        PI_NOTIFICATIONS: "off",
        PI_NO_TITLE: "1",
        HTTPS_PROXY: "http://127.0.0.1:9",
        NO_PROXY: "127.0.0.1,localhost",
      },
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    }
  );
  const [code, stderr] = await Promise.all([load.exited, new Response(load.stderr).text()]);
  if (code !== 0)
    throw new Error(`${binary} exited ${code} loading ${extensions.join(", ")}: ${stderr}`);
  await keepParseCache(kept, home);
  await stat(kept).catch((error: unknown) => {
    throw new Error(`${binary} parsed no file of ${extensions.join(", ")}: ${stderr}`, {
      cause: error,
    });
  });
} finally {
  await rm(home, { recursive: true, force: true });
}
for (const lock of [`${natives}.lock`, `${kept}.lock`]) await rm(lock, { force: true });
