/**
 * Holds each file of `src/` copied from another project to its pinned source and to the record of
 * its local edits (docs/copied-files.md).
 *
 * `copies/manifest.json` names each copy, its source package and revision, the byte-exact
 * snapshot of each source file under `copies/sources/` with that snapshot's sha256, and its
 * record under `copies/diffs/`: three header lines naming the copy, its source and its revision,
 * then the unified diff from the formatted source to the formatted copy. Both sides are formatted
 * by the repository's pinned Biome with the root `biome.json`, each as the copy's own path, so a
 * format change is never a difference and a comment edit always is.
 *
 *   bun scripts/check-copies.ts           # check every copy against its record
 *   bun scripts/check-copies.ts --update  # rewrite the diff of each record that differs
 *   bun scripts/check-copies.ts --init    # write each snapshot's sha256 into the manifest
 *
 * It reads nothing but the manifest, the snapshots, the records, the copies, and the root
 * `biome.json` with the `.gitignore` its `vcs` block names, and runs nothing but the repository's
 * own Biome and `git diff --no-index`, so it fetches nothing, and a patch of an installed package
 * changes no source.
 */
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";

export interface CopySource {
  /** The file's path in its source package. */
  upstreamPath: string;
  /** The snapshot's path under `copies/`. */
  snapshotPath: string;
  sha256: string;
}

export interface CopyEntry {
  /** The copy's path in this package. */
  copy: string;
  sourcePackage: string;
  revision: string;
  sources: CopySource[];
  /** Put before each source, `<upstreamPath>` replaced by its path, when a copy joins several. */
  joinHeader?: string;
  /** The record's path under `copies/`. */
  diff: string;
}

interface Manifest {
  version: number;
  copies: CopyEntry[];
}

const packageDir = join(import.meta.dir, "..");
const repoRoot = join(packageDir, "..", "..");
const copiesDir = join(packageDir, "copies");
const manifestPath = join(copiesDir, "manifest.json");
const biome = join(repoRoot, "node_modules", ".bin", "biome");
const FLAGS = ["--update", "--init"];

/** The three lines that lead a copy's record. */
export function recordHeader(entry: CopyEntry): string {
  const paths = entry.sources.map((source) => source.upstreamPath).join(", ");
  return [
    `# copy: ${entry.copy}`,
    `# source: ${entry.sourcePackage}:${paths}`,
    `# revision: ${entry.revision}`,
    "",
  ].join("\n");
}

/**
 * A copy's record from what `git diff --no-index` printed: the header lines, then the diff with
 * its `diff --git` and `index` lines dropped, which name the scratch files and their blob hashes,
 * its path lines naming the copy, and every hunk as git printed it.
 */
export function recordOf(entry: CopyEntry, rawDiff: string): string {
  const header = recordHeader(entry);
  if (rawDiff === "") return header;
  const hunks = rawDiff.indexOf("\n@@ ");
  if (hunks === -1) throw new Error(`git diff printed no hunk:\n${rawDiff}`);
  return `${header}--- a/${entry.copy}\n+++ b/${entry.copy}\n${rawDiff.slice(hunks + 1)}`;
}

/** The source as the copy was taken from it: the snapshots, joined as the entry says. */
function sourceText(entry: CopyEntry): string {
  return entry.sources
    .map((source) => {
      const header = entry.joinHeader?.replaceAll("<upstreamPath>", source.upstreamPath) ?? "";
      return header + readFileSync(join(copiesDir, source.snapshotPath), "utf8");
    })
    .join("");
}

function format(entry: CopyEntry, side: string, text: string): string {
  const result = spawnSync(
    biome,
    ["format", `--stdin-file-path=${relative(repoRoot, join(packageDir, entry.copy))}`],
    { cwd: repoRoot, input: text, encoding: "utf8" }
  );
  if (result.status !== 0) {
    throw new Error(
      `Biome could not format ${side} (exit ${result.status}):\n${result.error ?? ""}${result.stdout}${result.stderr}`
    );
  }
  return result.stdout;
}

function diff(entry: CopyEntry, scratch: string): string {
  writeFileSync(join(scratch, "source"), format(entry, "its source", sourceText(entry)));
  const copy = readFileSync(join(packageDir, entry.copy), "utf8");
  writeFileSync(join(scratch, "copy"), format(entry, "the copy", copy));
  // No configuration of the machine's or of a repository around the scratch directory may change
  // the diff's shape (diff.algorithm, diff.suppressBlankEmpty, diff.noprefix and the like).
  const result = spawnSync(
    "git",
    ["diff", "--no-index", "--no-color", "--no-ext-diff", "-U3", "source", "copy"],
    {
      cwd: scratch,
      encoding: "utf8",
      env: {
        ...process.env,
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_CEILING_DIRECTORIES: dirname(scratch),
      },
    }
  );
  if (result.status !== 0 && result.status !== 1) {
    throw new Error(
      `git diff failed (exit ${result.status}):\n${result.error ?? ""}${result.stderr}`
    );
  }
  return recordOf(entry, result.stdout);
}

/** Where a record and the diff of the copy part, by the record's line number. */
function divergence(recorded: string, computed: string): string {
  const want = recorded.split("\n");
  const got = computed.split("\n");
  let line = 0;
  while (line < want.length && line < got.length && want[line] === got[line]) line += 1;
  const show = (lines: string[]) =>
    line < lines.length ? JSON.stringify(lines[line]) : "nothing (the end)";
  return `line ${line + 1} of the record holds ${show(want)}, where the diff of the copy holds ${show(got)}`;
}

/** Checks one copy, or rewrites its record's diff; answers whether it rewrote it. */
function checkCopy(entry: CopyEntry, update: boolean, scratch: string): boolean {
  if (entry.sources.length === 0) throw new Error("the manifest names no source of it");
  if (!existsSync(join(packageDir, entry.copy))) throw new Error("the copy does not exist");
  for (const { snapshotPath, sha256 } of entry.sources) {
    const snapshot = join(copiesDir, snapshotPath);
    if (!existsSync(snapshot)) {
      throw new Error(`its source snapshot copies/${snapshotPath} does not exist`);
    }
    const digest = createHash("sha256").update(readFileSync(snapshot)).digest("hex");
    if (digest !== sha256) {
      throw new Error(
        `its source snapshot copies/${snapshotPath} has sha256 ${digest}, and the manifest pins ${sha256}`
      );
    }
  }

  const recordPath = join(copiesDir, entry.diff);
  const recorded = existsSync(recordPath) ? readFileSync(recordPath, "utf8") : undefined;
  if (recorded === undefined && !update) {
    throw new Error(`its record copies/${entry.diff} does not exist`);
  }
  if (recorded !== undefined) {
    const got = recorded.split("\n");
    for (const [index, line] of recordHeader(entry).split("\n").slice(0, 3).entries()) {
      if (got[index] !== line) {
        throw new Error(
          `line ${index + 1} of its record copies/${entry.diff} reads ${JSON.stringify(got[index] ?? "")}, and the manifest gives ${JSON.stringify(line)}`
        );
      }
    }
  }

  const computed = diff(entry, scratch);
  if (computed === recorded) return false;
  if (update) {
    mkdirSync(dirname(recordPath), { recursive: true });
    writeFileSync(recordPath, computed);
    return true;
  }
  throw new Error(
    `the copy differs from its source otherwise than copies/${entry.diff} records: ${divergence(recorded ?? "", computed)}. Rewrite the record with \`bun run check:copies --update\` once each change is a kind docs/copied-files.md allows.`
  );
}

/** Writes each snapshot's sha256 into the manifest; answers the run's exit status. */
function init(manifest: Manifest): number {
  let missing = 0;
  for (const entry of manifest.copies) {
    for (const source of entry.sources) {
      const snapshot = join(copiesDir, source.snapshotPath);
      if (existsSync(snapshot)) {
        source.sha256 = createHash("sha256").update(readFileSync(snapshot)).digest("hex");
      } else {
        console.error(
          `${entry.copy}: its source snapshot copies/${source.snapshotPath} does not exist`
        );
        missing += 1;
      }
    }
  }
  if (missing > 0) return 1;
  writeFileSync(manifestPath, `${JSON.stringify(manifest, null, 2)}\n`);
  console.log(`Wrote the sha256 of the source snapshots of ${manifest.copies.length} copies.`);
  return 0;
}

function main(args: string[]): number {
  const unknown = args.filter((arg) => !FLAGS.includes(arg));
  if (unknown.length > 0) {
    console.error(
      `check-copies: no such flag: ${unknown.join(" ")} (it takes ${FLAGS.join(" and ")})`
    );
    return 2;
  }
  const update = args.includes("--update");

  const manifest: Manifest | undefined = existsSync(manifestPath)
    ? JSON.parse(readFileSync(manifestPath, "utf8"))
    : undefined;
  const entries = manifest?.copies ?? [];
  if (manifest === undefined || entries.length === 0) {
    console.error("UNKNOWN: checked 0 copies: copies/manifest.json names none");
    return 1;
  }
  const names = entries.map((entry) => entry.copy);
  const twice = names.filter((name, index) => names.indexOf(name) !== index);
  if (twice.length > 0) {
    console.error(`copies/manifest.json names these copies more than once: ${twice.join(", ")}`);
    return 1;
  }
  if (args.includes("--init")) {
    const status = init(manifest);
    if (status !== 0 || !update) return status;
  }

  const scratch = mkdtempSync(join(tmpdir(), "check-copies-"));
  let failed = 0;
  let rewritten = 0;
  try {
    for (const entry of entries) {
      try {
        const wrote = checkCopy(entry, update, scratch);
        if (wrote) rewritten += 1;
        const paths = entry.sources.map((source) => source.upstreamPath).join(", ");
        console.log(
          `${entry.copy} <- ${entry.sourcePackage}@${entry.revision} (${paths}) [diff: copies/${entry.diff}]${wrote ? " (record rewritten)" : ""}`
        );
      } catch (error) {
        // Whatever stops a copy's check fails that copy, by name, and the others are still checked.
        console.error(`${entry.copy}: ${error instanceof Error ? error.message : error}`);
        failed += 1;
      }
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
  const checked = `Checked ${entries.length} ${entries.length === 1 ? "copy" : "copies"}`;
  if (failed > 0) {
    console.error(`${checked}: ${failed} failed.`);
    return 1;
  }
  const note = update ? ` (${rewritten} record${rewritten === 1 ? "" : "s"} rewritten)` : "";
  console.log(`${checked}: all matched${note}.`);
  return 0;
}

if (import.meta.main) process.exit(main(process.argv.slice(2)));
