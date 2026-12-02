// Converts the Kubernetes rollback guide to its canonical layout.
//
// Each migration entry above the phase entry becomes
// docs/rollbacks/<migration>.md. A rollback procedure goes after its owning migration's entry,
// or in docs/rollbacks/sections/<heading-anchor>.md when no above-phase daemon migration owns it.
// The guide retains each heading and a link to that destination.
//
// `--carry` normalizes the inline guide, the temporary docs/kubernetes/{migrations,rollback}/
// split, and the canonical layout at each side of a three-way merge before it merges them. It
// refuses different content for one canonical destination and removes the temporary split paths
// from a clean carry.
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";
import {
  GUIDE,
  guideBaseForCarry,
  type Layout,
  normalizeRollbackLayout,
  splitGuide,
  splitGuideLeavingStrays,
  strayRefusal,
} from "./kubernetes-rollback-layout.ts";

/** `path` at `rev` in the repository at `root`, or undefined where `rev` holds no such file. */
function shown(root: string, rev: string, path: string): string | undefined {
  const result = spawnSync("git", ["-C", root, "show", `${rev}:${path}`], {
    encoding: "utf8",
    maxBuffer: 1 << 28,
  });
  return result.status === 0 ? result.stdout : undefined;
}

/** `ours` and `theirs` merged over `base` (git merge-file), an absent file as undefined, and
 * whether a conflict is left in it; `labels` name the two sides in a conflict's markers. */
function merged(
  labels: readonly [string, string],
  base?: string,
  ours?: string,
  theirs?: string
): { text?: string; conflict: boolean } {
  if (ours === theirs || theirs === base) return { text: ours, conflict: false };
  if (ours === base) return { text: theirs, conflict: false };
  const directory = mkdtempSync(join(tmpdir(), "kubernetes-guide-carry-"));
  try {
    const files = ["ours", "base", "theirs"].map((side) => join(directory, side));
    for (const [i, text] of [ours, base, theirs].entries()) writeFileSync(files[i], text ?? "");
    const result = spawnSync(
      "git",
      ["merge-file", "-p", "-L", labels[0], "-L", "the merge base", "-L", labels[1], ...files],
      { encoding: "utf8", maxBuffer: 1 << 28 }
    );
    if (result.status === null || result.status < 0)
      throw new Error(`git merge-file: ${result.stderr}`);
    return { text: result.stdout, conflict: result.status > 0 };
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

/**
 * The canonical layout at `rev`: inline guide content, temporary split pages and canonical pages
 * become one set of canonical paths. Conflicting sources for one destination are refused.
 * `edited` identifies the branch side where stray migration-shaped guide lines are refused.
 */
function layoutAt(root: string, rev: string, atCommit: boolean, edited: boolean): Layout {
  const guide = shown(root, rev, GUIDE);
  if (guide === undefined) throw new Error(`${rev} holds no ${GUIDE}`);
  const listed = spawnSync(
    "git",
    ["-C", root, "ls-tree", "-r", "--name-only", rev, "--", "docs/kubernetes/", "docs/rollbacks/"],
    { encoding: "utf8" }
  );
  if (listed.status !== 0) throw new Error(`git ls-tree ${rev}: ${listed.stderr}`);
  const paths = listed.stdout.split("\n").filter(Boolean);
  const pages = new Map(paths.map((path) => [path, shown(root, rev, path)]));
  return normalizeRollbackLayout(guide, pages, rev, atCommit, edited);
}
/** Whether `rev` names a commit in the repository at `root`. */
function exists(root: string, rev: string): boolean {
  return (
    spawnSync("git", ["-C", root, "rev-parse", "-q", "--verify", `${rev}^{commit}`]).status === 0
  );
}

/** The carry over the split (see the header of this file), in the repository at `root`: over the
 * merge that is open, or else over the merge commit at HEAD. */
async function carry(root: string): Promise<boolean> {
  let sides: readonly [string, string] = ["HEAD", "MERGE_HEAD"];
  const atCommit = !exists(root, "MERGE_HEAD");
  if (atCommit) {
    if (!exists(root, "HEAD^2") || exists(root, "HEAD^3")) {
      throw new Error(
        "no merge is open and HEAD is no merge commit of two parents: --carry runs while a merge " +
          "of main is open, or at the merge commit it made"
      );
    }
    sides = ["HEAD^1", "HEAD^2"];
  }
  const found = spawnSync("git", ["-C", root, "merge-base", "--all", ...sides], {
    encoding: "utf8",
  });
  const bases = found.stdout.split("\n").filter(Boolean);
  if (found.status !== 0 || bases.length !== 1) {
    throw new Error(
      `${sides[0]} and ${sides[1]} have ${bases.length} merge bases (${bases.join(", ") || found.stderr.trim()}), ` +
        "and the carry merges over one: carry the guide by hand"
    );
  }
  if (atCommit) {
    // The carry merges the two parents again, so a merge commit's own edits, an edit amended into it
    // or a conflict resolved by hand, would be lost: where HEAD differs from git's own merge of its
    // parents in the guide or its files, it refuses, naming each file.
    const { tree } = mergeTree(root, sides);
    const differ = spawnSync(
      "git",
      [
        "-C",
        root,
        "diff",
        "--name-only",
        tree,
        "HEAD",
        "--",
        GUIDE,
        "docs/kubernetes/",
        "docs/rollbacks/",
      ],
      { encoding: "utf8" }
    );
    if (differ.status !== 0) throw new Error(`git diff ${tree} HEAD: ${differ.stderr.trim()}`);
    const own = differ.stdout.split("\n").filter(Boolean);
    if (own.length > 0) {
      throw new Error(
        `the merge commit HEAD holds edits of its own in ${own.join(", ")}: there it differs from ` +
          "git's own merge of its parents (git merge-tree --write-tree HEAD^1 HEAD^2), as an edit " +
          "amended into it or a conflict resolved by hand does, and the carry, which merges the two " +
          "parents again, would drop them. Nothing was written: move the guide's text into its files " +
          "by hand in the working tree and commit"
      );
    }
  }
  // Only the branch's side is the author's to edit: on the merge base and on the side merged in, a
  // line of a ways-back line's or a list entry's form outside the ledger and the list stays where it
  // stands, and what the merge leaves of it in the working tree is named below.
  const [base, ours, theirs] = [bases[0], ...sides].map((rev, i) =>
    layoutAt(root, rev, atCommit, i === 1)
  );
  const paths = new Set([
    GUIDE,
    ...base.files.keys(),
    ...ours.files.keys(),
    ...theirs.files.keys(),
    ...(base.removed ?? []),
    ...(ours.removed ?? []),
    ...(theirs.removed ?? []),
  ]);
  refuseLocalCarryEdits(root, paths, atCommit);
  let clean = true;
  const guideBase = guideBaseForCarry(base, ours, theirs);
  for (const path of paths) {
    const of = (layout: Layout) =>
      layout.removed?.has(path)
        ? undefined
        : path === GUIDE
          ? layout.guide
          : layout.files.get(path);
    const baseText = path === GUIDE ? guideBase : of(base);
    const oursText = of(ours);
    const theirsText = of(theirs);
    const { text, conflict } = merged(sides, baseText, oursText, theirsText);
    if (text === undefined) {
      await rm(join(root, path), { force: true });
      continue;
    }
    await mkdir(dirname(join(root, path)), { recursive: true });
    await writeFile(join(root, path), text);
    if (conflict) {
      stageConflict(root, path, [baseText, oursText, theirsText]);
      clean = false;
      const after =
        path === GUIDE
          ? "; once it is resolved, `bun test scripts/semantic-line-breaks.guides.test.ts` names any line " +
            "of a ways-back line's or a list entry's form left in it outside the ledger and the list"
          : "";
      process.stderr.write(
        `kubernetes-guide-entries.ts: ${path}: a conflict is left in it${after}\n`
      );
    } else if (path === GUIDE) {
      // The working tree is the author's to edit, so what the merge leaves there is named.
      const { strays } = splitGuideLeavingStrays(text);
      if (strays.length > 0) {
        clean = false;
        process.stderr.write(
          `kubernetes-guide-entries.ts: ${GUIDE}: the merge left lines in it that it would refuse: ` +
            `${strayRefusal(strays)}; then git add ${GUIDE}\n`
        );
      }
    }
  }
  return clean;
}

/** A normal commit must not take the old index entry while the carry leaves markers. */
function stageConflict(
  root: string,
  path: string,
  versions: readonly (string | undefined)[]
): void {
  let remove = "";
  const entries: string[] = [];
  for (const [index, text] of versions.entries()) {
    if (text === undefined) continue;
    const blob = spawnSync("git", ["-C", root, "hash-object", "-w", "--stdin"], {
      input: text,
      encoding: "utf8",
    });
    if (blob.status !== 0) throw new Error(`git hash-object ${path}: ${blob.stderr}`);
    const oid = blob.stdout.trim();
    if (remove === "") remove = `0 ${"0".repeat(oid.length)}\t${path}\0`;
    entries.push(`100644 ${oid} ${index + 1}\t${path}\0`);
  }
  const update = spawnSync("git", ["-C", root, "update-index", "-z", "--index-info"], {
    input: remove + entries.join(""),
    encoding: "utf8",
  });
  if (update.status !== 0) throw new Error(`git update-index ${path}: ${update.stderr}`);
}

/** Read Git's merge result tree, including the blobs it writes when there are conflicts. */
function mergeTree(root: string, sides: readonly [string, string]) {
  const result = spawnSync(
    "git",
    ["-C", root, "merge-tree", "--write-tree", "--no-messages", ...sides],
    { encoding: "utf8" }
  );
  const tree = result.stdout.split("\n")[0]?.trim() ?? "";
  if ((result.status !== 0 && result.status !== 1) || !/^[0-9a-f]{40,64}$/.test(tree)) {
    throw new Error(`git merge-tree --write-tree ${sides.join(" ")}: ${result.stderr.trim()}`);
  }
  return { tree, conflicted: result.status === 1 };
}

/** Compare local edits with Git's actual merge result, not either parent. */
function refuseLocalCarryEdits(root: string, paths: ReadonlySet<string>, atCommit: boolean): void {
  const pathspec = [...paths].map((path) => `:(literal)${path}`);
  const untracked = spawnSync(
    "git",
    ["-C", root, "ls-files", "--others", "-z", "--", ...pathspec],
    {
      encoding: "utf8",
    }
  );
  if (untracked.status !== 0) throw new Error(`git ls-files: ${untracked.stderr}`);
  const dirty = new Set(untracked.stdout.split("\0").filter(Boolean));
  let expected = "HEAD";
  if (!atCommit) {
    const auto = spawnSync("git", ["-C", root, "rev-parse", "--verify", "AUTO_MERGE^{tree}"], {
      encoding: "utf8",
    });
    if (auto.status === 0) {
      expected = auto.stdout.trim();
    } else {
      const { tree, conflicted } = mergeTree(root, ["HEAD", "MERGE_HEAD"]);
      if (conflicted) {
        throw new Error(
          "Git did not save its conflict tree in AUTO_MERGE; resolve the guide by hand"
        );
      }
      expected = tree;
    }
  }
  const diff = ["diff", "--no-ext-diff", "--no-renames", "--name-only", "-z"];
  for (const flags of [[], ["--cached", "--diff-filter=ACDMRT"]]) {
    const result = spawnSync("git", ["-C", root, ...diff, ...flags, expected, "--", ...pathspec], {
      encoding: "utf8",
    });
    if (result.status !== 0) throw new Error(`git diff ${expected}: ${result.stderr}`);
    for (const path of result.stdout.split("\0").filter(Boolean)) dirty.add(path);
  }
  if (dirty.size > 0) {
    throw new Error(
      `the working tree already holds local edits in ${[...dirty].join(", ")}: ` +
        "save those edits before running --carry; nothing was written"
    );
  }
}

/** The text of the file at `path`, or undefined where there is none. */
async function held(path: string): Promise<string | undefined> {
  try {
    return await readFile(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

async function main() {
  const { values } = parseArgs({
    options: { root: { type: "string" }, carry: { type: "boolean", default: false } },
    strict: true,
    allowPositionals: false,
  });
  const root = resolve(values.root ?? join(import.meta.dir, ".."));
  if (values.carry) {
    if (!(await carry(root))) process.exit(1);
    process.stdout.write(
      "Stage the carried files with `git add -- docs/kubernetes.md docs/rollbacks/` before committing.\n" +
        "If the branch tracked files under `docs/kubernetes/`, stage their deletions with `git add -u -- docs/kubernetes/`.\n"
    );
    return;
  }
  const layout = splitGuide(await readFile(join(root, GUIDE), "utf8"));
  // Every file is checked before any is written, so a refusal leaves the tree as it was.
  const clashes: string[] = [];
  for (const [path, text] of layout.files) {
    const before = await held(join(root, path));
    if (before !== undefined && before !== text) clashes.push(path);
  }
  if (clashes.length > 0) {
    throw new Error(
      `${GUIDE} holds the text of ${clashes.join(", ")}, and each of those files already holds other ` +
        "text, so nothing was written. Where a merge of main left this file's old sections in it, as a " +
        "merge that did not stop can, run --carry: at the merge commit it made, or while the merge is " +
        "open; else move the text into each file by hand"
    );
  }
  for (const [path, text] of [[GUIDE, layout.guide] as const, ...layout.files]) {
    await mkdir(dirname(join(root, path)), { recursive: true });
    await writeFile(join(root, path), text);
    process.stdout.write(`${path}\n`);
  }
}

if (import.meta.main) {
  main().catch((error) => {
    process.stderr.write(
      `kubernetes-guide-entries.ts: ${error instanceof Error ? error.message : error}\n`
    );
    process.exit(1);
  });
}
