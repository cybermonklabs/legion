import { beforeAll } from "bun:test";
import { symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import {
  type TemporaryDirectoryMaker,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";

export const realGit = hostTool("git");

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
