// `bun run contracts` writes every generated contract file the register (contracts/register/)
// names, and `bun run contracts:check` writes them into a scratch directory and compares. The
// rules this command holds are in docs/contracts.md.
//
//   bun scripts/contracts.ts [--root <dir>]           write every output into the tree, then the stamp
//   bun scripts/contracts.ts [--root <dir>] --check   write into a scratch directory, check, compare
//
// Steps run in dependency order: a step runs after every step whose output it reads, and a step
// that compiles Go runs after every step that writes a file into a package its compile reads, so
// a TypeScript constant reaches the Go that gen-go.ts writes and then the document the Go emits in
// one run. In check mode each Go compile reads the regenerated files of the scratch directory
// through `go -overlay`, never the committed copies.
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, normalize, relative, resolve } from "node:path";
import { isDeepStrictEqual, parseArgs } from "node:util";
import {
  type Entry,
  expandGlob,
  fileId,
  GEN_GO_CHILDREN,
  GEN_GO_SCRIPT,
  isFile,
  isGlob,
  loadRegister,
  type Place,
  REGISTER_DIR,
  SCRIPT_GENERATORS,
  type Step,
} from "../packages/contracts/scripts/contracts-register";
import {
  GENERATED,
  type Listing,
  listingLines,
  publishStamp,
  readStampOf,
} from "../packages/contracts/scripts/contracts-stamp";

export type ProblemKind =
  | "register"
  | "pin"
  | "graph"
  | "inventory"
  | "drift"
  | "tracking"
  | "header";

export interface Problem {
  kind: ProblemKind;
  entry?: string;
  file?: string;
  message: string;
}

/** A step, with the register files that name it. */
export type PlannedStep = Step & { entries: string[] };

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

const DEFAULT_ROOT = resolve(import.meta.dir, "..");
const RELEASE_CALL = /release-push\.sh"?\s+(?:version|handed)\s+([a-z][a-z0-9-]*-v)\b/g;
const TS_FILE = /\.(?:[cm]?ts|tsx)$/;
const EXTRA_STAMP_INPUTS = [
  "scripts/contracts.ts",
  "packages/contracts/scripts/contracts-register.ts",
  "packages/contracts/scripts/contracts-stamp.ts",
  "packages/contracts/package.json",
  "bun.lock",
];

function invocation(step: Step) {
  const { run, list, cwd, env, inputs, outputs, generator, kind } = step;
  return { run, list, cwd, env, inputs, outputs, generator, kind };
}

/** Each step of every entry, once: one step id is one invocation, and one output has one step. */
export function collectSteps(entries: Entry[]): { steps: PlannedStep[]; problems: Problem[] } {
  const byId = new Map<string, PlannedStep>();
  const producer = new Map<string, string>();
  const problems: Problem[] = [];
  for (const entry of entries) {
    for (const step of entry.steps) {
      const seen = byId.get(step.id);
      if (seen === undefined) {
        byId.set(step.id, { ...step, entries: [entry.file] });
        for (const output of step.outputs) {
          const other = producer.get(output.path);
          if (other === undefined) producer.set(output.path, step.id);
          else {
            problems.push({
              kind: "graph",
              entry: entry.id,
              file: output.path,
              message: `${output.path} is written by two steps, ${other} and ${step.id}: name one`,
            });
          }
        }
      } else if (!isDeepStrictEqual(invocation(seen), invocation(step))) {
        problems.push({
          kind: "graph",
          entry: entry.id,
          message: `step ${step.id} names two different invocations (${[...seen.entries, entry.file].join(", ")})`,
        });
      } else {
        seen.entries.push(entry.file);
      }
    }
  }
  return { steps: [...byId.values()], problems };
}

function words(text: string): string[] {
  return text.trim().split(/\s+/).filter(Boolean);
}

function command(text: string, root: string, out: string, overlay = ""): string[] {
  return words(text)
    .map((word) =>
      word.replaceAll("{src}", root).replaceAll("{out}", out).replaceAll("{overlay}", overlay)
    )
    .filter(Boolean);
}

function spawn(cmd: string[], cwd: string, env: Record<string, string> = {}) {
  const done = Bun.spawnSync({
    cmd,
    cwd,
    env: { ...process.env, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
  return {
    exitCode: done.exitCode,
    stdout: done.stdout.toString(),
    stderr: done.stderr.toString(),
  };
}

/** Every tool the steps start, named before any step runs when one is missing. A gen-go.ts step
 * needs `go`: with packages/envoy/go.mod in the tree, as the register's emitter steps require it,
 * the script formats through the gofmt of the toolchain that go.mod selects and refuses rather
 * than use the one on PATH (`packages/contracts/scripts/gen-go.ts#moduleGofmt`). */
export function missingTools(steps: Step[]): string[] {
  const needed = new Set<string>();
  for (const step of steps) {
    for (const text of [step.run, step.list ?? ""]) {
      const tool = words(text)[0];
      if (tool) needed.add(tool);
    }
    if (step.inputs.go_closure) needed.add("go");
    if (step.inputs.ts_closure) needed.add("bun");
    if (step.generator.kind === "script" && step.generator.script === GEN_GO_SCRIPT)
      needed.add("go");
  }
  return [...needed].filter((tool) => Bun.which(tool) === null).sort();
}

function namedTypeScript(
  text: string,
  cwd: string | undefined
): { path: string; forms: string[] }[] {
  return words(text)
    .flatMap((word) => word.split(/[=,]/))
    .filter((part) => TS_FILE.test(part))
    .map((part) => {
      const path = normalize(part.replace(/^\{(?:out|src)\}\//, ""));
      return { path, forms: [path, normalize(join(cwd ?? ".", path))] };
    });
}

/** The problems a run would stumble on, found before any step runs: a TypeScript file a step's
 * command names that is neither its `ts_closure`, one of its inputs nor one of its outputs (a
 * script it starts whose imports would then be neither ordered nor stamped), and a step input
 * that is a directory, or matches nothing and is no step's output. */
export function stepProblems(root: string, steps: PlannedStep[]): Problem[] {
  const produced = new Set(steps.flatMap((step) => step.outputs.map((output) => output.path)));
  const problems: Problem[] = [];
  for (const step of steps) {
    const fail = (message: string, file?: string) =>
      problems.push({ kind: "register", file, message: `step ${step.id}: ${message}` });
    const declared = (path: string) =>
      path === step.inputs.ts_closure ||
      step.outputs.some((output) => output.path === path) ||
      (step.inputs.paths ?? []).some((pattern) =>
        isGlob(pattern) ? expandGlob(root, pattern).includes(path) : pattern === path
      );
    for (const text of [step.run, step.list ?? ""]) {
      for (const { path, forms } of namedTypeScript(text, step.cwd)) {
        if (!forms.some(declared)) {
          fail(
            `it names ${path}, a TypeScript file its ts_closure, inputs and outputs do not name`,
            path
          );
        }
      }
    }
    const entry = step.inputs.ts_closure;
    if (entry !== undefined && !isFile(root, entry))
      fail(`its ts_closure ${entry} is no file`, entry);
    for (const pattern of step.inputs.paths ?? []) {
      if (isGlob(pattern)) {
        if (expandGlob(root, pattern).length === 0)
          fail(`its input ${pattern} matches nothing`, pattern);
      } else if (existsSync(join(root, pattern))) {
        if (!isFile(root, pattern)) {
          fail(`its input ${pattern} is a directory: name its files or a glob`, pattern);
        }
      } else if (!produced.has(pattern)) {
        fail(`its input ${pattern} matches nothing, and no step writes it`, pattern);
      }
    }
  }
  return problems;
}

function insideRoot(root: string, path: string): string | undefined {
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
function tsClosure(root: string, entry: string): string[] {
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
export function goDirectories(root: string, step: Step): GoDirectories {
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

/** The steps in dependency order: a step after each step whose output it reads, a step that
 * compiles Go after each step that writes into a directory its compile reads (goDirectories), and
 * within an entry its emitter before its generators. A cycle throws, naming its steps. */
export function orderSteps(
  entries: Entry[],
  steps: PlannedStep[],
  resolved: Map<string, Resolved>,
  go: Map<string, GoDirectories>
): PlannedStep[] {
  const producer = new Map<string, string>();
  for (const step of steps) for (const output of step.outputs) producer.set(output.path, step.id);
  const before = new Map<string, Set<string>>(steps.map((step) => [step.id, new Set<string>()]));
  for (const step of steps) {
    for (const file of resolved.get(step.id)?.files ?? []) {
      const from = producer.get(file);
      if (from !== undefined && from !== step.id) before.get(step.id)?.add(from);
    }
    const dirs = go.get(step.id);
    if (dirs === undefined) continue;
    for (const [path, from] of producer) {
      const read =
        dirs.packages.has(dirname(path)) ||
        dirs.embedded.some((root) => path === root || path.startsWith(`${root}/`));
      if (from !== step.id && read) before.get(step.id)?.add(from);
    }
  }
  for (const entry of entries) {
    const emitters = entry.steps.filter((step) => step.kind === "emitter").map((step) => step.id);
    for (const step of entry.steps.filter((step) => step.kind === "generator")) {
      for (const emitter of emitters) before.get(step.id)?.add(emitter);
    }
  }
  const ordered: PlannedStep[] = [];
  const done = new Set<string>();
  let remaining = [...steps];
  while (remaining.length > 0) {
    const ready = remaining.filter((step) =>
      [...(before.get(step.id) ?? [])].every((id) => done.has(id))
    );
    if (ready.length === 0) {
      throw new Error(
        `a cycle between steps ${remaining.map((step) => step.id).join(", ")}: each reads an output another writes`
      );
    }
    for (const step of ready) {
      ordered.push(step);
      done.add(step.id);
    }
    remaining = remaining.filter((step) => !done.has(step.id));
  }
  return ordered;
}

export interface RunOptions {
  mode: "write" | "check";
  /** Check mode only: compile Go through `-overlay` that maps each regenerated file over the
   * tree's. Off only to show what the overlay changes. */
  overlay?: boolean;
}

/** Runs each step in order with `{src}` the tree, `{out}` the output root and `{overlay}` the Go
 * overlay flag, and answers every output path written. */
export function runSteps(
  steps: PlannedStep[],
  root: string,
  out: string,
  options: RunOptions
): string[] {
  const written: string[] = [];
  for (const step of steps) {
    for (const output of step.outputs)
      mkdirSync(dirname(join(out, output.path)), { recursive: true });
    let overlay = "";
    if (options.mode === "check" && options.overlay !== false && written.length > 0) {
      const replace = Object.fromEntries(
        written.map((path) => [join(root, path), join(out, path)])
      );
      const file = join(out, ".contracts/overlay.json");
      mkdirSync(dirname(file), { recursive: true });
      writeFileSync(file, JSON.stringify({ Replace: replace }));
      overlay = `-overlay=${file}`;
    }
    const cmd = command(step.run, root, out, overlay);
    const done = spawn(cmd, join(root, step.cwd ?? "."), step.env);
    if (done.exitCode !== 0) {
      throw new Error(
        `step ${step.id} (${cmd.join(" ")}) exited ${done.exitCode}:\n${done.stderr}${done.stdout}`
      );
    }
    for (const output of step.outputs) {
      if (!existsSync(join(out, output.path)))
        throw new Error(`step ${step.id} wrote no ${output.path}`);
      written.push(output.path);
    }
  }
  return written;
}

function namedOutputs(entries: Entry[]): Map<string, string> {
  const named = new Map<string, string>();
  for (const entry of entries)
    for (const step of entry.steps)
      for (const output of step.outputs) named.set(output.path, entry.id ?? entry.file);
  return named;
}

function filesUnder(root: string, dir = ""): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(join(root, dir), { withFileTypes: true })) {
    const path = dir === "" ? entry.name : `${dir}/${entry.name}`;
    if (entry.isDirectory()) {
      if (path !== ".contracts") files.push(...filesUnder(root, path));
    } else files.push(path);
  }
  return files;
}

/** Every output a generator can write (`list`) and every file the run wrote, that no entry
 * names. Each in-repository script generator is asked whatever the register holds, so an entry
 * removed leaves its generator's outputs named here rather than unnamed by anything; a step's
 * own list is read where its `run` runs, whatever the register selects from it. A list that
 * fails or prints nothing makes its outputs unknown, which is a problem. */
export function inventory(
  root: string,
  out: string,
  steps: PlannedStep[],
  entries: Entry[]
): Problem[] {
  const named = namedOutputs(entries);
  const problems: Problem[] = [];
  const read = new Set<string>();
  const lists: { list: string; cwd?: string; env?: Record<string, string> }[] = [
    ...SCRIPT_GENERATORS.filter((script) => isFile(root, script)).map((script) => ({
      list: `bun ${script} --list-outputs`,
    })),
    ...steps.flatMap((step) =>
      step.list === undefined ? [] : [{ list: step.list, cwd: step.cwd, env: step.env }]
    ),
  ];
  for (const { list, cwd, env } of lists) {
    const key = JSON.stringify([list, cwd ?? ".", env ?? {}]);
    if (read.has(key)) continue;
    read.add(key);
    const listed = spawn(command(list, root, out), join(root, cwd ?? "."), env);
    if (listed.exitCode !== 0) {
      problems.push({
        kind: "inventory",
        message: `\`${list}\` exited ${listed.exitCode}, so its outputs are unknown: ${listed.stderr}`,
      });
      continue;
    }
    const paths = listed.stdout
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean);
    if (paths.length === 0) {
      problems.push({
        kind: "inventory",
        message: `\`${list}\` listed no output, so its outputs are unknown`,
      });
    }
    for (const path of paths.filter((path) => !named.has(path))) {
      problems.push({
        kind: "inventory",
        file: path,
        message: `no entry names this output, which \`${list}\` lists`,
      });
    }
  }
  for (const path of filesUnder(out).filter((path) => !named.has(path))) {
    problems.push({
      kind: "inventory",
      file: path,
      message: "no entry names this file, which the run wrote",
    });
  }
  return problems;
}

/** Go's mark of a generated file, which must stand on one line before the package clause. */
const GO_GENERATED = /^\/\/ Code generated .* DO NOT EDIT\.$/;

function hasGoHeader(text: string): boolean {
  for (const line of text.split("\n")) {
    if (GO_GENERATED.test(line)) return true;
    if (line.startsWith("package ")) return false;
  }
  return false;
}

/** Each committed output that differs from the scratch run's, and the commit rule
 * (docs/contracts.md): an output its entry marks `tracked` is tracked, with a reason and the
 * child that ends it; any other tracked output is a Go file, with Go's one-line header before its
 * package clause; every other output lies under GENERATED, which git ignores; and git tracks no
 * file under GENERATED that no entry names. */
export function drift(root: string, out: string, entries: Entry[]): Problem[] {
  const named = namedOutputs(entries);
  if (named.size === 0) return [];
  const listed = spawn(["git", "ls-files", "-z", "--", ...named.keys(), GENERATED], root);
  if (listed.exitCode !== 0) {
    return [
      {
        kind: "drift",
        message: `git ls-files exited ${listed.exitCode}, so which outputs are committed is unknown: ${listed.stderr}`,
      },
    ];
  }
  const tracked = new Set(listed.stdout.split("\0").filter(Boolean));
  const problems: Problem[] = [];
  for (const path of tracked) {
    if (!named.has(path)) {
      problems.push({
        kind: "tracking",
        file: path,
        message: `${path}: git tracks it, and no register entry names it: every file under ${GENERATED} is a build output, which git ignores`,
      });
    }
  }
  for (const entry of entries) {
    const fail = (kind: ProblemKind, file: string, message: string) =>
      problems.push({ kind, entry: entry.id, file, message: `${file}: ${message}` });
    for (const step of entry.steps) {
      for (const { path, tracked: mark } of step.outputs) {
        if (mark !== undefined) {
          if (!tracked.has(path))
            fail("tracking", path, `${entry.id} marks it tracked, and git does not track it`);
          if (mark.reason.trim() === "" || mark.child.trim() === "") {
            fail(
              "tracking",
              path,
              `${entry.id} marks it tracked with no reason or no child that ends it`
            );
          }
        } else if (path.endsWith(".go")) {
          if (tracked.has(path) && !hasGoHeader(readFileSync(join(root, path), "utf8"))) {
            fail(
              "header",
              path,
              "the committed Go file has no line `// Code generated ... DO NOT EDIT.` before its package clause"
            );
          }
        } else if (tracked.has(path)) {
          fail(
            "tracking",
            path,
            `git tracks it, and ${entry.id} marks it no tracked file: a generated file other than a Go file is a build output under ${GENERATED}, which git ignores`
          );
        } else if (!path.startsWith(GENERATED)) {
          fail("tracking", path, `a build output outside ${GENERATED}, which git ignores`);
        }
      }
    }
  }
  for (const path of tracked) {
    if (!named.has(path)) continue;
    const committed = existsSync(join(root, path)) ? readFileSync(join(root, path)) : undefined;
    if (committed === undefined || !committed.equals(readFileSync(join(out, path)))) {
      problems.push({
        kind: "drift",
        entry: named.get(path),
        file: path,
        message:
          "differs from what the command writes: run `bun run contracts` and commit the result",
      });
    }
  }
  return problems;
}

function releasePrefixes(root: string): Set<string> {
  const prefixes = new Set<string>();
  const dir = join(root, ".github/workflows");
  if (!existsSync(dir)) return prefixes;
  for (const name of readdirSync(dir).filter((name) => /\.ya?ml$/.test(name))) {
    for (const match of readFileSync(join(dir, name), "utf8").matchAll(RELEASE_CALL))
      prefixes.add(match[1] as string);
  }
  return prefixes;
}

const EXACT = /^\d+\.\d+\.\d+$/;

/** `text` as a regular expression that matches it and nothing else where it stands. */
function literal(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function pinProblem(root: string, step: Step): string | undefined {
  const { generator } = step;
  const pinFile = generator.pin ? join(root, generator.pin) : undefined;
  switch (generator.kind) {
    case "npm": {
      if (!generator.package || !pinFile || !existsSync(pinFile))
        return `npm generator ${generator.package ?? "(no package)"} names no package.json pin`;
      const version = dependencyVersion(
        JSON.parse(readFileSync(pinFile, "utf8")),
        generator.package
      );
      if (version === undefined) return `${generator.package} is not in ${generator.pin}`;
      if (!EXACT.test(version))
        return `${generator.package} is pinned as ${version} in ${generator.pin}, not an exact version`;
      return undefined;
    }
    case "go-library": {
      if (!generator.module || !pinFile || !existsSync(pinFile))
        return `Go library ${generator.module ?? "(no module)"} names no go.mod pin`;
      const required = new RegExp(
        `^\\s*(?:require\\s+)?${literal(generator.module)}\\s+v\\S+`,
        "m"
      );
      return required.test(readFileSync(pinFile, "utf8"))
        ? undefined
        : `${generator.module} is not required in ${generator.pin}`;
    }
    case "go-tool": {
      const tools = join(root, "tools/go.mod");
      if (!generator.module || !existsSync(tools))
        return `Go tool ${generator.module ?? "(no module)"} has no tools/go.mod`;
      const text = readFileSync(tools, "utf8");
      if (!new RegExp(`^\\s*tool\\s+${literal(generator.module)}(?=\\s|$)`, "m").test(text))
        return `${generator.module} has no tool directive in tools/go.mod`;
      return undefined;
    }
    case "script":
      if (
        !generator.script ||
        !(SCRIPT_GENERATORS as readonly string[]).includes(generator.script)
      ) {
        return `script ${generator.script ?? "(none)"} is not one of ${SCRIPT_GENERATORS.join(", ")}`;
      }
      return existsSync(join(root, generator.script))
        ? undefined
        : `script ${generator.script} does not exist`;
    case "toolchain":
      return pinFile && existsSync(pinFile)
        ? undefined
        : `toolchain ${generator.name ?? "(none)"} names no pin file`;
  }
}

function dependencyVersion(manifest: unknown, name: string): string | undefined {
  if (manifest === null || typeof manifest !== "object") return undefined;
  for (const field of ["dependencies", "devDependencies"]) {
    const dependencies: unknown = field in manifest ? Reflect.get(manifest, field) : undefined;
    const version: unknown =
      dependencies !== null && typeof dependencies === "object"
        ? Reflect.get(dependencies, name)
        : undefined;
    if (typeof version === "string") return version;
  }
  return undefined;
}

function placeName(place: Place): string {
  return place.repository === undefined ? place.path : `${place.repository}:${place.path}`;
}

const NO_ENTRY = `${REGISTER_DIR} holds no entry, so no generated output is named`;

/** The register's own rules: that it holds an entry at all, required fields, release prefixes,
 * paths that exist, pins and the Go-from-TypeScript exception. */
export function checkRegister(
  root: string,
  entries: Entry[],
  resolved: Map<string, Resolved>
): Problem[] {
  const problems: Problem[] = [];
  if (entries.length === 0)
    problems.push({ kind: "register", file: REGISTER_DIR, message: NO_ENTRY });
  const tagged = releasePrefixes(root);
  for (const entry of entries) {
    const id = entry.id ?? fileId(entry);
    const fail = (message: string, file?: string) =>
      problems.push({ kind: "register", entry: id, file, message: `${id}: ${message}` });
    if (entry.id !== fileId(entry))
      fail(`id ${entry.id ?? "(none)"} is not its file name ${entry.file}`);
    for (const field of ["family", "owner", "baseline_path", "compatibility"] as const) {
      if (entry[field] === undefined || entry[field] === "") fail(`no ${field}`);
    }
    for (const field of ["baseline_path", "compatibility"] as const) {
      const value = entry[field];
      if (typeof value === "object" && value.none.trim() === "") {
        fail(`${field} is {none: <reason>} with no reason`);
      }
    }
    if (!Array.isArray(entry.release) || entry.release.length === 0) fail("no release");
    for (const prefix of entry.release ?? []) {
      if (!tagged.has(prefix))
        fail(`release prefix ${prefix}: no release-push.sh call in .github/workflows tags it`);
    }
    if (!entry.source?.symbol) fail("no source symbol");
    else {
      const file = entry.source.symbol.split("#")[0];
      if (file === "" || expandGlob(root, file).length === 0)
        fail(`source symbol ${entry.source.symbol}: its file does not exist`, file);
    }
    if (!entry.source?.paths?.length) fail("no source paths");
    for (const pattern of entry.source?.paths ?? []) {
      if (expandGlob(root, pattern).length === 0)
        fail(`source path ${pattern} matches nothing`, pattern);
    }
    for (const [role, places] of [
      ["writer", entry.writers],
      ["reader", entry.readers],
    ] as const) {
      if (!Array.isArray(places)) {
        fail(`no ${role}s`);
        continue;
      }
      for (const place of places) {
        // A place in another repository is printed as one and never looked for here, nor are
        // its release prefixes, which that repository's workflows tag.
        if (!Array.isArray(place.releases)) fail(`${role} ${placeName(place)} has no releases`);
        if (place.repository !== undefined) continue;
        if (expandGlob(root, place.path).length === 0)
          fail(`${role} ${place.path} does not exist`, place.path);
        for (const prefix of place.releases ?? []) {
          if (!tagged.has(prefix))
            fail(
              `${role} ${place.path}: release prefix ${prefix}: no release-push.sh call tags it`
            );
        }
      }
    }
    for (const step of entry.steps) {
      const pin = pinProblem(root, step);
      if (pin !== undefined)
        problems.push({ kind: "pin", entry: id, message: `${id}: step ${step.id}: ${pin}` });
      const readsTypeScript = (resolved.get(step.id)?.files ?? []).some(
        (file) => TS_FILE.test(file) && file !== step.inputs.ts_closure
      );
      for (const output of step.outputs) {
        if (!output.path.endsWith(".go")) continue;
        const genGo = step.generator.kind === "script" && step.generator.script === GEN_GO_SCRIPT;
        const child = output.exception?.child;
        if (
          readsTypeScript &&
          !(genGo && child !== undefined && (GEN_GO_CHILDREN as readonly string[]).includes(child))
        ) {
          problems.push({
            kind: "pin",
            entry: id,
            file: output.path,
            message: `${output.path}: step ${step.id} writes Go from TypeScript; only a ${GEN_GO_SCRIPT} step whose output names the child that ends it (${GEN_GO_CHILDREN.join(", ")}) may`,
          });
        }
        if ((output.sources?.length ?? 0) > 1 && !output.multiple_sources?.child) {
          fail(
            `${output.path} has ${output.sources?.length} sources and names no child that ends that`,
            output.path
          );
        }
      }
    }
  }
  return problems;
}

export function formatProblems(problems: Problem[]): string {
  return problems
    .map((problem) => {
      const where =
        problem.kind === "drift" || problem.kind === "inventory"
          ? `${problem.file ?? ""}${problem.entry ? ` (entry ${problem.entry})` : ""}: `
          : "";
      return `contracts:check: ${problem.kind}: ${where}${problem.message}`;
    })
    .join("\n");
}

function describeEntry(entry: Entry): string {
  const place = (place: Place) =>
    `${place.repository === undefined ? place.path : `${placeName(place)} (external, not read)`} (releases: ${place.releases?.length ? place.releases.join(", ") : "none"})`;
  const reason = (value: string | { none: string } | undefined) =>
    typeof value === "object" ? `none (${value.none})` : value;
  const lines = [
    entry.id ?? entry.file,
    `  family: ${entry.family}`,
    `  owner: ${entry.owner}`,
    `  release: ${(entry.release ?? []).join(", ")}`,
    `  baseline_path: ${reason(entry.baseline_path)}`,
    `  source: ${entry.source?.symbol}`,
    `  compatibility: ${reason(entry.compatibility)}`,
  ];
  for (const step of entry.steps) {
    const generator =
      step.generator.package ??
      step.generator.module ??
      step.generator.script ??
      step.generator.name;
    for (const output of step.outputs) {
      const tracked = output.tracked
        ? `; tracked: ${output.tracked.reason} (child ${output.tracked.child})`
        : "";
      lines.push(
        `  output: ${output.path} (${step.kind} ${step.id}; ${step.generator.kind} ${generator}${tracked})`
      );
    }
  }
  for (const writer of entry.writers ?? []) lines.push(`  writer: ${place(writer)}`);
  for (const reader of entry.readers ?? []) lines.push(`  reader: ${place(reader)}`);
  return lines.join("\n");
}

function plan(root: string) {
  const entries = loadRegister(root, [REGISTER_DIR]);
  const { steps, problems } = collectSteps(entries);
  problems.push(...stepProblems(root, steps));
  return { entries, steps, problems };
}

function requireTools(steps: Step[]) {
  const missing = missingTools(steps);
  if (missing.length > 0) {
    throw new Error(
      `no ${missing.map((tool) => `\`${tool}\``).join(", ")} on PATH; the steps run them, so no step ran`
    );
  }
}

/** What the files and directory listings a write may read hold before its steps run: the sha256
 * of each file, and each directory's listing without the outputs a step writes. The files are each
 * register file, the command's own modules, every input the TypeScript and path reads name, each
 * file a go:embed pattern names, and every file in the listings of each Go package and embedded
 * directory the Go compiles read, which the stamp records (goDirectories). */
interface InputContents {
  files: Map<string, string>;
  listings: Map<string, string[]>;
}

function listingWithoutOutputs(
  root: string,
  dir: string,
  recursive: boolean,
  outputs: Set<string>
) {
  return listingLines(root, dir, recursive).filter(
    (line) => !outputs.has(`${dir}/${line.slice(2)}`)
  );
}

function inputContents(
  root: string,
  files: Iterable<string>,
  listings: Listing[],
  outputs: Set<string>
): InputContents {
  const read: InputContents = { files: new Map(), listings: new Map() };
  const add = (path: string) => {
    if (outputs.has(path) || read.files.has(path) || !isFile(root, path)) return;
    read.files.set(
      path,
      createHash("sha256")
        .update(readFileSync(join(root, path)))
        .digest("hex")
    );
  };
  for (const path of files) add(path);
  for (const { dir, recursive } of listings) {
    if (!statSync(join(root, dir), { throwIfNoEntry: false })?.isDirectory()) continue;
    const lines = listingLines(root, dir, recursive);
    for (const line of lines) if (line.startsWith("f ")) add(`${dir}/${line.slice(2)}`);
    read.listings.set(dir, listingWithoutOutputs(root, dir, recursive, outputs));
  }
  return read;
}

/** Writes every output into the tree, then the stamp of every input read. Nothing is written
 * when the register holds no entry, a step's inputs are wrong or a tool is missing, and no stamp
 * is written when an input changed while the steps ran: an input the stamp records then holds
 * other bytes than the outputs were made from. */
export function writeContracts(rootArg: string): string {
  const root = realpathSync(rootArg);
  const { entries, steps, problems } = plan(root);
  if (problems.length > 0) throw new Error(formatProblems(problems));
  if (entries.length === 0) throw new Error(NO_ENTRY);
  requireTools(steps);
  const outputs = new Set(steps.flatMap((step) => step.outputs.map((output) => output.path)));
  const before = resolveInputs(root, steps, { go: false });
  const goDirectories = goDirectoriesOf(root, steps);
  // A directory listed both by itself and every level down is read every level down, as the
  // stamp's listings merge it below.
  const watched = new Map<string, Listing>([
    [REGISTER_DIR, { dir: REGISTER_DIR, recursive: false }],
  ]);
  const embedFiles: string[] = [];
  for (const directories of goDirectories.values()) {
    for (const { dir, recursive } of directories.listings) {
      watched.set(dir, { dir, recursive: (watched.get(dir)?.recursive ?? false) || recursive });
    }
    embedFiles.push(...directories.embedFiles);
  }
  const readBefore = inputContents(
    root,
    [
      ...entries.map((entry) => entry.file),
      ...EXTRA_STAMP_INPUTS,
      ...[...before.values()].flatMap(({ files }) => files),
      ...embedFiles,
    ],
    [...watched.values()],
    outputs
  );
  runSteps(orderSteps(entries, steps, before, goDirectories), root, root, { mode: "write" });
  const resolved = resolveInputs(root, steps, { go: true });
  const files = new Set<string>(entries.map((entry) => entry.file));
  for (const path of EXTRA_STAMP_INPUTS) if (existsSync(join(root, path))) files.add(path);
  const listings = new Map<string, Listing>([
    [REGISTER_DIR, { dir: REGISTER_DIR, recursive: false }],
  ]);
  for (const { files: read, listings: listed } of resolved.values()) {
    for (const file of read) files.add(file);
    for (const listing of listed) {
      const seen = listings.get(listing.dir);
      listings.set(listing.dir, {
        dir: listing.dir,
        recursive: (seen?.recursive ?? false) || listing.recursive,
      });
    }
  }
  // The stamp is read first and compared after, so an input that changes between the two reads
  // is either in the stamp, and compared, or seen by the next freshness check.
  const stamp = readStampOf(root, [...files], [...listings.values()]);
  const changed: string[] = [];
  for (const [path, record] of Object.entries(stamp.files)) {
    if (outputs.has(path)) continue;
    const earlier = readBefore.files.get(path);
    if (earlier === undefined) changed.push(`${path} (added)`);
    else if (earlier !== record.sha256) changed.push(path);
  }
  for (const [dir, { recursive }] of Object.entries(stamp.listings)) {
    const earlier = readBefore.listings.get(dir) ?? [];
    if (!isDeepStrictEqual(earlier, listingWithoutOutputs(root, dir, recursive, outputs))) {
      changed.push(`listing of ${dir}`);
    }
  }
  if (changed.length > 0) {
    throw new Error(
      `an input changed while the command ran, so the outputs may come from its earlier bytes and no stamp was written: ${changed.join(", ")}. Run \`bun run contracts\` again.`
    );
  }
  return publishStamp(root, stamp);
}

/** Every problem `contracts:check` reports, with the steps run into a scratch directory. */
export async function checkContracts(
  rootArg: string,
  options: { overlay?: boolean } = {}
): Promise<Problem[]> {
  const root = realpathSync(rootArg);
  const { entries, steps, problems } = plan(root);
  if (problems.length > 0) return problems;
  requireTools(steps);
  const resolved = resolveInputs(root, steps, { go: false });
  const ordered = orderSteps(entries, steps, resolved, goDirectoriesOf(root, steps));
  const out = mkdtempSync(join(tmpdir(), "contracts-check-"));
  try {
    runSteps(ordered, root, out, { mode: "check", overlay: options.overlay });
    return [
      ...checkRegister(root, entries, resolved),
      ...inventory(root, out, ordered, entries),
      ...drift(root, out, entries),
    ];
  } finally {
    rmSync(out, { force: true, recursive: true });
  }
}

async function main(argv: string[]): Promise<number> {
  try {
    const { values } = parseArgs({
      args: argv,
      options: { root: { type: "string" }, check: { type: "boolean" } },
      strict: true,
      allowPositionals: false,
    });
    const root = realpathSync(values.root ?? DEFAULT_ROOT);
    if (!values.check) {
      const stamp = writeContracts(root);
      console.log(`contracts: wrote every output the register names, and ${relative(root, stamp)}`);
      return 0;
    }
    const problems = await checkContracts(root);
    console.log(loadRegister(root).map(describeEntry).join("\n"));
    if (problems.length > 0) {
      console.error(formatProblems(problems));
      console.error(
        `contracts:check: ${problems.length} problem${problems.length === 1 ? "" : "s"}`
      );
      return 1;
    }
    return 0;
  } catch (error) {
    console.error(`contracts: ${error instanceof Error ? error.message : String(error)}`);
    return 1;
  }
}

if (import.meta.main) process.exit(await main(process.argv.slice(2)));
