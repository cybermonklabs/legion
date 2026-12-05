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
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { availableParallelism, tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";

interface CopySource {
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

export interface Manifest {
  version: number;
  copies: CopyEntry[];
}

const packageDir = join(import.meta.dir, "..");
const repoRoot = join(packageDir, "..", "..");
const copiesDir = join(packageDir, "copies");
const manifestPath = join(copiesDir, "manifest.json");
const biome = join(repoRoot, "node_modules", ".bin", "biome");
const FLAGS = ["--update", "--init"];

export function sha256Of(content: string | Uint8Array): string {
  return createHash("sha256").update(content).digest("hex");
}

function readOptional(path: string): Buffer | undefined {
  try {
    return readFileSync(path);
  } catch (error) {
    if (error instanceof Error && (error as NodeJS.ErrnoException).code === "ENOENT") {
      return undefined;
    }
    throw error;
  }
}

function upstreamPaths(entry: CopyEntry): string {
  return entry.sources.map((source) => source.upstreamPath).join(", ");
}

/** The three lines that lead a copy's record. */
function recordHeader(entry: CopyEntry): string {
  return [
    `# copy: ${entry.copy}`,
    `# source: ${entry.sourcePackage}:${upstreamPaths(entry)}`,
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

async function runCommand(
  cmd: string[],
  options: { cwd: string; input?: string; env?: Record<string, string | undefined> }
): Promise<{ status: number; stdout: string; stderr: string }> {
  const proc = Bun.spawn(cmd, {
    cwd: options.cwd,
    env: options.env,
    stdin: options.input !== undefined ? Buffer.from(options.input, "utf8") : "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, status] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
    proc.exited,
  ]);
  return { status, stdout, stderr };
}

async function format(entry: CopyEntry, side: string, text: string): Promise<string> {
  const result = await runCommand(
    [biome, "format", `--stdin-file-path=${relative(repoRoot, join(packageDir, entry.copy))}`],
    { cwd: repoRoot, input: text }
  );
  if (result.status !== 0) {
    throw new Error(
      `Biome could not format ${side} (exit ${result.status}):\n${result.stdout}${result.stderr}`
    );
  }
  return result.stdout;
}

async function diff(
  entry: CopyEntry,
  source: string,
  copy: string,
  copyScratch: string
): Promise<string> {
  const [formattedSource, formattedCopy] = await Promise.all([
    format(entry, "its source", source),
    format(entry, "the copy", copy),
  ]);
  mkdirSync(copyScratch, { recursive: true });
  writeFileSync(join(copyScratch, "source"), formattedSource);
  writeFileSync(join(copyScratch, "copy"), formattedCopy);
  // No configuration of the machine's or of a repository around the scratch directory may change
  // the diff's shape (diff.algorithm, diff.suppressBlankEmpty, diff.noprefix and the like).
  const result = await runCommand(
    ["git", "diff", "--no-index", "--no-color", "--no-ext-diff", "-U3", "source", "copy"],
    {
      cwd: copyScratch,
      env: {
        ...process.env,
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_CEILING_DIRECTORIES: dirname(copyScratch),
      },
    }
  );
  if (result.status !== 0 && result.status !== 1) {
    throw new Error(`git diff failed (exit ${result.status}):\n${result.stderr}`);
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
async function checkCopy(entry: CopyEntry, update: boolean, copyScratch: string): Promise<boolean> {
  if (entry.sources.length === 0) throw new Error("the manifest names no source of it");
  const copyBytes = readOptional(join(packageDir, entry.copy));
  if (copyBytes === undefined) throw new Error("the copy does not exist");
  const parts: string[] = [];
  for (const { upstreamPath, snapshotPath, sha256 } of entry.sources) {
    const raw = readOptional(join(copiesDir, snapshotPath));
    if (raw === undefined) {
      throw new Error(`its source snapshot copies/${snapshotPath} does not exist`);
    }
    const digest = sha256Of(raw);
    if (digest !== sha256) {
      throw new Error(
        `its source snapshot copies/${snapshotPath} has sha256 ${digest}, and the manifest pins ${sha256}`
      );
    }
    const header = entry.joinHeader?.replaceAll("<upstreamPath>", upstreamPath) ?? "";
    parts.push(header + raw.toString("utf8"));
  }

  const recordPath = join(copiesDir, entry.diff);
  const recorded = readOptional(recordPath)?.toString("utf8");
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

  const computed = await diff(entry, parts.join(""), copyBytes.toString("utf8"), copyScratch);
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
      const raw = readOptional(join(copiesDir, source.snapshotPath));
      if (raw !== undefined) {
        source.sha256 = sha256Of(raw);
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

type CopyResult =
  | { readonly ok: true; readonly wrote: boolean }
  | { readonly ok: false; readonly message: string };

async function mapPool<T, R>(
  items: readonly T[],
  concurrency: number,
  worker: (item: T, index: number) => Promise<R>
): Promise<R[]> {
  const results = new Array<R>(items.length);
  let next = 0;
  const run = async (): Promise<void> => {
    while (next < items.length) {
      const index = next;
      next += 1;
      results[index] = await worker(items[index], index);
    }
  };
  await Promise.all(Array.from({ length: Math.min(concurrency, items.length) }, run));
  return results;
}

async function main(args: string[]): Promise<number> {
  const unknown = args.filter((arg) => !FLAGS.includes(arg));
  if (unknown.length > 0) {
    console.error(
      `check-copies: no such flag: ${unknown.join(" ")} (it takes ${FLAGS.join(" and ")})`
    );
    return 2;
  }
  const update = args.includes("--update");

  const manifestBytes = readOptional(manifestPath);
  const manifest: Manifest | undefined =
    manifestBytes !== undefined ? JSON.parse(manifestBytes.toString("utf8")) : undefined;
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
  let results: CopyResult[];
  try {
    results = await mapPool(
      entries,
      Math.max(1, availableParallelism()),
      async (entry, index): Promise<CopyResult> => {
        try {
          const wrote = await checkCopy(entry, update, join(scratch, String(index)));
          return { ok: true, wrote };
        } catch (error) {
          // Whatever stops a copy's check fails that copy, by name, and the others are still checked.
          return { ok: false, message: error instanceof Error ? error.message : String(error) };
        }
      }
    );
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }

  let failed = 0;
  let rewritten = 0;
  for (const [index, entry] of entries.entries()) {
    const result = results[index];
    if (result.ok) {
      if (result.wrote) rewritten += 1;
      console.log(
        `${entry.copy} <- ${entry.sourcePackage}@${entry.revision} (${upstreamPaths(entry)}) [diff: copies/${entry.diff}]${result.wrote ? " (record rewritten)" : ""}`
      );
    } else {
      console.error(`${entry.copy}: ${result.message}`);
      failed += 1;
    }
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

if (import.meta.main) process.exit(await main(process.argv.slice(2)));
