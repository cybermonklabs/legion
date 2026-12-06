// Converts the Kubernetes rollback guide to its canonical layout.
//
// Each migration entry above the phase entry goes in docs/rollbacks/<migration>.md.
// A section's pointer and any page with its heading must agree on the destination.
// With neither, the section uses an inferred migration owner or a page under docs/rollbacks/sections/.
// Historical headings keep their pointers. A new standalone section lives only in its own page.
//
// `--carry` normalizes the inline guide, former split and canonical layout against one map
// before merging. It stages clean changes and tracked deletions and leaves conflicts unmerged.
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { lstat, mkdir, readdir, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";
import {
  assertCarryMigrationEntry,
  CANONICAL_ROLLBACK_DIRS,
  GUIDE,
  guideBaseForCarry,
  isCanonicalRollbackPage,
  isLegacyCarryPage,
  type Layout,
  normalizeRollbackLayout,
  resolveCanonicalDestinations,
  STUBBED,
  splitGuide,
  splitGuideLeavingStrays,
  strayRefusal,
} from "./kubernetes-rollback-layout.ts";

const CARRY_SCOPE = [GUIDE, "docs/kubernetes/", "docs/rollbacks/"] as const;
const CARRY_PAGE_SCOPE = CARRY_SCOPE.slice(1);

/** `path` at `rev` in the repository at `root`, or undefined where `rev` holds no such file. */
function shown(root: string, rev: string, path: string): string | undefined {
  const result = spawnSync("git", ["-C", root, "show", `${rev}:${path}`], {
    encoding: "utf8",
    maxBuffer: 1 << 28,
  });
  return result.status === 0 ? result.stdout : undefined;
}

/** `ours` and `theirs` merged over `base` (git merge-file), an absent file as undefined, and
 * whether a conflict is left in it; `labels` name the two sides in a conflict's markers. git
 * merge-file's status counts the conflicts, at most 127, and an error exits 255: that throws. */
function merged(
  labels: readonly [string, string],
  base?: string,
  ours?: string,
  theirs?: string
): { text?: string; conflict: boolean } {
  if (ours === theirs || theirs === base) {
    return ours === undefined ? { conflict: false } : { text: ours, conflict: false };
  }
  if (ours === base) {
    return theirs === undefined ? { conflict: false } : { text: theirs, conflict: false };
  }
  const directory = mkdtempSync(join(tmpdir(), "kubernetes-guide-carry-"));
  try {
    const oursFile = join(directory, "ours");
    const baseFile = join(directory, "base");
    const theirsFile = join(directory, "theirs");
    writeFileSync(oursFile, ours ?? "");
    writeFileSync(baseFile, base ?? "");
    writeFileSync(theirsFile, theirs ?? "");
    const result = spawnSync(
      "git",
      [
        "merge-file",
        "-p",
        "-L",
        labels[0],
        "-L",
        "the merge base",
        "-L",
        labels[1],
        oursFile,
        baseFile,
        theirsFile,
      ],
      { encoding: "utf8", maxBuffer: 1 << 28 }
    );
    if (result.error) {
      throw new Error(`git merge-file: ${result.error.message}`, { cause: result.error });
    }
    if (result.status === null || result.status > 127) {
      throw new Error(
        `git merge-file exited ${result.status ?? result.signal}: ${result.stderr.trim()}`
      );
    }
    return { text: result.stdout, conflict: result.status > 0 };
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

/** Read one carry side before resolving its shared canonical destinations. */
function snapshotAt(root: string, rev: string) {
  const guide = shown(root, rev, GUIDE);
  if (guide === undefined) throw new Error(`${rev} holds no ${GUIDE}`);
  const listed = spawnSync(
    "git",
    ["-C", root, "ls-tree", "-r", "-z", "--name-only", rev, "--", ...CARRY_PAGE_SCOPE],
    { encoding: "utf8" }
  );
  if (listed.status !== 0) throw new Error(`git ls-tree ${rev}: ${listed.stderr}`);
  const paths = listed.stdout.split("\0").filter(Boolean);
  return {
    guide,
    pages: new Map(paths.map((path) => [path, shown(root, rev, path)])),
    includeLegacy: true,
    source: rev,
  };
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
  const baseRevision = bases[0];
  if (found.status !== 0 || bases.length !== 1 || baseRevision === undefined) {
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
      ["-C", root, "diff", "--name-only", "-z", tree, "HEAD", "--", ...CARRY_SCOPE],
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
  const baseSnapshot = snapshotAt(root, baseRevision);
  const oursSnapshot = snapshotAt(root, sides[0]);
  const theirsSnapshot = snapshotAt(root, sides[1]);
  const destinations = resolveCanonicalDestinations([baseSnapshot, oursSnapshot, theirsSnapshot]);
  const base = normalizeRollbackLayout(
    baseSnapshot.guide,
    baseSnapshot.pages,
    baseSnapshot.source,
    atCommit,
    false,
    destinations
  );
  const ours = normalizeRollbackLayout(
    oursSnapshot.guide,
    oursSnapshot.pages,
    oursSnapshot.source,
    atCommit,
    true,
    destinations
  );
  const theirs = normalizeRollbackLayout(
    theirsSnapshot.guide,
    theirsSnapshot.pages,
    theirsSnapshot.source,
    atCommit,
    false,
    destinations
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
  for (const path of paths) {
    const legacyDeletion =
      base.removed?.has(path) === true ||
      ours.removed?.has(path) === true ||
      theirs.removed?.has(path) === true;
    assertCarryOutputPath(path, legacyDeletion);
  }
  const beforeWrites = await snapshotOutputs(root, paths);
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
    if (result.conflict || result.text !== undefined || indexedPaths.has(path)) {
      planned.push({ path, ...result, versions });
    }
  }
  for (const { path, text, conflict } of planned) {
    if (conflict || text === undefined) continue;
    assertCarryMigrationEntry(path, text);
    if (path !== GUIDE) continue;
    const { strays } = splitGuideLeavingStrays(text);
    if (strays.length > 0) {
      throw new Error(
        `${GUIDE}: the merge would leave lines that it refuses: ${strayRefusal(strays)}. Nothing was written`
      );
    }
  }
  await persistOutputs(root, planned, beforeWrites, true);
  const cleanPaths: string[] = [];
  for (const { path, conflict } of planned) {
    if (!conflict) cleanPaths.push(path);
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
    [
      "--literal-pathspecs",
      "-C",
      root,
      "add",
      "--all",
      "--pathspec-from-file=-",
      "--pathspec-file-nul",
    ],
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

interface Output {
  path: string;
  text?: string;
}

function assertNormalOutputPath(path: string): void {
  if (path === GUIDE || isCanonicalRollbackPage(path)) return;
  throw new Error(`the guide split would write outside the canonical rollback layout: ${path}`);
}

function assertCarryOutputPath(path: string, legacyDeletion: boolean): void {
  if (
    path === GUIDE ||
    isCanonicalRollbackPage(path) ||
    (legacyDeletion && isLegacyCarryPage(path))
  )
    return;
  throw new Error(`the guide carry would write outside the canonical rollback layout: ${path}`);
}

/** The text of a regular output file, or undefined where it is absent. */
async function held(root: string, path: string): Promise<string | undefined> {
  if (!(await outputDirectory(root, dirname(path), false))) return undefined;
  const location = join(root, path);
  try {
    const status = await lstat(location);
    if (!status.isFile()) throw new Error(`${path} is not a regular file`);
    return await readFile(location, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

async function outputDirectory(root: string, relative: string, create: boolean): Promise<boolean> {
  let directory = root;
  for (const part of [".", ...relative.split("/")]) {
    if (part !== ".") directory = join(directory, part);
    try {
      if (!(await lstat(directory)).isDirectory())
        throw new Error(`${directory} is not a directory`);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
      if (!create) return false;
      await mkdir(directory);
      if (!(await lstat(directory)).isDirectory())
        throw new Error(`${directory} is not a directory`);
    }
  }
  return true;
}

async function snapshotOutputs(
  root: string,
  paths: Iterable<string>
): Promise<Map<string, string | undefined>> {
  const snapshots = new Map<string, string | undefined>();
  for (const path of paths) snapshots.set(path, await held(root, path));
  return snapshots;
}

/** Compare every output path with the working copy snapshot taken before planning its writes. */
async function persistOutputs(
  root: string,
  outputs: readonly Output[],
  snapshots: ReadonlyMap<string, string | undefined>,
  carry: boolean
): Promise<void> {
  for (const { path, text } of outputs) {
    if (carry) assertCarryOutputPath(path, text === undefined);
    else assertNormalOutputPath(path);
    if (!snapshots.has(path)) throw new Error(`no content snapshot was read for ${path}`);
    if ((await held(root, path)) !== snapshots.get(path)) {
      throw new Error(`${path} changed after the guide layout was read; nothing was written`);
    }
  }
  for (const { path, text } of outputs) {
    const location = join(root, path);
    if (text === undefined) {
      if ((await held(root, path)) !== undefined) await rm(location);
      continue;
    }
    await outputDirectory(root, dirname(path), true);
    await writeFile(location, text);
  }
}

/** The canonical pages whose headings can already own restored inline guide content. */
async function canonicalRollbackPages(root: string): Promise<Map<string, string>> {
  const pages = new Map<string, string>();
  for (const directory of CANONICAL_ROLLBACK_DIRS) {
    if (!(await outputDirectory(root, directory, false))) continue;
    try {
      const entries = await readdir(join(root, directory), { withFileTypes: true });
      for (const entry of entries) {
        const path = `${directory}/${entry.name}`;
        if (!isCanonicalRollbackPage(path)) continue;
        if (!entry.isFile()) throw new Error(`${path} is not a regular file`);
        const text = await held(root, path);
        if (text === undefined) throw new Error(`${path} disappeared while the guide was read`);
        pages.set(path, text);
      }
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") continue;
      throw error;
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
  const root = await realpath(values.root ?? join(import.meta.dir, ".."));
  if (values.carry) {
    if (!(await carry(root))) process.exit(1);
    process.stdout.write(
      "Carried files and deletions are staged; commit them when the merge is ready.\n"
    );
    return;
  }
  const guide = await held(root, GUIDE);
  if (guide === undefined) throw new Error(`${GUIDE} is absent`);
  const pages = await canonicalRollbackPages(root);
  const layout = splitGuide(guide, STUBBED, pages);
  if (layout.conflicts !== undefined && layout.conflicts.size > 0) {
    throw new Error(
      `${GUIDE} holds the text of ${[...layout.conflicts].join(", ")}, and each of those files already holds other ` +
        "text, so nothing was written. Where a merge of main left this file's old sections in it, as a " +
        "merge that did not stop can, run --carry: at the merge commit it made, or while the merge is " +
        "open; else move the text into each file by hand"
    );
  }
  const outputs: Output[] = [
    { path: GUIDE, text: layout.guide },
    ...[...layout.files].map(([path, text]) => ({ path, text })),
  ];
  const snapshots = new Map<string, string | undefined>();
  snapshots.set(GUIDE, guide);
  for (const [path, text] of pages) snapshots.set(path, text);
  for (const { path } of outputs) {
    if (!snapshots.has(path)) snapshots.set(path, undefined);
  }
  await persistOutputs(root, outputs, snapshots, false);
  for (const { path } of outputs) process.stdout.write(`${path}\n`);
}

if (import.meta.main) {
  main().catch((error) => {
    process.stderr.write(
      `kubernetes-guide-entries.ts: ${error instanceof Error ? error.message : error}\n`
    );
    process.exit(1);
  });
}
