import { writeSync } from "node:fs";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  linkTree,
  nativesCache,
  parseCachePath,
  requireOmpCacheTime,
  runOmpCacheCommand,
  writeOrdinaryCacheSize,
} from "@legion/pi-shared/test/omp-natives";
import { keepParseCache, preparePrewarmParseCache } from "@legion/pi-shared/test/omp-parse-cache";

const { LEGION_DEADLINE_END: end } = process.env;
if (end === undefined || !/^[0-9]+$/.test(end) || !Number.isSafeInteger(Number(end) * 1_000)) {
  throw new Error(
    `LEGION_DEADLINE_END is ${JSON.stringify(end)}, not whole epoch seconds, so Oh My Pi cache setup has no deadline`
  );
}
process.env.LEGION_PROOF_DEADLINE_MS = String(Number(end) * 1_000);
requireOmpCacheTime("Oh My Pi cache setup start");
const binary = Bun.which("omp");
if (!binary) throw new Error("Oh My Pi cache setup finds no omp on PATH");

const home = await mkdtemp(path.join(tmpdir(), "pi-legion-warm-"));
const failures: unknown[] = [];
try {
  requireOmpCacheTime("Oh My Pi cache HOME setup");
  await mkdir(path.join(home, ".omp", "agent"), { recursive: true });
  recordPhase("native-cache-preparation-composite-begin");
  const cache = await nativesCache(binary);
  recordPhase("native-cache-preparation-composite-end");
  requireOmpCacheTime("Oh My Pi cache native linking");
  await linkTree(cache, path.join(home, ".omp", "natives"));
  recordPhase("models-begin");
  await runOmpCacheCommand(
    "Oh My Pi cache setup",
    [
      binary,
      "models",
      "anthropic",
      "--json",
      "--kind",
      "all",
      "--no-extensions",
      "-e",
      path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
      "-e",
      path.resolve(import.meta.dir, "../extensions/legion.ts"),
    ],
    {
      cwd: home,
      env: {
        HOME: home,
        PATH: "/usr/local/bin:/usr/bin:/bin",
        PI_NOTIFICATIONS: "off",
        PI_NO_TITLE: "1",
        HTTPS_PROXY: "http://127.0.0.1:9",
        NO_PROXY: "127.0.0.1,localhost",
      },
      stdout: "ignore",
    }
  );
  recordPhase("models-complete");
  recordPhase("parse-retention-begin");
  requireOmpCacheTime("Oh My Pi cache parse validation");
  await preparePrewarmParseCache(home);
  requireOmpCacheTime("Oh My Pi cache parse retention");
  await keepParseCache(parseCachePath(cache), home);
  requireOmpCacheTime("Oh My Pi cache size metadata");
  await writeOrdinaryCacheSize(cache, binary);
  recordPhase("parse-retention-complete");
} catch (error) {
  failures.push(error);
}
try {
  await rm(home, { recursive: true, force: true });
} catch (error) {
  failures.push(error);
}
if (failures.length === 1) throw failures[0];
if (failures.length > 1) {
  throw new AggregateError(failures, "Oh My Pi cache setup failed", { cause: failures[0] });
}
requireOmpCacheTime("Oh My Pi cache setup completion");

function recordPhase(phase: string): void {
  try {
    writeSync(2, `omp-prewarm phase=${phase} elapsed_ms=${Math.round(performance.now())}\n`);
  } catch {}
}
