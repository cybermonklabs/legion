// The stand-ins in which one step of label-texts.sh's tree_key fails, which label-texts.test.ts
// runs under label-texts.sh's build and verbs and label-features.test.ts under label-features.ts
// labelTree, which keys a tree with label-texts.sh's `key` verb: a step tree_key gains is an entry
// of KEY_STEPS, which both suites then run.
import { writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories";

/** git itself, read when this module loads, before any directory of a row's own goes first on a
 * child's PATH (docs/testing/bun-tests.md), or null on a host without git: failingStep's git runs
 * it for every call it does not fail. */
export const realGit = hostTool("git");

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
