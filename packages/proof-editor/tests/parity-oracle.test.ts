import { beforeAll, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { copyFileSync, cpSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { pathToFileURL } from "node:url";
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
  const roots = dependencyTree(patched);
  for (const name of ["unist-util-visit-parents", "mdast-util-find-and-replace"]) {
    for (const [dependency, node] of Object.entries(roots[name].dependencies)) {
      const target = join(clean[name], "node_modules", dependency);
      mkdirSync(dirname(target), { recursive: true });
      symlinkSync(clean[dependency] ?? node.directory, target);
    }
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

interface OracleNode {
  type: string;
  value?: string;
  children?: OracleNode[];
}

type VisitParents = (tree: OracleNode, test: unknown, visitor?: unknown, reverse?: boolean) => void;
type FindAndReplace = (tree: OracleNode, pairs: unknown, options?: unknown) => void;

function walkOutcome(
  visit: VisitParents,
  action: unknown,
  mutation: string,
  reverse: boolean,
  filtered: boolean
): unknown {
  const tree: OracleNode = {
    type: "root",
    children: [
      { type: "a", children: [{ type: "a1" }, { type: "a2" }] },
      { type: "b", children: [{ type: "b1" }] },
      { type: "c" },
    ],
  };
  const retained: { at: string; parents: OracleNode[]; group: number }[] = [];
  const groups = new Map<OracleNode[], number>();
  const checks: unknown[] = [];
  let changed = false;
  let error: unknown;
  const visitor = (node: OracleNode, parents: OracleNode[]): unknown => {
    if (!groups.has(parents)) groups.set(parents, groups.size);
    retained.push({ at: node.type, parents, group: groups.get(parents) as number });
    // A mutation can revisit a node; bound a divergent comparison rather than hang the worker.
    if (retained.length > 40) throw new RangeError("revisited nodes");
    if (node.type !== "a" || changed) return;
    changed = true;
    const siblings = parents[parents.length - 1].children as OracleNode[];
    switch (mutation) {
      case "remove-current":
        siblings.splice(siblings.indexOf(node), 1);
        break;
      case "remove-next":
        siblings.splice(siblings.indexOf(node) + 1, 1);
        break;
      case "insert-before":
        siblings.splice(siblings.indexOf(node), 0, { type: "before" });
        break;
      case "insert-after":
        siblings.splice(siblings.indexOf(node) + 1, 0, { type: "after" });
        break;
      case "replace-current":
        siblings[siblings.indexOf(node)] = { type: "replacement" };
        break;
      case "replace-children":
        node.children = [{ type: "new-child" }];
        break;
      case "remove-children":
        delete node.children;
        break;
      case "reverse-siblings":
        siblings.reverse();
        break;
    }
    return action;
  };
  try {
    if (filtered) {
      visit(
        tree,
        (node: OracleNode, index: number | undefined, parent: OracleNode | undefined) => {
          checks.push([node.type, index, parent?.type]);
          return node.type !== "a2";
        },
        visitor,
        reverse
      );
    } else {
      visit(tree, visitor, reverse);
    }
  } catch (caught) {
    error = { name: (caught as Error).name, message: (caught as Error).message };
  }
  return {
    tree,
    checks,
    retained: retained.map(({ at, parents, group }) => ({
      at,
      parents: parents.map((parent) => parent.type),
      group,
    })),
    error,
  };
}

test("visit-parents keeps upstream traversal, ancestor identities and mutation control", async () => {
  // The clean module is generated by reversing the installed patch in beforeAll.
  const [current, upstream] = await Promise.all(
    [patched, clean].map(
      async (tree) =>
        (await import(pathToFileURL(join(tree["unist-util-visit-parents"], "index.js")).href))
          .visitParents as VisitParents
    )
  );
  for (const reverse of [false, true]) {
    for (const filtered of [false, true]) {
      for (const action of [
        undefined,
        null,
        true,
        false,
        "skip",
        2,
        [],
        [true, 2],
        [false, 2],
        ["skip", 2],
        [undefined, 2],
      ]) {
        for (const mutation of [
          "none",
          "remove-current",
          "remove-next",
          "insert-before",
          "insert-after",
          "replace-current",
          "replace-children",
          "remove-children",
          "reverse-siblings",
        ]) {
          expect(walkOutcome(current, action, mutation, reverse, filtered)).toEqual(
            walkOutcome(upstream, action, mutation, reverse, filtered)
          );
        }
      }
    }
  }
});

function replacementOutcome(
  find: FindAndReplace,
  replacement: string,
  mutation: string,
  duplicate: boolean
): unknown {
  const text: OracleNode = { type: "text", value: "a a" };
  const tree: OracleNode = {
    type: "root",
    children: [{ type: "paragraph", children: duplicate ? [text, text] : [text] }],
  };
  const calls: unknown[] = [];
  let changed = false;
  let error: unknown;
  try {
    find(
      tree,
      [
        [
          /a/g,
          (_value: string, info: { index: number; input: string; stack: OracleNode[] }) => {
            calls.push([info.index, info.input, info.stack.map((node) => node.type)]);
            // A retained duplicate can revisit a match forever in upstream's traversal.
            if (calls.length > 40) throw new RangeError("revisited matches");
            const parent = info.stack[info.stack.length - 2];
            const node = info.stack[info.stack.length - 1];
            const siblings = parent.children as OracleNode[];
            if (!changed) {
              changed = true;
              switch (mutation) {
                case "remove-current":
                  siblings.splice(siblings.indexOf(node), 1);
                  break;
                case "prepend":
                  siblings.unshift({ type: "text", value: "z" });
                  break;
                case "append":
                  siblings.push({ type: "text", value: "z" });
                  break;
                case "replace-list":
                  parent.children = [{ type: "text", value: "z" }];
                  break;
                case "duplicate":
                  siblings.push(node);
                  break;
              }
            }
            switch (replacement) {
              case "null":
                return null;
              case "false":
                return false;
              case "empty":
                return "";
              case "string":
                return "x";
              case "node":
                return { type: "text", value: "x" };
              case "array":
                return [
                  { type: "text", value: "x" },
                  { type: "text", value: "y" },
                ];
              case "empty-array":
                return [];
              case "same-node":
                return node;
              default:
                return undefined;
            }
          },
        ],
      ],
      {
        ignore: (node: OracleNode, index: number | undefined, parent: OracleNode | undefined) => {
          calls.push(["ignore", node.type, index, parent?.type]);
          return false;
        },
      }
    );
  } catch (caught) {
    error = { name: (caught as Error).name, message: (caught as Error).message };
  }
  return { tree, calls, error };
}

test("singleton sibling lookups keep upstream replacements and array mutations", async () => {
  // The clean module is generated by reversing the installed patch in beforeAll.
  const [current, upstream] = await Promise.all(
    [patched, clean].map(
      async (tree) =>
        (await import(pathToFileURL(join(tree["mdast-util-find-and-replace"], "index.js")).href))
          .findAndReplace as FindAndReplace
    )
  );
  for (const duplicate of [false, true]) {
    for (const replacement of [
      "undefined",
      "null",
      "false",
      "empty",
      "string",
      "node",
      "array",
      "empty-array",
      "same-node",
    ]) {
      for (const mutation of [
        "none",
        "remove-current",
        "prepend",
        "append",
        "replace-list",
        "duplicate",
      ]) {
        expect(replacementOutcome(current, replacement, mutation, duplicate)).toEqual(
          replacementOutcome(upstream, replacement, mutation, duplicate)
        );
      }
    }
  }
});
