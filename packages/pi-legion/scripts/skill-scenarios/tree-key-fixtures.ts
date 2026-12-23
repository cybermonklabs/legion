// label-features.test.ts plants these failures to check that a failed tree key leaves no feature
// record. The label tests use hostToolsBin to give children real programs under a temporary HOME.
import { beforeAll } from "bun:test";
import { symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import {
  type TemporaryDirectoryMaker,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";

/** git itself, read when this module loads, before any directory of a row's own goes first on a
 * child's PATH (docs/testing/bun-tests.md), or null on a host without git: failingStep's git runs
 * it for every call it does not fail. */
export const realGit = hostTool("git");

/** A directory of a link to each of `tools` this host has, by its name, for a test to put first
 * on each child's PATH; each tool is read with hostTool at the test file's module scope, before any
 * directory of a row's own goes first on a child's PATH (docs/testing/bun-tests.md). Call it where
 * temporaryDirectory is called, at a test file's module scope or in a `describe` body: it reserves
 * the directory there under `prefix`, and registers the `beforeAll` that makes the links below the
 * one that makes the directory. */
export function hostToolsBin(
  prefix: string,
  tools: Readonly<Record<string, string | null>>
): string {
  const bin = temporaryDirectory(prefix);
  beforeAll(() => {
    for (const [name, tool] of Object.entries(tools))
      if (tool !== null) symlinkSync(tool, path.join(bin, name));
  }, 300_000);
  return bin;
}

/** Each step of tree_key that can fail: four git subcommands and the hash. */
export const KEY_STEPS = ["rev-parse", "status", "diff", "ls-files", "sha256sum"] as const;
export type KeyStep = (typeof KEY_STEPS)[number];

/** A directory, made by `directory`, the test's own temporary-directory maker, to put first on
 * PATH, in which `step` of tree_key fails, naming itself on stderr: the git subcommand `step`,
 * every other git call run by the real git, or sha256sum. */
export function failingStep(directory: TemporaryDirectoryMaker, step: KeyStep): string {
  const dir = directory(`fails-${step}`);
  if (step === "sha256sum") {
    writeFileSync(
      path.join(dir, step),
      `#!/bin/sh\necho '${step}: planted failure' >&2\nexit 1\n`,
      {
        mode: 0o755,
      }
    );
    return dir;
  }
  if (realGit === null) throw new Error("a failing step of tree_key needs git on this host's PATH");
  writeFileSync(
    path.join(dir, "git"),
    `#!/bin/sh\nfor word in "$@"; do\n  if [ "$word" = ${step} ]; then echo 'git ${step}: planted failure' >&2; exit 1; fi\ndone\nexec '${realGit}' "$@"\n`,
    { mode: 0o755 }
  );
  return dir;
}
