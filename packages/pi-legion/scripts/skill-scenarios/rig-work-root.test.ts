import { expect, test } from "bun:test";
import { mkdirSync, realpathSync, symlinkSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rigWorkRoot } from "./rig-work-root";

const scratch = temporaryDirectory("rig-work-root", {
  root: rigWorkRoot(import.meta.file),
  real: true,
});

function root(...parts: string[]): string {
  const directory = path.join(scratch, ...parts, "root");
  mkdirSync(directory, { recursive: true });
  return directory;
}

test("a root with no .omp in it or above it is the root of the rig work, named by its real path", () => {
  const clean = root("clean");
  const alias = path.join(scratch, "alias");
  symlinkSync(clean, alias);
  expect([rigWorkRoot(import.meta.file, [clean]), rigWorkRoot(import.meta.file, [alias])]).toEqual([
    clean,
    clean,
  ]);
});

test("a .omp two levels above a root, a directory or a dangling link, passes the rig work to the next root", () => {
  const clean = root("clean");
  const planted = root("planted", "between");
  mkdirSync(path.join(scratch, "planted", ".omp"));
  const linked = root("linked", "between");
  symlinkSync(path.join(scratch, "absent"), path.join(scratch, "linked", ".omp"));
  expect([
    rigWorkRoot(import.meta.file, [planted, clean]),
    rigWorkRoot(import.meta.file, [linked, clean]),
  ]).toEqual([clean, clean]);
  expect(() => rigWorkRoot(import.meta.file, [planted, linked])).toThrow(
    `no root for the rig work, as ${planted} is under ${path.join(scratch, "planted", ".omp")}, ${linked} is under ${path.join(scratch, "linked", ".omp")}`
  );
});

test("a root in the checkout passes the rig work to the next root, naming the checkout", () => {
  const clean = root("clean");
  expect(rigWorkRoot(import.meta.file, [import.meta.dir, clean])).toBe(clean);
  expect(() => rigWorkRoot(import.meta.file, [import.meta.dir])).toThrow(
    `no root for the rig work, as ${realpathSync(import.meta.dir)} is in the checkout `
  );
});
