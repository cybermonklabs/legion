import { mkdir, mkdtemp } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  linkTree,
  parseCachePath,
  populatePrivateBuildNatives,
  runPrivateBuildOmp,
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
const errors = await runPrivateBuildOmp(
  "the load of the plugin",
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
  }
);
if (errors.includes("Failed to load extension")) {
  throw new Error(`Oh My Pi did not load the plugin: ${errors}`);
}
orderParseCache(home);
await snapshotPrivateBuildParseCache(parseCachePath(cache), home);
await writeBuiltSize(cache, binary);
