/**
 * Biome formats, lints and organizes the imports of every file under `packages/proof-editor/src`,
 * the copied files among them: a copy is held to its pinned source by a recorded diff
 * (`bun run check:copies`), not by leaving it out of the formatter. Two things can leave a file
 * out, and each row reads one of them. The first reads `biome.json` itself: an override that turns
 * the formatter, the linter or the assist off for a path, or an `includes` list that drops it. The
 * second runs Biome over the directory and holds its count of checked files to the tracked count,
 * so a file left out any other way (an ignore file, a size limit) fails too.
 */

import { expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

// Resolved from this file, never from `process.cwd()`: the suite runs from the package root, and
// Biome and git run from the repository root, where `biome.json` is.
const repoRoot = join(import.meta.dir, "..", "..", "..");
const SOURCE_DIR = "packages/proof-editor/src";

/**
 * The files under `src/` Biome would see: those git tracks, and those it would track but has not
 * yet been told of (`--others --exclude-standard`), so a file a change adds counts before it is
 * committed, as it does in a jj working copy, whose git index holds the parent's tree. A file the
 * index holds and the working copy deleted is not among them.
 */
function trackedSourceFiles(): string[] {
  const listed = spawnSync(
    "git",
    ["ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", SOURCE_DIR],
    { cwd: repoRoot, encoding: "utf8" }
  );
  expect(listed.status, `git ls-files failed: ${listed.stderr}`).toBe(0);
  const files = [...new Set(listed.stdout.split("\0").filter((path) => path !== ""))]
    .filter((path) => existsSync(join(repoRoot, path)))
    .sort();
  if (files.length === 0) {
    throw new Error(`UNKNOWN: git ls-files lists no file under ${SOURCE_DIR}, so nothing is held`);
  }
  return files;
}

interface Section {
  enabled?: boolean;
  includes?: string[];
}

interface BiomeConfiguration {
  files?: { includes?: string[] };
  formatter?: Section;
  linter?: Section;
  assist?: Section;
  overrides?: ({ includes?: string[] } & Partial<Record<SectionName, Section>>)[];
}

const SECTIONS = ["formatter", "linter", "assist"] as const;
type SectionName = (typeof SECTIONS)[number];

function escapeRegExp(text: string): string {
  return text.replace(/[.+^${}()|[\]\\]/g, "\\$&");
}

/**
 * Whether `path`, relative to the repository root, matches `glob`, a Biome glob without its `!` or
 * `!!`: `**` is any run of whole segments, `*` any run of characters inside one segment, and a
 * glob whose last segment is not `**` names a folder too, and so every path under it, as Biome 2
 * reads `!!packages/contracts/fixtures/live`.
 */
function globMatches(glob: string, path: string): boolean {
  if (/[?[\]{}]/.test(glob)) {
    throw new Error(
      `UNKNOWN: biome.json's pattern ${glob} uses glob syntax this test does not read`
    );
  }
  const segments = glob.replace(/\/$/, "").split("/");
  const source = segments
    .map((segment, index) => {
      const last = index === segments.length - 1;
      if (segment === "**") return last ? ".*" : "(?:[^/]+/)*";
      return segment.split("*").map(escapeRegExp).join("[^/]*") + (last ? "(?:/.*)?" : "/");
    })
    .join("");
  return new RegExp(`^${source}$`).test(path);
}

/**
 * Whether an `includes` list takes `path`: Biome reads the list in order, and the last pattern
 * that matches decides, `!` and `!!` leaving the path out and a bare pattern taking it back.
 */
function included(patterns: string[], path: string): boolean {
  let taken = false;
  for (const pattern of patterns) {
    const negated = pattern.startsWith("!");
    if (globMatches(pattern.replace(/^!!?/, ""), path)) taken = !negated;
  }
  return taken;
}

/** Each file of `files` that `biome.json` leaves out of a Biome step, with what leaves it out. */
function excludedByConfiguration(files: string[]): string[] {
  const configuration: BiomeConfiguration = JSON.parse(
    readFileSync(join(repoRoot, "biome.json"), "utf8")
  );
  const excluded: string[] = [];
  for (const path of files) {
    const reasons: string[] = [];
    const fileIncludes = configuration.files?.includes;
    if (fileIncludes !== undefined && !included(fileIncludes, path)) {
      reasons.push("files.includes drops it");
    }
    for (const name of SECTIONS) {
      const section = configuration[name];
      if (section?.enabled === false) reasons.push(`${name}.enabled is false`);
      if (section?.includes !== undefined && !included(section.includes, path)) {
        reasons.push(`${name}.includes drops it`);
      }
    }
    for (const [index, override] of (configuration.overrides ?? []).entries()) {
      if (override.includes === undefined) {
        throw new Error(`UNKNOWN: biome.json's overrides[${index}] has no includes to read`);
      }
      if (!included(override.includes, path)) continue;
      const off = SECTIONS.filter((name) => override[name]?.enabled === false);
      if (off.length > 0) reasons.push(`overrides[${index}] turns off ${off.join(", ")}`);
    }
    if (reasons.length > 0) excluded.push(`${path}: ${reasons.join("; ")}`);
  }
  return excluded;
}

test("biome.json leaves no tracked file under packages/proof-editor/src out of formatting, linting or assist", () => {
  const files = trackedSourceFiles();
  const excluded = excludedByConfiguration(files);
  expect(
    excluded,
    `biome.json leaves ${excluded.length} of the ${files.length} tracked files under ${SOURCE_DIR} unchecked`
  ).toEqual([]);
});

// The guard is explicit because the row runs Biome over the whole directory, which first scans the
// repository: in a gVisor pod of 2 CPUs that other agents share, one run at 6fe28d84 took 16 s to
// check 34 files, and a run over a single file took 14 s, nearly all of it that scan (2026-12-04),
// so the default 5 s would read as a failure of the check rather than of the clock.
test("biome check packages/proof-editor/src exits 0 and checks every tracked file", () => {
  const files = trackedSourceFiles();
  const biome = spawnSync(
    join(repoRoot, "node_modules", ".bin", "biome"),
    ["check", SOURCE_DIR, "--colors=off"],
    { cwd: repoRoot, encoding: "utf8" }
  );
  const output = `${biome.stdout}${biome.stderr}`;
  expect(biome.status, `biome check ${SOURCE_DIR} failed:\n${output}`).toBe(0);
  const summary = /^Checked ([0-9]+) files? in /m.exec(output);
  if (summary === null) {
    throw new Error(`UNKNOWN: biome check printed no "Checked <N> files in" summary:\n${output}`);
  }
  const checked = Number(summary[1]);
  if (checked !== files.length) {
    const excluded = excludedByConfiguration(files);
    expect(
      checked,
      `biome checked ${summary[1]} of the ${files.length} tracked files under ${SOURCE_DIR}; ` +
        `biome.json leaves out ${excluded.length}:\n${excluded.join("\n")}\n${output}`
    ).toBe(files.length);
  }
}, 120_000);
