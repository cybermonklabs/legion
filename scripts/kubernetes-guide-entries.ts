// Converts the Kubernetes rollback guide to its canonical layout.
//
// Each migration entry above the phase entry becomes
// docs/rollbacks/<migration>.md. A rollback procedure goes after its owning migration's entry,
// or in docs/rollbacks/sections/<heading-anchor>.md when no above-phase daemon migration owns it.
// The guide retains each heading and a link to that destination.
//
// `--carry` normalizes the inline guide, the temporary docs/kubernetes/{migrations,rollback}/
// split, and the canonical layout at each side of a three-way merge before it merges them. It
// refuses different content for one canonical destination, stages clean output and deletions, and
// leaves conflicts unmerged.
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { mkdir, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";
import {
  GUIDE,
  guideBaseForCarry,
  type Layout,
  normalizeRollbackLayout,
  STUBBED,
  splitGuide,
  splitGuideLeavingStrays,
  strayRefusal,
} from "./kubernetes-rollback-layout.ts";

const CARRY_SCOPE = [GUIDE, "docs/kubernetes/", "docs/rollbacks/"] as const;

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
    [
      "-C",
      root,
      "ls-tree",
      "-r",
      "-z",
      "--name-only",
      rev,
      "--",
      "docs/kubernetes/",
      "docs/rollbacks/",
    ],
    { encoding: "utf8" }
  );
  if (listed.status !== 0) throw new Error(`git ls-tree ${rev}: ${listed.stderr}`);
  const paths = listed.stdout.split("\0").filter(Boolean);
  const pages = new Map(paths.map((path) => [path, shown(root, rev, path)]));
  return normalizeRollbackLayout(guide, pages, rev, atCommit, edited);
}
/** Whether `rev` names a commit in the repository at `root`. */
function exists(root: string, rev: string): boolean {
  return (
    spawnSync("git", ["-C", root, "rev-parse", "-q", "--verify", `${rev}^{commit}`]).status === 0
  );
}

/** Read the actual merge-head file so an octopus merge cannot be mistaken for a two-head merge. */
async function openMergeHeads(root: string): Promise<string[]> {
  const location = spawnSync("git", ["-C", root, "rev-parse", "--git-path", "MERGE_HEAD"], {
    encoding: "utf8",
  });
  if (location.status !== 0)
    throw new Error(`git rev-parse --git-path MERGE_HEAD: ${location.stderr}`);
  try {
    return (await readFile(resolve(root, location.stdout.trim()), "utf8"))
      .split("\n")
      .filter(Boolean);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw error;
  }
}

/** Carry one open two-head merge, or a normal two-parent merge commit, into the canonical layout. */
async function carry(root: string): Promise<boolean> {
  const mergeHeads = await openMergeHeads(root);
  if (mergeHeads.length > 1) {
    throw new Error(
      `the open merge has ${mergeHeads.length} heads in MERGE_HEAD: --carry handles one merged head`
    );
  }
  const atCommit = mergeHeads.length === 0;
  let sides: readonly [string, string] = ["HEAD", mergeHeads[0] ?? ""];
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
        "-z",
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
    const own = differ.stdout.split("\0").filter(Boolean);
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
  refuseLocalCarryEdits(root, paths, atCommit, sides);
  const indexedPaths = indexedCarryPaths(root);
  const guideBase = guideBaseForCarry(base, ours, theirs);
  const planned: Array<{
    path: string;
    text?: string;
    conflict: boolean;
    versions: readonly (string | undefined)[];
  }> = [];
  for (const path of paths) {
    const of = (layout: Layout) =>
      layout.removed?.has(path)
        ? undefined
        : path === GUIDE
          ? layout.guide
          : layout.files.get(path);
    const versions = [path === GUIDE ? guideBase : of(base), of(ours), of(theirs)] as const;
    const result = merged(sides, ...versions);
    planned.push({ path, ...result, versions });
  }
  for (const { path, text, conflict } of planned) {
    if (path !== GUIDE || conflict || text === undefined) continue;
    const { strays } = splitGuideLeavingStrays(text);
    if (strays.length > 0) {
      throw new Error(
        `${GUIDE}: the merge would leave lines that it refuses: ${strayRefusal(strays)}. Nothing was written`
      );
    }
  }
  const cleanPaths: string[] = [];
  for (const { path, text, conflict } of planned) {
    if (text === undefined) {
      await rm(join(root, path), { force: true });
    } else {
      await mkdir(dirname(join(root, path)), { recursive: true });
      await writeFile(join(root, path), text);
    }
    if (!conflict && (text !== undefined || indexedPaths.has(path))) cleanPaths.push(path);
  }
  if (cleanPaths.length > 0) stageClean(root, cleanPaths);
  for (const { path, conflict, versions } of planned) {
    if (!conflict) continue;
    stageConflict(root, path, versions);
    const after =
      path === GUIDE
        ? "; once it is resolved, `bun test scripts/semantic-line-breaks.guides.test.ts` names any line " +
          "of a ways-back line's or a list entry's form left in it outside the ledger and the list"
        : "";
    process.stderr.write(
      `kubernetes-guide-entries.ts: ${path}: a conflict is left in it${after}\n`
    );
  }
  return planned.every(({ conflict }) => !conflict);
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

/** Stage only the completed carry paths, including removals, without touching unrelated index work. */
function stageClean(root: string, paths: readonly string[]): void {
  const result = spawnSync(
    "git",
    ["-C", root, "add", "--all", "--pathspec-from-file=-", "--pathspec-file-nul"],
    { input: `${paths.join("\0")}\0`, encoding: "utf8" }
  );
  if (result.status !== 0) throw new Error(`git add carried files: ${result.stderr}`);
}

/** The carry candidates that Git can delete from the current index. */
function indexedCarryPaths(root: string): ReadonlySet<string> {
  const listed = spawnSync(
    "git",
    ["-C", root, "ls-files", "--cached", "-z", "--", ...CARRY_SCOPE],
    { encoding: "utf8" }
  );
  if (listed.status !== 0) throw new Error(`git ls-files --cached: ${listed.stderr}`);
  return new Set(listed.stdout.split("\0").filter(Boolean));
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
function refuseLocalCarryEdits(
  root: string,
  paths: ReadonlySet<string>,
  atCommit: boolean,
  sides: readonly [string, string]
): void {
  const untracked = spawnSync(
    "git",
    ["-C", root, "ls-files", "--others", "-z", "--", ...CARRY_SCOPE],
    { encoding: "utf8" }
  );
  if (untracked.status !== 0) throw new Error(`git ls-files: ${untracked.stderr}`);
  const dirty = new Set(
    untracked.stdout.split("\0").filter((path) => path !== "" && paths.has(path))
  );
  let expected = "HEAD";
  if (!atCommit) {
    const auto = spawnSync("git", ["-C", root, "rev-parse", "--verify", "AUTO_MERGE^{tree}"], {
      encoding: "utf8",
    });
    if (auto.status === 0) {
      expected = auto.stdout.trim();
    } else {
      const { tree, conflicted } = mergeTree(root, sides);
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
    const result = spawnSync(
      "git",
      ["-C", root, ...diff, ...flags, expected, "--", ...CARRY_SCOPE],
      { encoding: "utf8" }
    );
    if (result.status !== 0) throw new Error(`git diff ${expected}: ${result.stderr}`);
    for (const path of result.stdout.split("\0")) {
      if (path !== "" && paths.has(path)) dirty.add(path);
    }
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

/** The canonical pages whose headings can already own restored inline guide content. */
async function canonicalRollbackPages(root: string): Promise<Map<string, string>> {
  const pages = new Map<string, string>();
  for (const directory of ["docs/rollbacks", "docs/rollbacks/sections"]) {
    let names: string[];
    try {
      names = await readdir(join(root, directory));
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") continue;
      throw error;
    }
    for (const name of names) {
      if (!name.endsWith(".md")) continue;
      const path = `${directory}/${name}`;
      pages.set(path, await readFile(join(root, path), "utf8"));
    }
  }
  return pages;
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
      "Carried files and deletions are staged; commit them when the merge is ready.\n"
    );
    return;
  }
  const layout = splitGuide(
    await readFile(join(root, GUIDE), "utf8"),
    STUBBED,
    await canonicalRollbackPages(root)
  );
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
