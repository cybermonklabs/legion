import { beforeAll, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { copyFileSync, cpSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import {
  checkVersions,
  corrections,
  type Dependency,
  dependencyTree,
  locate,
  missingCorrections,
  packages,
  patchState,
  type Tree,
} from "../scripts/parity-oracle.js";

const packageDirectory = join(import.meta.dir, "..");
const repository = join(packageDirectory, "..", "..");
const root = temporaryDirectory("parity-oracle");
const scratch = temporaryDirectories("parity-oracle-source");
let patched: Tree;
const clean: Tree = {};

beforeAll(async () => {
  patched = locate(packageDirectory);
  const git = await gitBinary(root);
  const env = { ...process.env, ...versionControlEnvironment(join(root, "home")) };
  const { patchedDependencies } = JSON.parse(
    readFileSync(join(repository, "package.json"), "utf8")
  ) as {
    patchedDependencies: Record<string, string>;
  };
  for (const { name } of packages) {
    clean[name] = join(root, name);
    cpSync(patched[name], clean[name], { recursive: true, dereference: true });
    const { version } = JSON.parse(readFileSync(join(patched[name], "package.json"), "utf8"));
    // Reversing the installed patch recovers upstream's sources offline, without changing Bun's cache.
    const result = spawnSync(
      git,
      [
        "apply",
        "--reverse",
        "--whitespace=nowarn",
        join(repository, patchedDependencies[`${name}@${version}`]),
      ],
      { cwd: clean[name], env, encoding: "utf8" }
    );
    expect(result.status, `${name}: ${result.stdout}${result.stderr}`).toBe(0);
  }
});

function replaceSource(tree: Tree, name: string, file: string, from: Tree): Tree {
  const directory = join(scratch(), name);
  cpSync(tree[name], directory, { recursive: true, dereference: true });
  copyFileSync(join(from[name], file), join(directory, file));
  return { ...tree, [name]: directory };
}

for (const { name, sources } of packages) {
  for (const file of new Set(sources.map((source) => source.file))) {
    test(`an oracle with only optimized ${name}/${file} is refused`, () => {
      patchState(clean, false);
      const partial = replaceSource(clean, name, file, patched);
      expect(() => patchState(partial, false)).toThrow(`${name}/${file} in the oracle`);
    });

    test(`a workspace missing the optimization in ${name}/${file} is refused`, () => {
      patchState(patched, true);
      const partial = replaceSource(patched, name, file, clean);
      expect(() => patchState(partial, true)).toThrow(`${name}/${file} in this workspace`);
    });
  }
}

// The workspace's micromark patch holds micromark's pull request 273 beside its optimizations, and
// the oracle must hold it too; upstream's own sources lack it, which missingCorrections names.
test("the workspace holds the correctness fix and upstream's sources lack it", () => {
  expect(missingCorrections(patched)).toEqual([]);
  expect(missingCorrections(clean)).toEqual(
    corrections.flatMap(({ name, sources }) => sources.map(({ file }) => `${name}/${file}`))
  );
});

function stageVersions(roots: Record<string, Dependency>): {
  directory: string;
  copies: Map<Dependency, string>;
} {
  const directory = scratch();
  const copies = new Map<Dependency, string>();
  const link = (from: string, name: string, target: string): void => {
    const path = join(from, "node_modules", name);
    mkdirSync(dirname(path), { recursive: true });
    symlinkSync(target, path);
  };
  const copy = (node: Dependency): string => {
    const existing = copies.get(node);
    if (existing) return existing;
    const target = join(directory, "packages", String(copies.size));
    copies.set(node, target);
    mkdirSync(target, { recursive: true });
    copyFileSync(join(node.directory, "package.json"), join(target, "package.json"));
    for (const [name, child] of Object.entries(node.dependencies)) link(target, name, copy(child));
    return target;
  };
  for (const [name, node] of Object.entries(roots)) link(directory, name, copy(node));
  return { directory, copies };
}

test("the oracle refuses the drifted autolink package before comparison", () => {
  const roots = dependencyTree(locate(packageDirectory));
  const autolink =
    roots["remark-gfm"].dependencies["mdast-util-gfm"].dependencies[
      "mdast-util-gfm-autolink-literal"
    ];
  const staged = stageVersions(roots);
  checkVersions(roots, staged.directory);
  const path = join(staged.copies.get(autolink) as string, "package.json");
  const manifest = JSON.parse(readFileSync(path, "utf8"));
  manifest.version = "2.1.2";
  writeFileSync(path, JSON.stringify(manifest));
  expect(() => checkVersions(roots, staged.directory)).toThrow(
    `mdast-util-gfm-autolink-literal: workspace ${autolink.version}, oracle 2.1.2`
  );
});

test("the oracle checks a dependency below the loaded package roots", () => {
  const roots = dependencyTree(locate(packageDirectory));
  const count = roots["mdast-util-gfm-autolink-literal"].dependencies.ccount;
  const staged = stageVersions(roots);
  checkVersions(roots, staged.directory);
  const path = join(staged.copies.get(count) as string, "package.json");
  const manifest = JSON.parse(readFileSync(path, "utf8"));
  manifest.version = "2.0.0";
  writeFileSync(path, JSON.stringify(manifest));
  expect(() => checkVersions(roots, staged.directory)).toThrow(
    `ccount: workspace ${count.version}, oracle 2.0.0`
  );
});
