// What each step reads: the files its paths name, the imports of each TypeScript file it starts,
// and the Go its compile reads, with the directory listings the stamp records of them.
import { existsSync, mkdtempSync, readFileSync, realpathSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, normalize, relative, resolve } from "node:path";
import {
  expandGlob,
  isFile,
  isGlob,
  type Step,
} from "../../packages/contracts/scripts/contracts-register";
import type { Listing } from "../../packages/contracts/scripts/contracts-stamp";
import { spawn, words } from "./spawn";

export const TS_FILE = /\.(?:[cm]?ts|tsx)$/;

export interface Resolved {
  files: string[];
  listings: Listing[];
}

/** The directories a step's Go compile reads files from: each package of its closure, a package
 * that has no file yet included, and each directory a `go:embed` pattern of one names; with the
 * listings the stamp records of them (goClosure's, through the same embedListing) and each file
 * a pattern names alone. */
export interface GoDirectories {
  packages: Set<string>;
  embedded: string[];
  listings: Listing[];
  embedFiles: string[];
}

/** Each TypeScript file `text` names, with the forms a runner may read it by: as written, and
 * from the step's `cwd`. */
export function namedTypeScript(
  text: string,
  cwd: string | undefined
): { path: string; forms: string[] }[] {
  return words(text)
    .flatMap((word) => word.split(/[=,]/))
    .filter((part) => TS_FILE.test(part))
    .map((part) => {
      const path = normalize(part.replace(/^\{out\}\//, ""));
      return { path, forms: [path, normalize(join(cwd ?? ".", path))] };
    });
}

/** `path`, an absolute path, relative to `root` when it lies inside it, else undefined. */
export function insideRoot(root: string, path: string): string | undefined {
  const rel = relative(root, path);
  return rel === "" || rel.startsWith("..") || resolve(root, rel) !== path ? undefined : rel;
}

interface BundleInput {
  imports?: { path: string; original?: string; external?: boolean }[];
}

/** The inputs `bun build` reads from `entry`, keyed by path as its metafile writes them, with
 * every package import left out of the bundle (`--packages=external`) and recorded as external. */
function bundleInputs(root: string, entry: string): Record<string, BundleInput> {
  const scratch = mkdtempSync(join(tmpdir(), "contracts-ts-closure-"));
  try {
    const built = spawn(
      [
        "bun",
        "build",
        entry,
        "--target=bun",
        "--packages=external",
        `--outdir=${scratch}/out`,
        `--metafile=${scratch}/meta.json`,
      ],
      root
    );
    if (built.exitCode !== 0)
      throw new Error(`bun build ${entry} (its imports) exited ${built.exitCode}: ${built.stderr}`);
    const meta: unknown = JSON.parse(readFileSync(join(scratch, "meta.json"), "utf8"));
    if (
      meta === null ||
      typeof meta !== "object" ||
      !("inputs" in meta) ||
      meta.inputs === null ||
      typeof meta.inputs !== "object"
    ) {
      throw new Error(`bun build ${entry} wrote a metafile with no inputs`);
    }
    return meta.inputs as Record<string, BundleInput>;
  } finally {
    rmSync(scratch, { force: true, recursive: true });
  }
}

/** A repository file outside node_modules, relative to `root`, or undefined. */
function sourceFile(root: string, path: string): string | undefined {
  const file = insideRoot(root, resolve(root, path));
  return file === undefined || file.split("/").includes("node_modules") ? undefined : file;
}

/** Where a package import of `importer` leads when Bun resolves it as it does at run time (the
 * importer's node_modules, the package's exports and its `bun` condition): a file of this
 * repository outside node_modules, the source of a workspace package, with the nearest
 * package.json above it, whose name and exports map the import there. An installed package, a
 * builtin and an import Bun cannot resolve lead nowhere. */
function workspaceImport(
  root: string,
  specifier: string,
  importer: string
): { file: string; manifest: string } | undefined {
  let target: string;
  try {
    target = realpathSync(Bun.resolveSync(specifier, dirname(join(root, importer))));
  } catch {
    return undefined;
  }
  const file = sourceFile(root, target);
  if (file === undefined) return undefined;
  for (let dir = dirname(file); ; dir = dirname(dir)) {
    const manifest = dir === "." ? "package.json" : `${dir}/package.json`;
    if (isFile(root, manifest)) return { file, manifest };
    if (dir === ".") return undefined;
  }
}

/** The repository files `entry` executes, as Bun runs it: what `bun build` bundles from it, and
 * for each package import that resolves to a workspace package of this repository
 * (workspaceImport), the closure of the file it resolves to and the package.json that maps it,
 * transitively. An installed package is no file of the closure: bun.lock and the pins in
 * package.json, which the stamp records, stand for it. */
export function tsClosure(root: string, entry: string): string[] {
  const files = new Set<string>();
  const pending = [entry];
  const bundled = new Set<string>();
  for (let next = pending.pop(); next !== undefined; next = pending.pop()) {
    if (bundled.has(next)) continue;
    bundled.add(next);
    for (const [path, input] of Object.entries(bundleInputs(root, next))) {
      const file = sourceFile(root, path);
      if (file === undefined) continue;
      files.add(file);
      for (const imported of input.imports ?? []) {
        if (!imported.external) continue;
        const local = workspaceImport(root, imported.original ?? imported.path, file);
        if (local === undefined) continue;
        files.add(local.manifest);
        pending.push(local.file);
      }
    }
  }
  if (files.size === 0) throw new Error(`bun build ${entry} read no file of the repository`);
  return [...files];
}

function goModules(root: string, step: Step): [string, string][] {
  const listed = spawn(
    ["go", "list", "-m", "-f", "{{.Path}}|{{.Dir}}"],
    join(root, step.cwd ?? "."),
    step.env
  );
  if (listed.exitCode !== 0)
    throw new Error(`go list -m for step ${step.id} exited ${listed.exitCode}: ${listed.stderr}`);
  return listed.stdout
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      const [path = "", dir = ""] = line.split("|");
      return [path, realpathSync(dir)];
    });
}

/** The repository directories a step's Go compile reads, from `go list -e -deps`: `-e` lists a
 * package of a main module that has no file yet (a package only a step writes) by its import
 * path, whose directory follows from its module's. */
function goDirectories(root: string, step: Step): GoDirectories {
  const pattern = step.inputs.go_closure as string;
  const format = '{{if not .Standard}}{{.ImportPath}}|{{.Dir}}|{{join .EmbedPatterns " "}}{{end}}';
  const listed = spawn(
    ["go", "list", "-e", "-deps", "-f", format, pattern],
    join(root, step.cwd ?? "."),
    step.env
  );
  if (listed.exitCode !== 0)
    throw new Error(
      `go list -e -deps ${pattern} for step ${step.id} exited ${listed.exitCode}: ${listed.stderr}`
    );
  const modules = goModules(root, step).sort((a, b) => b[0].length - a[0].length);
  const packages = new Set<string>();
  const embedded: string[] = [];
  const listings: Listing[] = [];
  const embedFiles: string[] = [];
  for (const line of listed.stdout.split("\n").filter(Boolean)) {
    const [importPath = "", dir = "", patterns = ""] = line.split("|");
    let absolute: string | undefined;
    if (dir !== "") absolute = realpathSync(dir);
    else {
      const module = modules.find(
        ([path]) => importPath === path || importPath.startsWith(`${path}/`)
      );
      if (module !== undefined) absolute = join(module[1], importPath.slice(module[0].length));
    }
    const packageDir = absolute === undefined ? undefined : insideRoot(root, absolute);
    if (packageDir === undefined) continue;
    packages.add(packageDir);
    listings.push({ dir: packageDir, recursive: false });
    for (const raw of patterns.split(" ").filter(Boolean)) {
      embedded.push(`${packageDir}/${raw.replace(/^all:/, "").split("/")[0]}`);
      const listing = embedListing(root, packageDir, raw);
      if (listing !== undefined) listings.push(listing);
      else embedFiles.push(`${packageDir}/${raw.replace(/^all:/, "")}`);
    }
  }
  if (packages.size === 0)
    throw new Error(
      `go list -e -deps ${pattern} for step ${step.id} found no package in the repository, so what its compile reads is unknown`
    );
  return { packages, embedded, listings, embedFiles };
}

/** The listing the stamp records for a go:embed pattern of the package at packageDir: the
 * directory it names, every level, or the directory a glob of it lies in; none for a pattern
 * that names one file. */
function embedListing(root: string, packageDir: string, raw: string): Listing | undefined {
  const embedded = raw.replace(/^all:/, "");
  const absolute = join(root, packageDir, embedded);
  if (existsSync(absolute) && statSync(absolute).isDirectory()) {
    return { dir: `${packageDir}/${embedded}`, recursive: true };
  }
  return isGlob(embedded)
    ? { dir: dirname(`${packageDir}/${embedded}`), recursive: false }
    : undefined;
}

function goClosure(root: string, step: Step, pattern: string): Resolved {
  const format =
    '{{if not .Standard}}{{.Dir}}|{{join .GoFiles " "}}|{{join .CgoFiles " "}}|{{join .EmbedFiles " "}}|{{join .EmbedPatterns " "}}{{end}}';
  const listed = spawn(
    ["go", "list", "-deps", "-f", format, pattern],
    join(root, step.cwd ?? "."),
    step.env
  );
  if (listed.exitCode !== 0)
    throw new Error(
      `go list -deps ${pattern} for step ${step.id} exited ${listed.exitCode}: ${listed.stderr}`
    );
  const files: string[] = [];
  const listings: Listing[] = [];
  for (const line of listed.stdout.split("\n").filter(Boolean)) {
    const [dir = "", goFiles = "", cgoFiles = "", embedFiles = "", embedPatterns = ""] =
      line.split("|");
    const packageDir = insideRoot(root, realpathSync(dir));
    if (packageDir === undefined) continue;
    listings.push({ dir: packageDir, recursive: false });
    for (const file of [goFiles, cgoFiles, embedFiles].join(" ").split(" ").filter(Boolean)) {
      files.push(`${packageDir}/${file}`);
    }
    for (const raw of embedPatterns.split(" ").filter(Boolean)) {
      const listing = embedListing(root, packageDir, raw);
      if (listing !== undefined) listings.push(listing);
    }
  }
  if (files.length === 0)
    throw new Error(
      `go list -deps ${pattern} for step ${step.id} found no file in the repository, so what its compile reads is unknown`
    );
  return { files, listings };
}

/** The repository Go files a step's Go compile reads: the Go files of its go_closure's package and
 * of every package it imports, as goClosure lists them, without the files they embed. */
export function goSourceFiles(root: string, step: Step): string[] {
  const pattern = step.inputs.go_closure;
  if (pattern === undefined) return [];
  return goClosure(root, step, pattern).files.filter((file) => file.endsWith(".go"));
}

/** The in-repository TypeScript files a step may execute: its `ts_closure`, and each existing
 * TypeScript file its commands name (namedTypeScript) that it does not write. A runner (`bun`,
 * `node`, `bunx tsx`, ...) may start any of them, and stepProblems refuses one the step does not
 * declare, so each is an entry whose imports `bun build` reads as inputs too. */
function typeScriptEntries(root: string, step: Step): string[] {
  const outputs = new Set(step.outputs.map((output) => output.path));
  const entries = new Set<string>();
  if (step.inputs.ts_closure) entries.add(step.inputs.ts_closure);
  for (const text of [step.run, step.list ?? ""]) {
    for (const { forms } of namedTypeScript(text, step.cwd)) {
      const file = forms.find((form) => !outputs.has(form) && isFile(root, form));
      if (file !== undefined) entries.add(file);
    }
  }
  return [...entries].sort();
}

/** The files each step reads: its paths and the imports of each TypeScript file it names
 * (typeScriptEntries), and with `go`, the Go files and embedded files of its Go package with
 * every package it imports. The Go closure is read after the steps run, since a package of it
 * may be one a step writes, and once per package, directory and environment. */
export function resolveInputs(
  root: string,
  steps: Step[],
  options: { go: boolean }
): Map<string, Resolved> {
  const resolved = new Map<string, Resolved>();
  const tsClosures = new Map<string, string[]>();
  const goClosures = new Map<string, Resolved>();
  for (const step of steps) {
    const files = new Set<string>();
    const listings: Listing[] = [];
    for (const pattern of step.inputs.paths ?? []) {
      if (isGlob(pattern)) for (const file of expandGlob(root, pattern)) files.add(file);
      else files.add(pattern);
    }
    for (const entry of typeScriptEntries(root, step)) {
      const closure = tsClosures.get(entry) ?? tsClosure(root, entry);
      tsClosures.set(entry, closure);
      for (const file of closure) files.add(file);
    }
    if (options.go && step.inputs.go_closure) {
      const key = JSON.stringify([step.inputs.go_closure, step.cwd ?? ".", step.env ?? {}]);
      const go = goClosures.get(key) ?? goClosure(root, step, step.inputs.go_closure);
      goClosures.set(key, go);
      for (const file of go.files) files.add(file);
      listings.push(...go.listings);
    }
    resolved.set(step.id, { files: [...files].sort(), listings });
  }
  return resolved;
}

/** Each Go step's directories, read once per command, directory and environment. */
export function goDirectoriesOf(root: string, steps: Step[]): Map<string, GoDirectories> {
  const read = new Map<string, GoDirectories>();
  const byStep = new Map<string, GoDirectories>();
  for (const step of steps) {
    if (!step.inputs.go_closure) continue;
    const key = JSON.stringify([step.inputs.go_closure, step.cwd ?? ".", step.env ?? {}]);
    const dirs = read.get(key) ?? goDirectories(root, step);
    read.set(key, dirs);
    byStep.set(step.id, dirs);
  }
  return byStep;
}
