import { expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract";

function json(relative: string): unknown {
  return JSON.parse(readFileSync(path.resolve(import.meta.dir, relative), "utf8"));
}

test("package.json names no daemon API contract, and the plugin speaks this tree's", () => {
  const manifest = json("../package.json") as PluginManifest;
  expect(manifest.legion?.daemonApiVersion).toBeUndefined();
  const fixtures = path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api");
  const released = json(path.join(fixtures, "released-contracts.json")) as readonly number[];
  const contracts = path.join(fixtures, "contracts");
  const entries = existsSync(contracts)
    ? readdirSync(contracts).filter((name) => /^[0-9]{14}_.+\.json$/.test(name)).length
    : 0;
  expect(daemonContract(manifest, import.meta.dir)).toBe(Math.max(...released) + entries);
});
