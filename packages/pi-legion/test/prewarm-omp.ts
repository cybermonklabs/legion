import path from "node:path";
import { nativesCache } from "@legion/pi-shared/test/omp-natives";
import { keptParseCache, warmParseCache } from "@legion/pi-shared/test/omp-parse-cache";

const binary = process.env.LEGION_TEST_OMP;
if (!binary) throw new Error("Oh My Pi cache setup requires the pinned binary (LEGION_TEST_OMP)");

await warmParseCache(binary, await nativesCache(binary), await keptParseCache(binary), [
  path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
  path.resolve(import.meta.dir, "../extensions/legion.ts"),
]);
