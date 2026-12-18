import { afterEach, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, realpathSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { bundledDependencyRoots } from "./bundled-dependencies";

const scratch: string[] = [];
afterEach(() => {
  for (const directory of scratch.splice(0)) rmSync(directory, { recursive: true, force: true });
});

function root(): string {
  const directory = realpathSync(mkdtempSync(join(tmpdir(), "bundled-dependencies-")));
  scratch.push(directory);
  return directory;
}

function writePackage(directory: string, manifest: object): void {
  mkdirSync(directory, { recursive: true });
  writeFileSync(join(directory, "package.json"), JSON.stringify(manifest));
}

test("a package that bundles nothing ships no dependency", () => {
  const plugin = join(root(), "plugin");
  writePackage(plugin, { name: "plugin", version: "1.0.0" });
  expect(bundledDependencyRoots(plugin)).toEqual([]);
});

test("each bundled package and every package it depends on, in a flat install", () => {
  const plugin = join(root(), "plugin");
  writePackage(plugin, { name: "plugin", version: "1.0.0", bundledDependencies: ["a"] });
  writePackage(join(plugin, "node_modules", "a"), {
    name: "a",
    version: "1.0.0",
    dependencies: { b: "^1" },
  });
  writePackage(join(plugin, "node_modules", "b"), {
    name: "b",
    version: "1.0.0",
    dependencies: { c: "^1" },
  });
  writePackage(join(plugin, "node_modules", "c"), { name: "c", version: "1.0.0" });
  // An installed package the plugin does not bundle, nor any bundled one need, ships nothing.
  writePackage(join(plugin, "node_modules", "unbundled"), { name: "unbundled", version: "1.0.0" });
  expect(bundledDependencyRoots(plugin)).toEqual(
    ["a", "b", "c"].map((name) => join(plugin, "node_modules", name))
  );
});

test("an isolated install's links are followed to each package's own directory", () => {
  const base = root();
  const store = join(base, "node_modules", ".bun");
  const plugin = join(base, "packages", "plugin");
  writePackage(plugin, { name: "plugin", version: "1.0.0", bundledDependencies: ["a"] });
  writePackage(join(store, "a@1", "node_modules", "a"), {
    name: "a",
    version: "1",
    dependencies: { b: "1" },
  });
  writePackage(join(store, "b@1", "node_modules", "b"), { name: "b", version: "1" });
  symlinkSync(join(store, "b@1", "node_modules", "b"), join(store, "a@1", "node_modules", "b"));
  mkdirSync(join(plugin, "node_modules"));
  symlinkSync(join(store, "a@1", "node_modules", "a"), join(plugin, "node_modules", "a"));
  expect(bundledDependencyRoots(plugin)).toEqual([
    join(store, "a@1", "node_modules", "a"),
    join(store, "b@1", "node_modules", "b"),
  ]);
});

test("a bundled package that is not installed is refused, naming it", () => {
  const plugin = join(root(), "plugin");
  writePackage(plugin, { name: "plugin", version: "1.0.0", bundledDependencies: ["missing"] });
  expect(() => bundledDependencyRoots(plugin)).toThrow("no package missing is installed above");
});
