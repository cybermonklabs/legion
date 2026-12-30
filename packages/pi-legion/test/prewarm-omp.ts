import { Database } from "bun:sqlite";
import { writeSync } from "node:fs";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  fillNativesCache,
  linkTree,
  parseCachePath,
  startupStderr,
  writeBuiltSize,
} from "@legion/pi-shared/test/omp-natives";
import { keepParseCache } from "@legion/pi-shared/test/omp-parse-cache";

function prewarmPhase(phase: string, fields: Record<string, unknown> = {}): void {
  writeSync(
    2,
    `BUN_PREWARM ${JSON.stringify({
      utc: new Date().toISOString(),
      clock: "process_hrtime",
      monotonic_ns: process.hrtime.bigint().toString(),
      pid: process.pid,
      target: "//packages/pi-legion:omp_test_cache",
      phase,
      ...fields,
      home,
    })}\n`
  );
}

const [output] = process.argv.slice(2);
if (!output)
  throw new Error("usage: bun packages/pi-legion/test/prewarm-omp.ts <output directory>");
const binary = Bun.which("omp");
if (!binary) throw new Error("Oh My Pi cache setup finds no omp on PATH");

const home = await mkdtemp(path.join(tmpdir(), "pi-legion-warm-"));
try {
  await mkdir(path.join(home, ".omp", "agent"), { recursive: true });
  prewarmPhase("fill:begin");
  const cache = await fillNativesCache(path.resolve(output), binary);
  prewarmPhase("fill:end");
  prewarmPhase("link:begin");
  await linkTree(cache, path.join(home, ".omp", "natives"));
  prewarmPhase("link:end");
  prewarmPhase("spawn:begin");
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
        PI_DEBUG_STARTUP: "1",
        HTTPS_PROXY: "http://127.0.0.1:9",
        NO_PROXY: "127.0.0.1,localhost",
      },
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
      timeout: 60_000,
    }
  );
  prewarmPhase("spawn:end", { child_pid: probe.pid });
  prewarmPhase("join:begin", { child_pid: probe.pid });
  const [code, stderr] = await Promise.all([
    probe.exited.then((code) => {
      prewarmPhase("child:exited", { child_pid: probe.pid, code });
      return code;
    }),
    startupStderr(probe.stderr, { home, child_pid: probe.pid, child: "prewarm-models" }),
  ]);
  prewarmPhase("join:end", { child_pid: probe.pid, code });
  if (code !== 0) throw new Error(`Oh My Pi cache setup exited ${code}: ${stderr}`);
  const kept = parseCachePath(cache);
  prewarmPhase("parse:keep:begin");
  await keepParseCache(kept, home);
  prewarmPhase("parse:keep:end");
  if (!(await Bun.file(kept).exists())) {
    throw new Error(
      `Oh My Pi's start kept no parse of the plugins, so the built cache would hold no ${path.basename(kept)}`
    );
  }
  prewarmPhase("parse:order:begin");
  orderRowsForIdenticalBuilds(kept);
  prewarmPhase("parse:order:end");
  prewarmPhase("size:begin");
  await writeBuiltSize(cache, binary);
  prewarmPhase("size:end");
} finally {
  prewarmPhase("cleanup:begin");
  await rm(home, { recursive: true, force: true });
  prewarmPhase("cleanup:end");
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
