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
  type Dependency,
  dependencyTree,
  locate,
  oracleManifest,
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
    expect(result.status, `${result.stdout}${result.stderr}`).toBe(0);
  }
});

function replaceSource(tree: Tree, name: string, file: string, from: Tree): Tree {
  const directory = join(scratch(), name);
  cpSync(tree[name], directory, { recursive: true, dereference: true });
  copyFileSync(join(from[name], file), join(directory, file));
  return { ...tree, [name]: directory };
}

test("a fully optimized workspace and a clean upstream reference pass validation", () => {
  expect(() => {
    patchState(patched, true);
    patchState(clean, false);
  }).not.toThrow();
});

for (const { name, sources } of packages) {
  for (const { file } of sources) {
    test(`an oracle with only the optimization in ${name}/${file} is refused`, () => {
      const partial = replaceSource(clean, name, file, patched);
      expect(() => patchState(partial, false)).toThrow(`${name}/${file} in the oracle`);
    });

    test(`a workspace missing the optimization in ${name}/${file} is refused`, () => {
      const partial = replaceSource(patched, name, file, clean);
      expect(() => patchState(partial, true)).toThrow(`${name}/${file} in this workspace`);
    });
  }
}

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

test("the oracle pins the installed versions throughout the parser dependency graph", () => {
  const roots = dependencyTree(packageDirectory);
  const manifest = JSON.parse(oracleManifest(roots));
  const staged = stageVersions(roots);
  expect(() => checkVersions(roots, staged.directory)).not.toThrow();
  const remarkGfm = roots["remark-gfm"];
  const mdastGfm = remarkGfm.dependencies["mdast-util-gfm"];
  const autolink = mdastGfm.dependencies["mdast-util-gfm-autolink-literal"];
  const replace = autolink.dependencies["mdast-util-find-and-replace"];
  for (const [parent, child] of [
    [mdastGfm, autolink],
    [autolink, replace],
  ]) {
    const version = JSON.parse(readFileSync(join(child.directory, "package.json"), "utf8")).version;
    expect(manifest.overrides[`${parent.name}@${parent.version}>${child.name}`]).toBe(version);
  }
});

test("the oracle refuses a drifted transitive package before comparison", () => {
  const roots = dependencyTree(packageDirectory);
  const autolink =
    roots["remark-gfm"].dependencies["mdast-util-gfm"].dependencies[
      "mdast-util-gfm-autolink-literal"
    ];
  const staged = stageVersions(roots);
  const path = join(staged.copies.get(autolink) as string, "package.json");
  const manifest = JSON.parse(readFileSync(path, "utf8"));
  manifest.version = "2.1.2";
  writeFileSync(path, JSON.stringify(manifest));
  expect(() => checkVersions(roots, staged.directory)).toThrow(
    `mdast-util-gfm-autolink-literal: workspace ${autolink.version}, oracle 2.1.2`
  );
});
