import { mkdir, mkdtemp } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  linkTree,
  parseCachePath,
  populatePrivateBuildNatives,
  writeBuiltSize,
} from "@legion/pi-shared/test/omp-natives";
import {
  orderParseCache,
  snapshotPrivateBuildParseCache,
} from "@legion/pi-shared/test/omp-parse-cache";

const [output] = process.argv.slice(2);
if (!output) {
  throw new Error("usage: bun packages/pi-envoy/test/build-omp-cache.ts <output directory>");
}
const binary = Bun.which("omp");
if (!binary) throw new Error("the Oh My Pi cache build finds no omp on PATH");

const home = await mkdtemp(path.join(tmpdir(), "omp-cache-"));
await mkdir(path.join(home, ".omp", "agent"), { recursive: true });
const cache = await populatePrivateBuildNatives(path.resolve(output), binary);
await linkTree(cache, path.join(home, ".omp", "natives"));
const HANG_MS = 300_000;
const errors = Bun.file(path.join(home, "stderr"));
const start = Bun.spawn(
  [
    binary,
    "models",
    "anthropic",
    "--json",
    "--kind",
    "all",
    "--no-extensions",
    "-e",
    path.resolve(import.meta.dir, "../extensions/envoy.ts"),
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
    stderr: errors,
    timeout: HANG_MS,
    killSignal: "SIGKILL",
  }
);
const code = await start.exited;
const stderr = await errors.text();
if (start.signalCode === "SIGKILL") {
  throw new Error(
    `Oh My Pi was killed while it loaded the plugin, which may take ${HANG_MS / 1000} s: ${stderr}`
  );
}
if (code !== 0 || stderr.includes("Failed to load extension")) {
  throw new Error(`Oh My Pi exited ${code} and did not load the plugin: ${stderr}`);
}
orderParseCache(home);
await snapshotPrivateBuildParseCache(parseCachePath(cache), home);
await writeBuiltSize(cache, binary);
