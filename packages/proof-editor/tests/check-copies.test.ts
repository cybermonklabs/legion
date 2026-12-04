/**
 * Every file of `src/` copied from another project is held to its pinned source by a recorded
 * diff: `copies/manifest.json` names each copy, the byte-exact snapshot of its source under
 * `copies/sources/` with that snapshot's `sha256`, and the diff under `copies/diffs/` from the
 * formatted source to the formatted copy, which `bun run check:copies` recomputes and compares.
 * The inventory row reads the real package: a copy missing from the manifest is a copy nothing
 * holds, and only the committed tree can say which copies it has.
 *
 * Every other row that runs the check runs it in a tree of its own, laid out as the repository is
 * and holding only what the check reads of the copies it needs (`stage`), so a row that breaks a
 * copy, a snapshot, a record or the manifest breaks nothing of the package's.
 */

import { expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type CopyEntry, recordOf } from "../scripts/check-copies";

// Resolved from this file, never from `process.cwd()`: the suite runs from the package root, and
// CI may run it from anywhere else.
const packageDir = join(import.meta.dir, "..");
const copiesDir = join(packageDir, "copies");
const repoRoot = join(packageDir, "..", "..");

/** The 21 copies of `sjawhar/proof-sdk`'s files and the 2 of micromark's (docs/copied-files.md). */
const COPIES = [
  "src/block-schema.ts",
  "src/directive-factories.ts",
  "src/dispatch-action-bar.ts",
  "src/dispatch-links.ts",
  "src/dispatch-mark-events.ts",
  "src/dispatch-marks.ts",
  "src/dispatch-popover-hook.ts",
  "src/dispatch-soft-breaks.ts",
  "src/editor/schema/block-ids.ts",
  "src/html-flow.ts",
  "src/lib-headless.ts",
  "src/lib-remark-directive-plugin.ts",
  "src/lib-remark-frontmatter-plugin.ts",
  "src/lib.css",
  "src/lib.ts",
  "src/tests/block-ids.test.ts",
  "src/tests/block-schema.test.ts",
  "src/tests/dispatch-action-bar-position.test.ts",
  "src/tests/dispatch-links.test.ts",
  "src/tests/headless-no-dom.test.ts",
  "src/tests/soft-break-import.test.ts",
  "src/tests/typed-block-commands.test.ts",
  "src/typed-block-commands.ts",
];

interface CopyRecord {
  copy: string;
  sources?: { snapshotPath: string; sha256: string }[];
}

interface Manifest {
  version: number;
  copies: CopyEntry[];
}

const scratch = temporaryDirectories("check-copies");

function packageManifest(): Manifest {
  return JSON.parse(readFileSync(join(copiesDir, "manifest.json"), "utf8"));
}

function copyInto(from: string, to: string): void {
  mkdirSync(dirname(to), { recursive: true });
  copyFileSync(from, to);
}

/**
 * A tree of its own, laid out as the repository is, holding what the check reads of the copies
 * `names` (every copy when none are named) and nothing else: the package's manifest of those
 * copies alone, their snapshots, records and copies, the script and the package's manifest, the
 * root `biome.json` and the `.gitignore` its `vcs` block reads, and a `node_modules/.bin/biome`
 * that is the repository's Biome. It holds no `node_modules/.bun` and no upstream tarball.
 * Answers the package directory of the tree.
 */
function stage(names?: readonly string[]): string {
  const root = scratch();
  const pkg = join(root, "packages", "proof-editor");
  const manifest = packageManifest();
  const copies = manifest.copies.filter((entry) => names?.includes(entry.copy) ?? true);
  expect(copies.length, `the manifest names ${names}`).toBe(names?.length ?? COPIES.length);
  for (const file of ["package.json", "scripts/check-copies.ts"]) {
    copyInto(join(packageDir, file), join(pkg, file));
  }
  for (const file of ["biome.json", ".gitignore"]) copyInto(join(repoRoot, file), join(root, file));
  mkdirSync(join(root, "node_modules", ".bin"), { recursive: true });
  symlinkSync(
    realpathSync(join(repoRoot, "node_modules", ".bin", "biome")),
    join(root, "node_modules", ".bin", "biome")
  );
  for (const entry of copies) {
    copyInto(join(packageDir, entry.copy), join(pkg, entry.copy));
    copyInto(join(copiesDir, entry.diff), join(pkg, "copies", entry.diff));
    for (const { snapshotPath } of entry.sources) {
      copyInto(join(copiesDir, snapshotPath), join(pkg, "copies", snapshotPath));
    }
  }
  writeFileSync(
    join(pkg, "copies", "manifest.json"),
    `${JSON.stringify({ ...manifest, copies }, null, 2)}\n`
  );
  return pkg;
}

/** Runs `bun <args>` in `cwd`, answering its exit status and everything it printed. */
function bun(cwd: string, args: readonly string[]): { status: number | null; output: string } {
  const result = spawnSync(process.execPath, args, { cwd, encoding: "utf8" });
  return { status: result.status, output: `${result.stdout}${result.stderr}` };
}

function checkCopies(pkg: string, ...flags: string[]) {
  return bun(pkg, ["run", "check:copies", ...flags]);
}

/** Replaces the one `from` of the file at `path` with `to`, failing where it holds none. */
function edit(path: string, from: string, to: string): void {
  const text = readFileSync(path, "utf8");
  expect(text.includes(from), `${path} holds no ${JSON.stringify(from)}`).toBe(true);
  writeFileSync(path, text.replace(from, to));
}

/** The line the check prints for a copy it failed: the copy's path, a colon, and why. */
function failureOf(copy: string): RegExp {
  return new RegExp(`^${copy.replaceAll(".", "\\.")}: `, "m");
}

// The guard is explicit because the row runs `bun run check:copies`, which formats both sides of
// all 23 copies with Biome: 46 runs of `biome format --stdin-file-path`, each 0.2 s in a gVisor pod
// of 2 CPUs that other agents share at 6fe28d84 (2026-12-04), about 10 s unloaded, past the
// default 5 s.
test("copies/manifest.json records the 23 copied files with their pinned sources, and check:copies matches each one", () => {
  const manifestPath = join(copiesDir, "manifest.json");
  const { scripts = {} } = JSON.parse(readFileSync(join(packageDir, "package.json"), "utf8")) as {
    scripts?: Record<string, string>;
  };
  const missing = [
    ...(existsSync(manifestPath) ? [] : ["copies/manifest.json"]),
    ...("check:copies" in scripts ? [] : ["package.json's check:copies script"]),
  ];
  expect(missing, "nothing holds the copies under src/ to their pinned sources").toEqual([]);
  const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as { copies?: CopyRecord[] };
  const records = manifest.copies ?? [];
  const listed = records.map((record) => record.copy);
  const twice = listed.filter((copy, index) => listed.indexOf(copy) !== index);
  expect(twice, "copies/manifest.json lists these copies more than once").toEqual([]);
  expect([...listed].sort(), "copies/manifest.json lists other copies than src/ holds").toEqual(
    [...COPIES].sort()
  );

  const problems: string[] = [];
  for (const { copy, sources = [] } of records) {
    if (sources.length === 0) problems.push(`${copy}: the manifest names no source snapshot`);
    for (const { snapshotPath, sha256 } of sources) {
      const snapshot = join(copiesDir, snapshotPath);
      if (!existsSync(snapshot)) {
        problems.push(`${copy}: its source snapshot copies/${snapshotPath} does not exist`);
        continue;
      }
      const digest = createHash("sha256").update(readFileSync(snapshot)).digest("hex");
      if (digest !== sha256) {
        problems.push(
          `${copy}: copies/${snapshotPath} has sha256 ${digest}, the manifest ${sha256}`
        );
      }
    }
  }
  expect(problems, "the manifest's source snapshots are not the bytes it pins").toEqual([]);

  const check = spawnSync(process.execPath, ["run", "check:copies"], {
    cwd: packageDir,
    encoding: "utf8",
  });
  const output = `${check.stdout}${check.stderr}`;
  expect(check.status, `bun run check:copies failed:\n${output}`).toBe(0);
  expect(check.stdout, `bun run check:copies did not report all 23 copies:\n${output}`).toMatch(
    /^Checked 23 copies\b/m
  );
}, 120_000);

/** The commands of the paragraph of `page` that says `phrase`, each as its words. */
function commandsOf(page: string, phrase: string): string[][] {
  const paragraph = page.split(/\n\s*\n/).find((text) => text.includes(phrase));
  expect(paragraph, `docs/copied-files.md has no paragraph saying ${phrase}`).toBeDefined();
  const commands = [...(paragraph ?? "").matchAll(/`(bun run check:copies[^`]*)`/g)].map((match) =>
    match[1].split(" ")
  );
  expect(commands.length, `the paragraph saying ${phrase} gives no command`).toBeGreaterThan(0);
  return commands;
}

function runEach(pkg: string, commands: readonly string[][]): void {
  for (const [program, ...args] of commands) {
    expect(program).toBe("bun");
    const run = bun(pkg, args);
    expect(run.status, `${[program, ...args].join(" ")}:\n${run.output}`).toBe(0);
  }
}

// The guard is explicit because the row runs the check seven times over `src/lib.ts`: 2.43 s in
// all, unloaded, in a gVisor pod of 2 CPUs that other agents share (2026-12-04), half the default
// 5 s.
test("docs/copied-files.md names where the sources and records are, and its update commands work", () => {
  const page = readFileSync(join(packageDir, "docs", "copied-files.md"), "utf8");
  for (const place of ["copies/manifest.json", "copies/sources/", "copies/diffs/"]) {
    expect(page, `docs/copied-files.md does not name ${place}`).toContain(place);
    expect(existsSync(join(packageDir, place)), `${place} does not exist`).toBe(true);
  }

  const pkg = stage(["src/lib.ts"]);
  const record = join(pkg, "copies", "diffs", "src", "lib.ts.patch");
  const before = readFileSync(record, "utf8");
  edit(
    join(pkg, "src", "lib.ts"),
    "Proof Editor — standalone library entry point.",
    "Proof Editor — the library's entry point."
  );
  expect(checkCopies(pkg).status, "the edited copy still matched its record").toBe(1);
  runEach(pkg, commandsOf(page, "After an edit of a copy"));
  expect(readFileSync(record, "utf8"), "the update left the record as it was").not.toBe(before);
  const edited = checkCopies(pkg);
  expect(edited.status, edited.output).toBe(0);

  edit(
    join(pkg, "copies", "sources", "proof-sdk-24a5fc94", "src", "lib.ts.txt"),
    "standalone library entry point",
    "standalone library entry-point"
  );
  expect(checkCopies(pkg).status, "the changed snapshot still matched its sha256").toBe(1);
  runEach(pkg, commandsOf(page, "a new revision of its source"));
  const repinned = checkCopies(pkg);
  expect(repinned.status, repinned.output).toBe(0);

  // So a documented command naming a flag the check does not take fails the steps above.
  const unknown = checkCopies(pkg, "--refresh");
  expect(unknown.status, unknown.output).toBe(2);
  expect(unknown.output).toContain("--refresh");
}, 60_000);

test("the captured raw git diff of src/html-flow.ts normalizes into its per-copy record", () => {
  const raw = readFileSync(
    join(packageDir, "tests", "fixtures", "check-copies", "html-flow.raw.diff"),
    "utf8"
  );
  const entry = packageManifest().copies.find((copy) => copy.copy === "src/html-flow.ts");
  expect(entry, "copies/manifest.json names no src/html-flow.ts").toBeDefined();
  const record = recordOf(entry as CopyEntry, raw);

  const hunks = (text: string) => text.split(/^(?=@@ )/m).slice(1);
  const volatile = (text: string) =>
    text.split("\n").filter((line) => line.startsWith("diff --git ") || line.startsWith("index "));
  expect(volatile(raw).length, "the captured diff has no diff --git or index line").toBe(2);
  expect(volatile(record)).toEqual([]);
  expect(record.split("\n").slice(0, 5)).toEqual([
    "# copy: src/html-flow.ts",
    "# source: micromark-core-commonmark:dev/lib/html-flow.js",
    "# revision: 2.0.3",
    "--- a/src/html-flow.ts",
    "+++ b/src/html-flow.ts",
  ]);
  expect(hunks(raw).length).toBe(41);
  expect(hunks(record)).toEqual(hunks(raw));
});

// Each row below runs the check over one or two copies, at most 0.58 s a row unloaded in the same
// pod (2026-12-04); a guard of 30 s each keeps a loaded machine's run from Bun's default 5 s.

test("deleting one comment line in src/html-flow.ts exits non-zero and names src/html-flow.ts", () => {
  const pkg = stage(["src/html-flow.ts"]);
  edit(join(pkg, "src", "html-flow.ts"), "    // ASCII alphabetical.\n", "");
  const run = checkCopies(pkg);
  expect(run.status, run.output).toBe(1);
  expect(run.output).toMatch(failureOf("src/html-flow.ts"));
}, 30_000);

test("a formatter-only edit (changing quotes/whitespace in a copy without changing tokens/comments) exits 0", () => {
  const pkg = stage(["src/html-flow.ts"]);
  edit(
    join(pkg, "src", "html-flow.ts"),
    'import { ok as assert } from "devlop";',
    "import {ok   as assert} from 'devlop'"
  );
  edit(join(pkg, "src", "html-flow.ts"), "  let marker: number;", "      let marker:number");
  const run = checkCopies(pkg);
  expect(run.status, run.output).toBe(0);
  expect(run.output).toContain("Checked 1 copy: all matched.");
}, 30_000);

test("changing one line in copies/diffs/src/lib.ts.patch exits non-zero and names src/lib.ts", () => {
  const pkg = stage(["src/lib.ts"]);
  const record = join(pkg, "copies", "diffs", "src", "lib.ts.patch");
  const lines = readFileSync(record, "utf8").split("\n");
  const added = lines.findIndex((line, index) => index > 4 && line.startsWith("+"));
  lines[added] = `${lines[added]} // changed`;
  writeFileSync(record, lines.join("\n"));
  const run = checkCopies(pkg);
  expect(run.status, run.output).toBe(1);
  expect(run.output).toMatch(failureOf("src/lib.ts"));
}, 30_000);

test("changing the # revision: header in copies/diffs/src/lib.ts.patch exits non-zero and names src/lib.ts", () => {
  const pkg = stage(["src/lib.ts"]);
  edit(
    join(pkg, "copies", "diffs", "src", "lib.ts.patch"),
    "# revision: 24a5fc94915cda5704897c497af6312c140db40d",
    "# revision: dc6a852b2ab45463dc9d3d17762235450c8ff0d6"
  );
  const run = checkCopies(pkg);
  expect(run.status, run.output).toBe(1);
  expect(run.output).toMatch(failureOf("src/lib.ts"));
}, 30_000);

test("changing revision in copies/manifest.json for src/lib.ts exits non-zero and names src/lib.ts", () => {
  const pkg = stage(["src/lib.ts"]);
  edit(
    join(pkg, "copies", "manifest.json"),
    '"revision": "24a5fc94915cda5704897c497af6312c140db40d"',
    '"revision": "dc6a852b2ab45463dc9d3d17762235450c8ff0d6"'
  );
  const run = checkCopies(pkg);
  expect(run.status, run.output).toBe(1);
  expect(run.output).toMatch(failureOf("src/lib.ts"));
}, 30_000);

test("deleting a destination copy file exits non-zero and names that copy", () => {
  const pkg = stage(["src/lib.css", "src/dispatch-links.ts"]);
  rmSync(join(pkg, "src", "lib.css"));
  const run = checkCopies(pkg);
  expect(run.status, run.output).toBe(1);
  expect(run.output).toMatch(failureOf("src/lib.css"));
  expect(run.output, "the copy still there failed too").not.toMatch(
    failureOf("src/dispatch-links.ts")
  );
}, 30_000);

test("deleting a source snapshot file (including 1 of the 3 directive-factories members) exits non-zero and names src/directive-factories.ts", () => {
  const entry = packageManifest().copies.find((copy) => copy.copy === "src/directive-factories.ts");
  expect(entry?.sources.length).toBe(3);
  for (const { snapshotPath } of entry?.sources ?? []) {
    const pkg = stage(["src/directive-factories.ts"]);
    rmSync(join(pkg, "copies", snapshotPath));
    const run = checkCopies(pkg);
    expect(run.status, run.output).toBe(1);
    expect(run.output).toMatch(failureOf("src/directive-factories.ts"));
    expect(run.output).toContain(`copies/${snapshotPath}`);
  }
}, 30_000);

test("altering raw source snapshot bytes exits non-zero (sha256 + diff mismatch)", () => {
  const pkg = stage(["src/lib.ts"]);
  edit(
    join(pkg, "copies", "sources", "proof-sdk-24a5fc94", "src", "lib.ts.txt"),
    "standalone library entry point",
    "standalone library entry-point"
  );
  const pinned = checkCopies(pkg);
  expect(pinned.status, pinned.output).toBe(1);
  expect(pinned.output).toMatch(failureOf("src/lib.ts"));
  expect(pinned.output).toContain("sha256");

  // Pinned anew, the snapshot is still not the source the record was taken from.
  expect(checkCopies(pkg, "--init").status).toBe(0);
  const recorded = checkCopies(pkg);
  expect(recorded.status, recorded.output).toBe(1);
  expect(recorded.output).toMatch(failureOf("src/lib.ts"));
  expect(recorded.output).toContain("copies/diffs/src/lib.ts.patch");
}, 30_000);

test("an empty copies: [] manifest prints UNKNOWN and exits non-zero", () => {
  const pkg = stage(["src/lib.ts"]);
  writeFileSync(join(pkg, "copies", "manifest.json"), '{ "version": 1, "copies": [] }\n');
  const run = checkCopies(pkg);
  expect(run.status, run.output).toBe(1);
  expect(run.output).toContain("UNKNOWN: checked 0 copies");
}, 30_000);

// The guard is the inventory row's, for the same run over all 23 copies: 9.84 s unloaded in the
// same pod (2026-12-04).
test("it runs completely offline (no network, no node_modules/.bun source reads)", () => {
  const pkg = stage();
  const root = join(pkg, "..", "..");
  expect(readdirSync(join(root, "node_modules"))).toEqual([".bin"]);
  expect(readdirSync(pkg).filter((name) => name.endsWith(".tgz"))).toEqual([]);
  // Every way the script's process could reach the network throws, so a reach fails the run.
  const offline = join(root, "offline.ts");
  writeFileSync(
    offline,
    [
      'import dns from "node:dns";',
      'import net from "node:net";',
      'import tls from "node:tls";',
      "const refuse = (what: string) => () => {",
      '  throw new Error("check-copies reached the network: " + what);',
      "};",
      'globalThis.fetch = refuse("fetch") as unknown as typeof fetch;',
      'Bun.connect = refuse("Bun.connect") as unknown as typeof Bun.connect;',
      'net.connect = net.createConnection = refuse("net.connect") as unknown as typeof net.connect;',
      'tls.connect = refuse("tls.connect") as unknown as typeof tls.connect;',
      'dns.lookup = refuse("dns.lookup") as unknown as typeof dns.lookup;',
      "",
    ].join("\n")
  );
  const run = bun(pkg, ["--preload", offline, "scripts/check-copies.ts"]);
  expect(run.status, run.output).toBe(0);
  expect(run.output).toContain("Checked 23 copies: all matched.");
}, 120_000);
