// The test-only copy that extensions/legion-one-module-omp.test.ts loads in a real Oh My Pi pane:
// the workspace packages the Envoy and Legion entries' graphs reach, copied into a scratch root
// with the checkout's layout, so each import specifier of a copied file resolves inside the copy as
// it resolves inside the checkout. Every copied executable source file carries one appended
// kind-neutral statement that writes a JSON line naming the physical file, `process.pid`, and the
// evaluating record's raw `Error().stack` to the file `EVAL_LOG` names each time Bun evaluates that
// module record. The record key (such as `?mtime=<n>`, `?omp-context=<n>`, `?omp-native-import`, or
// plain) comes from the evaluating frame in that stack rather than `import.meta.url`, so the
// statement works identically in ES modules, CommonJS files, and kind-open `.js` files.
// The copy's own `node_modules` are links to what the checkout's resolve to, except a copied
// workspace package, which links to its copy, and every other entry beside a copied package is a
// link to the checkout's: so a workspace import never leaves the copy, and any other import reaches
// the very file the checkout's does.
import { realpathSync } from "node:fs";
import {
  appendFile,
  cp,
  lstat,
  mkdir,
  readdir,
  readFile,
  realpath,
  symlink,
} from "node:fs/promises";
import { isBuiltin } from "node:module";
import * as path from "node:path";

/** The checkout this module is in: packages/pi-legion/test is three directories below its root. */
const CHECKOUT = realpathSync(path.resolve(import.meta.dir, "../../.."));

/** The variable that names the file the instrumented copies append their lines to. */
export const EVAL_LOG = "LEGION_TEST_EVAL_LOG";

/** Each entry, as a path from the root: the Envoy entry first, as `runLegionPane` loads them. */
export const ENVOY_ENTRY = "packages/pi-envoy/extensions/envoy.ts";
export const LEGION_ENTRY = "packages/pi-legion/extensions/legion.ts";
export const ENTRIES: readonly string[] = [ENVOY_ENTRY, LEGION_ENTRY];

/** The module whose records the pane test counts: every Envoy client the plugins build. */
export const TRANSPORT = "packages/envoy-client/src/transport.ts";

/** What a copied package directory leaves out: installs, builds and changelog fragments. */
const LEFT_OUT: readonly string[] = ["node_modules", "dist", ".changes"];

/** The files at the checkout's root that Bun's resolver reads, where the checkout has them. */
const ROOT_FILES = ["package.json", "tsconfig.json", "jsconfig.json", "bunfig.toml"];

/** The transpiler loader of each source extension, which also says what counts as source. */
const LOADERS: Readonly<Record<string, "ts" | "tsx" | "js" | "jsx">> = {
  ".ts": "ts",
  ".mts": "ts",
  ".cts": "ts",
  ".tsx": "tsx",
  ".js": "js",
  ".mjs": "js",
  ".cjs": "js",
  ".jsx": "jsx",
};

/** TypeScript declaration file suffixes, which are never executed or instrumented. */
const DECLARATION_SUFFIXES = [".d.ts", ".d.mts", ".d.cts"] as const;

/** Import kinds followed when enumerating linked dependencies outside the copy. */
const LINKED_IMPORT_KINDS: Readonly<Partial<Record<Bun.ImportKind, true>>> = {
  "import-statement": true,
  "dynamic-import": true,
  "require-call": true,
};

/** Whether `file` is a TypeScript declaration file (`.d.ts`, `.d.mts`, `.d.cts`). */
export function isDeclarationFile(file: string): boolean {
  const lower = file.toLowerCase();
  return DECLARATION_SUFFIXES.some((suffix) => lower.endsWith(suffix));
}

/** Whether `file` is an executable source file (`LOADERS` extension, excluding declarations). */
export function isExecutableSourceFile(file: string): boolean {
  return path.extname(file) in LOADERS && !isDeclarationFile(file);
}

/** The three mutually exclusive file populations under the copy's copied packages. */
export interface CopiedPopulations {
  /** Every copied executable source file (instrumented), sorted, as paths from the root. */
  readonly executable: readonly string[];
  /** Every copied declaration file (`.d.ts`, `.d.mts`, `.d.cts`, uninstrumented), sorted. */
  readonly declaration: readonly string[];
  /** Every other copied file (JSON, Markdown, assets/data, uninstrumented), sorted. */
  readonly other: readonly string[];
}

/** Linked dependency files reachable from the copy's executable files outside the copy root. */
export interface UnobservedLinkedPopulation {
  readonly count: number;
  readonly files: readonly string[];
}

/** A copy `buildOneModuleCopy` made. */
export interface OneModuleCopy {
  /** The checkout's root, its realpath. */
  readonly checkout: string;
  /** The scratch root the copy is in, its realpath: it holds the checkout's layout. */
  readonly root: string;
  /** Each copied workspace package's directory, as a path from either root, in the order found. */
  readonly packages: readonly string[];
  /** The root files copied, as paths from either root. */
  readonly rootFiles: readonly string[];
  /** The file populations inventory of the copied packages. */
  readonly populations: CopiedPopulations;
}

interface Manifest {
  readonly name?: unknown;
  readonly dependencies?: unknown;
  readonly devDependencies?: unknown;
  readonly workspaces?: unknown;
}

async function manifest(file: string): Promise<Manifest> {
  const parsed: unknown = JSON.parse(await readFile(file, "utf8"));
  if (typeof parsed !== "object" || parsed === null) throw new Error(`${file} is no JSON object`);
  return parsed;
}

/** Each workspace package of the checkout by its name: its directory, as a path from the root. */
async function workspacePackages(): Promise<Map<string, string>> {
  const root = await manifest(path.join(CHECKOUT, "package.json"));
  const patterns = Array.isArray(root.workspaces)
    ? root.workspaces
    : typeof root.workspaces === "object" &&
        root.workspaces !== null &&
        "packages" in root.workspaces &&
        Array.isArray(root.workspaces.packages)
      ? root.workspaces.packages
      : undefined;
  if (patterns === undefined) throw new Error(`${CHECKOUT}/package.json lists no workspaces`);
  const byName = new Map<string, string>();
  for (const pattern of patterns) {
    if (typeof pattern !== "string") {
      throw new Error(`a workspace pattern is no string: ${pattern}`);
    }
    const glob = new Bun.Glob(`${pattern}/package.json`);
    for (const found of glob.scanSync({ cwd: CHECKOUT, onlyFiles: true })) {
      const dir = path.dirname(found);
      const { name } = await manifest(path.join(CHECKOUT, found));
      if (typeof name !== "string") throw new Error(`${found} names no package`);
      byName.set(name, dir);
    }
  }
  return byName;
}

/**
 * The workspace packages the copy holds, as directories from the root: the package of each entry,
 * then every workspace package a held package's `dependencies` or `devDependencies` names,
 * transitively. A `@legion/` name that is no workspace package is refused: nothing outside the
 * workspace publishes one.
 */
async function packagesToCopy(): Promise<string[]> {
  const workspaces = await workspacePackages();
  const dirs = [...workspaces.values()];
  const owner = (file: string): string => {
    const found = dirs
      .filter((dir) => file.startsWith(`${dir}/`))
      .sort((a, b) => b.length - a.length)[0];
    if (found === undefined) throw new Error(`${file} is in no workspace package`);
    return found;
  };
  const held: string[] = [];
  const queue = ENTRIES.map(owner);
  for (let next = queue.shift(); next !== undefined; next = queue.shift()) {
    if (held.includes(next)) continue;
    held.push(next);
    const read = await manifest(path.join(CHECKOUT, next, "package.json"));
    const names = [read.dependencies, read.devDependencies].flatMap((field) =>
      typeof field === "object" && field !== null ? Object.keys(field) : []
    );
    for (const name of names) {
      const dir = workspaces.get(name);
      if (dir !== undefined) queue.push(dir);
      else if (name.startsWith("@legion/")) {
        throw new Error(`${next}/package.json names ${name}, which is no workspace package`);
      }
    }
  }
  return held;
}

/**
 * Makes `to` hold one link for each entry of the directory `from` (a `node_modules`), and for each
 * `@scope/name` under a scope directory: to the entry's realpath, or to its copy where that
 * realpath is a copied package's directory (`copies`, keyed by the checkout's realpath).
 */
async function linkNodeModules(
  from: string,
  to: string,
  copies: ReadonlyMap<string, string>
): Promise<void> {
  await mkdir(to, { recursive: true });
  for (const name of await readdir(from)) {
    const source = path.join(from, name);
    if (name.startsWith("@") && (await lstat(source)).isDirectory()) {
      await linkNodeModules(source, path.join(to, name), copies);
      continue;
    }
    const target = await realpath(source).catch((error: unknown) => {
      throw new Error(`${source} resolves to nothing: ${error}`);
    });
    await symlink(copies.get(target) ?? target, path.join(to, name));
  }
}

/**
 * The kind-neutral statement appended to every copied executable source file, `file` being its
 * path from the root. It contains no ES-only syntax (`import`, `export`, `import.meta`, top-level
 * `await`), no CommonJS syntax or identifier (`require`, `module`, `exports`, `__filename`,
 * `__dirname`), and no new top-level binding. Appending it at the end keeps hashbang lines and
 * directive prologues (`"use strict"`) first. When `EVAL_LOG` is unset it does nothing.
 */
export function evaluationStatement(file: string): string {
  const line = `globalThis.JSON.stringify({ file: ${JSON.stringify(file)}, pid: globalThis.process.pid, frame: new globalThis.Error().stack || "" }) + "\\n"`;
  return `\n;if (globalThis.process.env.${EVAL_LOG}) { globalThis.process.getBuiltinModule("node:fs").appendFileSync(globalThis.process.env.${EVAL_LOG}, ${line}); }\n`;
}

/** Appends the evaluation statement for `logicalFile` to `absolutePath`. */
export async function instrumentFile(absolutePath: string, logicalFile: string): Promise<void> {
  await appendFile(absolutePath, evaluationStatement(logicalFile));
}

/** Partitions every file under `packages` inside `root` (skipping `node_modules`) into executable
 *  source files, declaration files, and other data/asset files. */
async function collectCopiedPopulations(
  root: string,
  packages: readonly string[]
): Promise<CopiedPopulations> {
  const executable: string[] = [];
  const declaration: string[] = [];
  const other: string[] = [];
  const walk = async (dir: string): Promise<void> => {
    for (const entry of await readdir(path.join(root, dir), { withFileTypes: true })) {
      const file = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        if (entry.name !== "node_modules") await walk(file);
      } else if (isDeclarationFile(entry.name)) {
        declaration.push(file);
      } else if (entry.isFile() && path.extname(entry.name) in LOADERS) {
        executable.push(file);
      } else {
        other.push(file);
      }
    }
  };
  for (const dir of packages) await walk(dir);
  executable.sort();
  declaration.sort();
  other.sort();
  return { executable, declaration, other };
}

/**
 * Builds the copy in `root`, an empty directory that exists: the checkout with each package of
 * `packagesToCopy` replaced by a copy of it. Each such package is copied whole but its
 * `node_modules`, `dist` and `.changes`, and so are the root files Bun's resolver reads. Every
 * other entry of a directory on the way to a copied package is a link to the checkout's, so an
 * import that leaves the copied packages (packages/dispatch/e2e's `../web/`, the root's `scripts/`
 * that pi-legion's scenarios import) reaches the very file the checkout's reaches; a dot entry
 * (`.git`, `.jj`, `.github`) holds no module and is left out. Each `node_modules` at the root, in a
 * copied package or in a directory between one and the root, wherever the checkout has one, is
 * made of links (`linkNodeModules`). Every copied executable source file ends with its evaluation
 * statement (`instrumentFile`).
 */
export async function buildOneModuleCopy(root: string): Promise<OneModuleCopy> {
  const into = await realpath(root);
  const packages = await packagesToCopy();
  const copies = new Map<string, string>();
  for (const dir of packages) {
    const from = path.join(CHECKOUT, dir);
    copies.set(await realpath(from), path.join(into, dir));
    await mkdir(path.join(into, dir), { recursive: true });
    for (const name of await readdir(from)) {
      if (LEFT_OUT.includes(name)) continue;
      await cp(path.join(from, name), path.join(into, dir, name), {
        recursive: true,
        verbatimSymlinks: true,
      });
    }
  }
  const rootFiles: string[] = [];
  for (const name of ROOT_FILES) {
    const from = path.join(CHECKOUT, name);
    if (!(await lstat(from).catch(() => undefined))?.isFile()) continue;
    await cp(from, path.join(into, name));
    rootFiles.push(name);
  }
  const ways = [".", ...packages.flatMap((dir) => withAncestors(path.dirname(dir)))];
  for (const way of new Set(ways)) {
    for (const name of await readdir(path.join(CHECKOUT, way))) {
      const entry = path.join(way, name);
      const held = packages.includes(entry) || ways.includes(entry) || rootFiles.includes(entry);
      if (held || name.startsWith(".") || name === "node_modules") continue;
      await symlink(await realpath(path.join(CHECKOUT, entry)), path.join(into, entry));
    }
  }
  const linked = new Set<string>();
  for (const dir of [".", ...packages.flatMap(withAncestors)]) {
    if (linked.has(dir)) continue;
    linked.add(dir);
    const from = path.join(CHECKOUT, dir, "node_modules");
    if (!(await lstat(from).catch(() => undefined))?.isDirectory()) continue;
    await linkNodeModules(from, path.join(into, dir, "node_modules"), copies);
  }
  const populations = await collectCopiedPopulations(into, packages);
  const batchSize = 64;
  for (let i = 0; i < populations.executable.length; i += batchSize) {
    await Promise.all(
      populations.executable
        .slice(i, i + batchSize)
        .map((file) => instrumentFile(path.join(into, file), file))
    );
  }
  return { checkout: CHECKOUT, root: into, packages, rootFiles, populations };
}

/** Re-walks the copy's packages and returns its three file populations. */
export async function copiedPopulations(copy: OneModuleCopy): Promise<CopiedPopulations> {
  return collectCopiedPopulations(copy.root, copy.packages);
}

/** `dir` and each directory above it, up to and without the root. */
function withAncestors(dir: string): string[] {
  const dirs: string[] = [];
  for (let at = dir; at !== "." && at !== ""; at = path.dirname(at)) dirs.push(at);
  return dirs;
}

/** Every source file of the copy's packages, as a path from the root, its `node_modules` left out:
 *  each file `LOADERS` names an extension of. */
export async function copiedSourceFiles(copy: OneModuleCopy): Promise<string[]> {
  const files: string[] = [];
  const walk = async (dir: string): Promise<void> => {
    for (const entry of await readdir(path.join(copy.root, dir), { withFileTypes: true })) {
      const file = path.join(dir, entry.name);
      if (entry.isDirectory() && entry.name !== "node_modules") await walk(file);
      else if (entry.isFile() && path.extname(entry.name) in LOADERS) files.push(file);
    }
  };
  for (const dir of copy.packages) await walk(dir);
  return files.sort();
}

/** `Bun.Transpiler().scanImports` of `file`'s text, with the loader its extension names. A first
 *  line that is a hashbang, which the transpiler refuses and the runtime skips, is blanked. */
function scanImports(file: string, text: string): Bun.Import[] {
  const loader = LOADERS[path.extname(file)];
  if (loader === undefined) throw new Error(`${file} is no source file`);
  return new Bun.Transpiler({ loader }).scanImports(text.replace(/^#![^\n]*/, ""));
}

/** Whether `specifier` names a module of the runtime rather than a file. */
function isRuntimeModule(specifier: string): boolean {
  return specifier === "bun" || specifier.startsWith("bun:") || isBuiltin(specifier);
}

/** The file `specifier` resolves to from `dir`, its realpath, or the resolver's refusal. A query
 *  (`./envoy.ts?case`, a module record of its own at run time) names the file before it. */
function resolved(specifier: string, dir: string): { file: string } | { refused: string } {
  try {
    return { file: realpathSync(Bun.resolveSync(specifier.replace(/\?.*$/s, ""), dir)) };
  } catch (error) {
    return { refused: String(error) };
  }
}

/** Where a copy's import should land for a checkout's target: inside the copy for a file the copy
 *  holds (a workspace package's or a root file), and the same file for any other. */
function intoCopy(copy: OneModuleCopy, target: string): string {
  const relative = path.relative(copy.checkout, target);
  const held =
    copy.rootFiles.includes(relative) ||
    copy.packages.some((dir) => relative === dir || relative.startsWith(`${dir}/`));
  return held ? path.join(copy.root, relative) : target;
}

/** One way a copied file differs from its original in what it imports. */
export interface ImportDifference {
  readonly file: string;
  readonly specifier?: string;
  readonly original: string;
  readonly copy: string;
}

/** What `compareCopyImports` found over every copied source file. */
export interface CopyComparison {
  /** The source files compared. */
  readonly files: number;
  /** The specifiers resolved from both sides, the runtime's own modules left out. */
  readonly resolved: number;
  /** Each `file: specifier` neither side resolves, with the original's refusal. */
  readonly unresolvedInBoth: readonly string[];
  /** Every scan that threw, every two scans that differ, and every specifier whose target
   *  differs; empty when the copy keeps every import of the original. */
  readonly differences: readonly ImportDifference[];
}

/**
 * For every copied source file, compares `scanImports` of the copy with that of the original,
 * and resolves each specifier the runtime does not provide with `Bun.resolveSync` from both: the
 * copy's target must be the original's moved into the copy (`intoCopy`), and a specifier the
 * original does not resolve must not resolve from the copy either.
 */
export async function compareCopyImports(copy: OneModuleCopy): Promise<CopyComparison> {
  const files = await copiedSourceFiles(copy);
  const differences: ImportDifference[] = [];
  const unresolvedInBoth: string[] = [];
  let count = 0;
  for (const file of files) {
    const originalFile = path.join(copy.checkout, file);
    const copyFile = path.join(copy.root, file);
    let originalScan: Bun.Import[];
    let copyScan: Bun.Import[];
    try {
      originalScan = scanImports(file, await readFile(originalFile, "utf8"));
      copyScan = scanImports(file, await readFile(copyFile, "utf8"));
    } catch (error) {
      differences.push({ file, original: "scanImports threw", copy: String(error) });
      continue;
    }
    if (!Bun.deepEquals(originalScan, copyScan)) {
      differences.push({
        file,
        original: JSON.stringify(originalScan),
        copy: JSON.stringify(copyScan),
      });
      continue;
    }
    for (const specifier of new Set(originalScan.map((found) => found.path))) {
      if (isRuntimeModule(specifier)) continue;
      count += 1;
      const original = resolved(specifier, path.dirname(originalFile));
      const fromCopy = resolved(specifier, path.dirname(copyFile));
      if ("refused" in original) {
        if ("refused" in fromCopy) unresolvedInBoth.push(`${file}: ${specifier}`);
        else differences.push({ file, specifier, original: original.refused, copy: fromCopy.file });
        continue;
      }
      const expected = intoCopy(copy, original.file);
      const got = "refused" in fromCopy ? fromCopy.refused : fromCopy.file;
      if (got !== expected) {
        differences.push({ file, specifier, original: original.file, copy: got });
      }
    }
  }
  return { files: files.length, resolved: count, unresolvedInBoth, differences };
}

/**
 * The chain of static imports (`import` and `export … from` statements, scanImports'
 * `import-statement`) by which the copy's `from` reaches its `to`, each a path from the root,
 * `from` first and `to` last; undefined when none does. It follows only files the copy holds, the
 * files the loader rewrites as the extension's own, and no dynamic import, which a load does not
 * evaluate before the extension runs.
 */
export async function staticImportChain(
  copy: OneModuleCopy,
  from: string,
  to: string
): Promise<readonly string[] | undefined> {
  const cameFrom = new Map<string, string | undefined>([[from, undefined]]);
  const queue = [from];
  for (let file = queue.shift(); file !== undefined; file = queue.shift()) {
    if (file === to) {
      const chain: string[] = [];
      for (let at: string | undefined = file; at !== undefined; at = cameFrom.get(at)) {
        chain.unshift(at);
      }
      return chain;
    }
    const absolute = path.join(copy.root, file);
    for (const found of scanImports(file, await readFile(absolute, "utf8"))) {
      if (found.kind !== "import-statement" || isRuntimeModule(found.path)) continue;
      const target = resolved(found.path, path.dirname(absolute));
      if ("refused" in target || !target.file.startsWith(`${copy.root}/`)) continue;
      const next = path.relative(copy.root, target.file);
      if (cameFrom.has(next) || !(path.extname(next) in LOADERS)) continue;
      cameFrom.set(next, file);
      queue.push(next);
    }
  }
  return undefined;
}

/**
 * Lists the linked dependency files the copy cannot observe: starting from every copied executable
 * file, follows static imports, `export … from`, literal dynamic `import()` and literal
 * `require()` (`scanImports` and `Bun.resolveSync`) to every target resolving outside `copy.root`
 * (linked `node_modules` or other linked checkout entries), and transitively follows those targets'
 * own literal imports while they stay outside `copy.root`. Paths inside `copy.checkout` are
 * returned relative to `copy.checkout`; any target outside `copy.checkout` keeps its realpath.
 */
export async function unobservedLinkedFiles(
  copy: OneModuleCopy
): Promise<UnobservedLinkedPopulation> {
  const outsideByRealpath = new Set<string>();
  const queue: string[] = [];

  const scanAndEnqueue = async (absoluteFile: string): Promise<void> => {
    if (!isExecutableSourceFile(absoluteFile)) return;
    const text = await readFile(absoluteFile, "utf8");
    for (const found of scanImports(absoluteFile, text)) {
      if (!LINKED_IMPORT_KINDS[found.kind] || isRuntimeModule(found.path)) continue;
      const target = resolved(found.path, path.dirname(absoluteFile));
      if ("refused" in target) continue;
      if (target.file === copy.root || target.file.startsWith(`${copy.root}/`)) continue;
      if (!outsideByRealpath.has(target.file)) {
        outsideByRealpath.add(target.file);
        queue.push(target.file);
      }
    }
  };

  for (const file of copy.populations.executable) {
    await scanAndEnqueue(path.join(copy.root, file));
  }
  for (let i = 0; i < queue.length; i += 1) {
    const next = queue[i];
    if (next !== undefined) await scanAndEnqueue(next);
  }

  const files = [...outsideByRealpath]
    .map((target) =>
      target.startsWith(`${copy.checkout}/`) ? path.relative(copy.checkout, target) : target
    )
    .sort();
  return { count: files.length, files };
}
