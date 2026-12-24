import { writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories";

export const realGit = hostTool("git");

export const KEY_STEPS = ["rev-parse", "status", "diff", "ls-files", "sha256sum"] as const;
export type KeyStep = (typeof KEY_STEPS)[number];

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
