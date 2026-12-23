import { expect, test } from "bun:test";
import * as path from "node:path";
import { crossImports } from "@legion/pi-shared/test/cross-imports";

const packageRoot = path.resolve(import.meta.dir, "..");

test("no shipped source imports the Envoy plugin's", () => {
  expect(crossImports(packageRoot, path.resolve(packageRoot, "../pi-envoy"))).toEqual([]);
});
