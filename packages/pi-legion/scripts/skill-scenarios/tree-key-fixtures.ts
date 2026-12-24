import { chmodSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories";

export const realGit = hostTool("git");

export const KEY_STEPS = ["rev-parse", "status", "diff", "ls-files", "sha256sum"] as const;
export type KeyStep = (typeof KEY_STEPS)[number];

type Environment = Record<string, string | undefined>;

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

// A tree with uncommitted changes, so its key carries a digest of them, and the two
// directories a campaign Job's root takes from a label tree.
export function plantKeyTree(tree: string, env: Environment): string {
  const git = (...argv: string[]) => {
    const ran = Bun.spawnSync(["git", ...argv], { cwd: tree, env, stdout: "pipe", stderr: "pipe" });
    if (ran.exitCode !== 0) throw new Error(`git ${argv.join(" ")}: ${ran.stderr.toString()}`);
  };
  for (const dir of ["rubrics", "controls"]) {
    mkdirSync(path.join(tree, dir), { recursive: true });
    writeFileSync(path.join(tree, dir, "kept.md"), `the ${dir} a run must not read\n`);
  }
  writeFileSync(path.join(tree, "README.md"), "the label\n");
  git("init", "-q", "-b", "main");
  git("add", "-A");
  git("-c", "user.name=Key Test", "-c", "user.email=key@example.invalid", "commit", "-qm", "tree");
  writeFileSync(path.join(tree, "README.md"), "the label, changed\n");
  writeFileSync(path.join(tree, "untracked.txt"), "a file git does not track\n");
  return tree;
}

// Takes the tree's directories as root does: controls/ removed, and rubrics/ made unreadable
// when asked; the returned function gives rubrics/ back so the tree can be removed.
export function takeDirectories(tree: string, unreadable: boolean): () => void {
  rmSync(path.join(tree, "controls"), { recursive: true });
  const rubrics = path.join(tree, "rubrics");
  if (unreadable) chmodSync(rubrics, 0o000);
  return () => chmodSync(rubrics, 0o755);
}

export function treeKey(
  tree: string,
  env: Environment
): { code: number; key: string; stderr: string } {
  const ran = Bun.spawnSync(["bash", path.join(import.meta.dir, "label-texts.sh"), "key", tree], {
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  return { code: ran.exitCode, key: ran.stdout.toString().trim(), stderr: ran.stderr.toString() };
}
