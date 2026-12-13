import { beforeAll, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { copyFileSync, cpSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { locate, packages, patchState, type Tree } from "../scripts/parity-oracle.js";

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
