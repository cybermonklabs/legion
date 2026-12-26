import { Database } from "bun:sqlite";
import { writeSync } from "node:fs";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  fillNativesCache,
  linkTree,
  parseCachePath,
  writeBuiltSize,
} from "@legion/pi-shared/test/omp-natives";
import { keepParseCache } from "@legion/pi-shared/test/omp-parse-cache";

const [output] = process.argv.slice(2);
if (!output)
  throw new Error("usage: bun packages/pi-legion/test/prewarm-omp.ts <output directory>");
const binary = Bun.which("omp");
if (!binary) throw new Error("Oh My Pi cache setup finds no omp on PATH");

const home = await mkdtemp(path.join(tmpdir(), "pi-legion-warm-"));
try {
  await mkdir(path.join(home, ".omp", "agent"), { recursive: true });
  recordPhase("native-cache-preparation-composite-begin");
  const cache = await fillNativesCache(path.resolve(output), binary);
  recordPhase("native-cache-preparation-composite-end");
  await linkTree(cache, path.join(home, ".omp", "natives"));
  recordPhase("models-begin");
  const probe = Bun.spawn(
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
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
      timeout: 60_000,
    }
  );
  const [code, stderr] = await Promise.all([
    probe.exited.then((code) => {
      recordPhase("models-exit-observed", probe);
      return code;
    }),
    new Response(probe.stderr).text().then((stderr) => {
      recordPhase("models-stderr-drain-complete");
      return stderr;
    }),
  ]);
  if (code !== 0) throw new Error(`Oh My Pi cache setup exited ${code}: ${stderr}`);
  recordPhase("parse-retention-begin");
  const kept = parseCachePath(cache);
  await keepParseCache(kept, home);
  if (!(await Bun.file(kept).exists())) {
    throw new Error(
      `Oh My Pi's start kept no parse of the plugins, so the built cache would hold no ${path.basename(kept)}`
    );
  }
  orderRowsForIdenticalBuilds(kept);
  await writeBuiltSize(cache, binary);
  recordPhase("parse-retention-complete");
} finally {
  await rm(home, { recursive: true, force: true });
}

function recordPhase(phase: string, probe?: Bun.Subprocess): void {
  try {
    writeSync(
      2,
      `omp-prewarm phase=${phase} elapsed_ms=${Math.round(performance.now())}${probe ? ` exitCode=${probe.exitCode} signalCode=${probe.signalCode}` : ""}\n`
    );
  } catch {}
}

function orderRowsForIdenticalBuilds(parseCache: string): void {
  const database = new Database(parseCache);
  try {
    database.run("CREATE TEMP TABLE parsed AS SELECT * FROM extension_parse_cache");
    database.run("DELETE FROM extension_parse_cache");
    database.run("INSERT INTO extension_parse_cache SELECT * FROM parsed ORDER BY cache_key");
    database.run("VACUUM");
  } finally {
    database.close();
  }
}
