// What each step reads: the files its paths name, the imports of each TypeScript file it starts,
// and the Go its compile reads, with the directory listings the stamp records of them.
import { createHash } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, realpathSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, normalize, relative, resolve, sep } from "node:path";
import ts from "typescript";
import {
  expandGlob,
  GEN_GO_SCRIPT,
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
  moduleFiles: string[];
}

/** Whether a Go compile reads `path`: direct children of its packages, and embed roots or their
 * descendants. */
export function goReadsPath(dirs: GoDirectories, path: string): boolean {
  return (
    dirs.packages.has(dirname(path)) ||
    dirs.embedded.some((root) => path === root || path.startsWith(`${root}/`))
  );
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
  return rel === "" || rel === ".." || rel.startsWith(`..${sep}`) || resolve(root, rel) !== path
    ? undefined
    : rel;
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

const MODULE_EXTENSIONS = [
  ".tsx",
  ".ts",
  ".jsx",
  ".js",
  ".json",
  ".mts",
  ".mjs",
  ".cts",
  ".cjs",
  ".node",
];
const CONFIG_NAMES = ["package.json", "tsconfig.json", "jsconfig.json", "bunfig.toml"];

/** The files and failed filename probes that can change Bun's resolution without editing an
 * imported module: extension alternatives, directory entry points, package maps and compiler
 * configuration, including extended configurations. Complete Go listings remain unfiltered. */
function resolutionInputs(root: string, sources: Set<string>): Resolved {
  const files = new Set(sources);
  const listings: Listing[] = [];
  const configs = new Set<string>();
  const inspected = new Set<string>();
  const probe = (dir: string, names: string[]) => {
    if (!statSync(join(root, dir), { throwIfNoEntry: false })?.isDirectory()) return;
    listings.push({ dir, recursive: false, names });
  };
  for (const file of sources) {
    const dir = dirname(file);
    const name = basename(file);
    const stem = name.replace(/\.[^.]+$/, "");
    probe(dir, [stem, ...MODULE_EXTENSIONS.map((extension) => `${stem}${extension}`)]);
    if (stem === "index" && dir !== ".") {
      const parent = dirname(dir);
      const base = basename(dir);
      probe(parent, [base, ...MODULE_EXTENSIONS.map((extension) => `${base}${extension}`)]);
    }
    for (let ancestor = dir; ; ancestor = dirname(ancestor)) {
      if (inspected.has(ancestor)) break;
      inspected.add(ancestor);
      probe(ancestor, CONFIG_NAMES);
      for (const name of CONFIG_NAMES) {
        const path = ancestor === "." ? name : `${ancestor}/${name}`;
        if (!isFile(root, path)) continue;
        files.add(path);
        if (name === "tsconfig.json" || name === "jsconfig.json") configs.add(path);
      }
      if (ancestor === ".") break;
    }
  }
  for (const config of configs) {
    const parsed = ts.parseConfigFileTextToJson(config, readFileSync(join(root, config), "utf8"));
    const extended: unknown = parsed.config?.extends;
    for (const name of typeof extended === "string"
      ? [extended]
      : Array.isArray(extended)
        ? extended
        : []) {
      if (typeof name !== "string") continue;
      let target: string;
      if (name.startsWith(".")) {
        const base = normalize(join(dirname(config), name));
        target = isFile(root, base) ? base : `${base}.json`;
        probe(dirname(base), [basename(base), basename(target)]);
      } else {
        try {
          const resolved = sourceFile(root, Bun.resolveSync(name, dirname(join(root, config))));
          if (resolved === undefined) continue;
          target = resolved;
        } catch {
          continue; // Bun's build reports an unresolved configuration before generation.
        }
      }
      if (files.has(target) || !isFile(root, target)) continue;
      files.add(target);
      configs.add(target);
    }
  }
  return { files: [...files].sort(), listings };
}

/** The repository files `entry` executes, with the resolution probes that selected them.
 * Installed libraries are represented by the recorded manifests and bun.lock. */
export function tsClosure(root: string, entry: string): Resolved {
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
  return resolutionInputs(root, files);
}

export interface GeneratorInputs {
  settings: string;
  files: Record<string, string>;
}

/** The Go settings generatorInputs asks `go env -json` for. */
const GO_ENV = [
  "GOROOT",
  "GOTOOLDIR",
  "GOVERSION",
  "GOOS",
  "GOARCH",
  "CGO_ENABLED",
  "GOEXPERIMENT",
  "GOFLAGS",
  "GOWORK",
  "GOMOD",
] as const;

/** The binaries and effective Go settings that may change generated bytes without a source
 * edit. Paths locate binaries but do not enter settings: cached stamps can move between hosts
 * and runtime copies, where the same executable bytes have different paths and file keys. */
export function generatorInputs(root: string, steps: Step[]): GeneratorInputs {
  const files: Record<string, string> = { runtime: realpathSync(process.execPath) };
  const add = (name: string, path: string | null) => {
    if (path !== null && existsSync(path)) files[name] = realpathSync(path);
  };
  add("bun", Bun.which("bun"));
  const requests = new Map<string, { cwd: string; env?: Record<string, string> }>();
  for (const step of steps) {
    if (step.inputs.go_closure) {
      const request = {
        cwd: step.cwd ?? ".",
        ...(step.env === undefined ? {} : { env: step.env }),
      };
      requests.set(JSON.stringify(request), request);
    }
    if (step.generator.kind === "script" && step.generator.script === GEN_GO_SCRIPT) {
      const request = { cwd: isFile(root, "packages/envoy/go.mod") ? "packages/envoy" : "." };
      requests.set(JSON.stringify(request), request);
      if (request.cwd === ".") add("gofmt-path", Bun.which("gofmt"));
    }
  }
  const settings: unknown[] = [Bun.version];
  let index = 0;
  for (const request of requests.values()) {
    add("go", Bun.which("go"));
    const asked = spawn(["go", "env", "-json", ...GO_ENV], join(root, request.cwd), request.env);
    if (asked.exitCode !== 0)
      throw new Error(`the generator's Go toolchain could not be read: ${asked.stderr}`);
    const {
      GOROOT: goroot,
      GOTOOLDIR: tools,
      ...values
    } = JSON.parse(asked.stdout) as Record<(typeof GO_ENV)[number], string>;
    if (!goroot || !tools || !values.GOVERSION)
      throw new Error("go env did not identify the generator's toolchain");
    // -modcacherw only leaves the module cache writable, which changes no byte a step writes.
    // The Bazel go tool sets it (bazel/tools/with-tools.sh); the same SDK reuses the stamp.
    // Only that flag is dropped: the rest stays byte for byte, so a quoted flag keeps its spaces.
    values.GOFLAGS = (values.GOFLAGS ?? "").replace(/(^|\s+)-modcacherw(?=\s|$)/g, "").trim();
    add(`${index}/go`, join(goroot, "bin/go"));
    add(`${index}/gofmt`, join(goroot, "bin/gofmt"));
    for (const tool of ["compile", "link", "asm", "cgo"])
      add(`${index}/${tool}`, join(tools, tool));
    for (const name of ["GOWORK", "GOMOD"] as const) {
      const path = values[name];
      if (!path || path === "off" || !statSync(path, { throwIfNoEntry: false })?.isFile()) continue;
      add(`${index}/${name}`, path);
      add(
        `${index}/${name}.sum`,
        name === "GOWORK" ? `${path}.sum` : join(dirname(path), "go.sum")
      );
      values[name] = insideRoot(root, realpathSync(path)) ?? path;
    }
    settings.push([request.cwd, values]);
    index++;
  }
  return { settings: createHash("sha256").update(JSON.stringify(settings)).digest("hex"), files };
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

/** Module metadata is read even when no package at the module root is compiled. */
function moduleInputs(root: string, modules: string[], listings: Listing[]): string[] {
  const files = new Set<string>();
  for (const absolute of modules) {
    const path = insideRoot(root, absolute);
    if (path === undefined) continue;
    const dir = dirname(path);
    const names = path.endsWith("go.work") ? ["go.work", "go.work.sum"] : ["go.mod", "go.sum"];
    listings.push({ dir, recursive: false, names });
    for (const name of names) {
      const file = dir === "." ? name : `${dir}/${name}`;
      if (isFile(root, file)) files.add(file);
    }
  }
  return [...files];
}

function workspaceFile(root: string, step: Step): string[] {
  const asked = spawn(["go", "env", "GOWORK"], join(root, step.cwd ?? "."), step.env);
  if (asked.exitCode !== 0) throw new Error(`go env GOWORK for step ${step.id}: ${asked.stderr}`);
  const path = asked.stdout.trim();
  return path === "" || path === "off" ? [] : [path];
}

/** The repository directories a step's Go compile reads, from `go list -e -deps`: `-e` lists a
 * package of a main module that has no file yet (a package only a step writes) by its import
 * path, whose directory follows from its module's. */
function goDirectories(root: string, step: Step): GoDirectories {
  const pattern = step.inputs.go_closure as string;
  const format =
    '{{if not .Standard}}{{.ImportPath}}|{{.Dir}}|{{join .EmbedPatterns " "}}|{{with .Module}}{{.GoMod}}{{end}}{{end}}';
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
  const metadata = workspaceFile(root, step);
  for (const line of listed.stdout.split("\n").filter(Boolean)) {
    const [importPath = "", dir = "", patterns = "", goMod = ""] = line.split("|");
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
    if (goMod !== "") metadata.push(goMod);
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
  return {
    packages,
    embedded,
    listings,
    embedFiles,
    moduleFiles: moduleInputs(root, metadata, listings),
  };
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

interface GoClosure extends Resolved {
  ignored: string[];
}

function goClosure(root: string, step: Step, pattern: string): GoClosure {
  const format =
    '{{if not .Standard}}{{.Dir}}|{{join .GoFiles " "}} {{join .CgoFiles " "}} {{join .CFiles " "}} {{join .CXXFiles " "}} {{join .MFiles " "}} {{join .HFiles " "}} {{join .FFiles " "}} {{join .SFiles " "}} {{join .SwigFiles " "}} {{join .SwigCXXFiles " "}} {{join .SysoFiles " "}}|{{join .EmbedFiles " "}}|{{join .EmbedPatterns " "}}|{{with .Module}}{{.GoMod}}{{end}}|{{join .IgnoredGoFiles " "}} {{join .IgnoredOtherFiles " "}}{{end}}';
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
  const ignored: string[] = [];
  const listings: Listing[] = [];
  const metadata = workspaceFile(root, step);
  for (const line of listed.stdout.split("\n").filter(Boolean)) {
    const [
      dir = "",
      sourceFiles = "",
      embedFiles = "",
      embedPatterns = "",
      goMod = "",
      ignoredFiles = "",
    ] = line.split("|");
    const packageDir = insideRoot(root, realpathSync(dir));
    if (packageDir === undefined) continue;
    if (goMod !== "") metadata.push(goMod);
    listings.push({ dir: packageDir, recursive: false });
    for (const file of [sourceFiles, embedFiles].join(" ").split(" ").filter(Boolean)) {
      files.push(`${packageDir}/${file}`);
    }
    for (const file of ignoredFiles.split(" ").filter(Boolean)) {
      if (!file.endsWith("_test.go")) ignored.push(`${packageDir}/${file}`);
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
  files.push(...moduleInputs(root, metadata, listings));
  return { files, listings, ignored };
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
  options: { go: boolean; ignored?: boolean }
): Map<string, Resolved> {
  const resolved = new Map<string, Resolved>();
  const tsClosures = new Map<string, Resolved>();
  const goClosures = new Map<string, GoClosure>();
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
      for (const file of closure.files) files.add(file);
      listings.push(...closure.listings);
    }
    if (options.go && step.inputs.go_closure) {
      const key = JSON.stringify([step.inputs.go_closure, step.cwd ?? ".", step.env ?? {}]);
      const go = goClosures.get(key) ?? goClosure(root, step, step.inputs.go_closure);
      goClosures.set(key, go);
      for (const file of go.files) files.add(file);
      if (options.ignored) for (const file of go.ignored) files.add(file);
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
