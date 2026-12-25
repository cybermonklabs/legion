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

const CHECKOUT = realpathSync(path.resolve(import.meta.dir, "../../.."));

export const EVAL_LOG = "LEGION_TEST_EVAL_LOG";

export const ENVOY_ENTRY = "packages/pi-envoy/extensions/envoy.ts";
export const LEGION_ENTRY = "packages/pi-legion/extensions/legion.ts";
export const ENTRIES: readonly string[] = [ENVOY_ENTRY, LEGION_ENTRY];

export const TRANSPORT = "packages/envoy-client/src/transport.ts";

const LEFT_OUT: readonly string[] = ["node_modules", "dist", ".changes"];

const ROOT_FILES = ["package.json", "tsconfig.json", "jsconfig.json", "bunfig.toml"];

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

const DECLARATION_SUFFIXES = [".d.ts", ".d.mts", ".d.cts"] as const;

const LINKED_IMPORT_KINDS: Readonly<Partial<Record<Bun.ImportKind, true>>> = {
  "import-statement": true,
  "dynamic-import": true,
  "require-call": true,
};

export function isDeclarationFile(file: string): boolean {
  const lower = file.toLowerCase();
  return DECLARATION_SUFFIXES.some((suffix) => lower.endsWith(suffix));
}

export function isExecutableSourceFile(file: string): boolean {
  return path.extname(file) in LOADERS && !isDeclarationFile(file);
}

export interface CopiedPopulations {
  readonly executable: readonly string[];
  readonly declaration: readonly string[];
  readonly other: readonly string[];
}

export interface UnobservedLinkedPopulation {
  readonly count: number;
  readonly files: readonly string[];
}

export interface OneModuleCopy {
  readonly checkout: string;
  readonly root: string;
  readonly packages: readonly string[];
  readonly rootFiles: readonly string[];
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

export function evaluationStatement(file: string): string {
  const line = `globalThis.JSON.stringify({ file: ${JSON.stringify(file)}, pid: globalThis.process.pid, frame: new globalThis.Error().stack || "" }) + "\\n"`;
  return `\n;if (globalThis.process.env.${EVAL_LOG}) { globalThis.process.getBuiltinModule("node:fs").appendFileSync(globalThis.process.env.${EVAL_LOG}, ${line}); }\n`;
}

export async function instrumentFile(absolutePath: string, logicalFile: string): Promise<void> {
  await appendFile(absolutePath, evaluationStatement(logicalFile));
}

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

export async function copiedPopulations(copy: OneModuleCopy): Promise<CopiedPopulations> {
  return collectCopiedPopulations(copy.root, copy.packages);
}

function withAncestors(dir: string): string[] {
  const dirs: string[] = [];
  for (let at = dir; at !== "." && at !== ""; at = path.dirname(at)) dirs.push(at);
  return dirs;
}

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

function scanImports(file: string, text: string): Bun.Import[] {
  const loader = LOADERS[path.extname(file)];
  if (loader === undefined) throw new Error(`${file} is no source file`);
  return new Bun.Transpiler({ loader }).scanImports(text.replace(/^#![^\n]*/, ""));
}

function isRuntimeModule(specifier: string): boolean {
  return specifier === "bun" || specifier.startsWith("bun:") || isBuiltin(specifier);
}

function resolved(specifier: string, dir: string): { file: string } | { refused: string } {
  try {
    return { file: realpathSync(Bun.resolveSync(specifier.replace(/\?.*$/s, ""), dir)) };
  } catch (error) {
    return { refused: String(error) };
  }
}

function intoCopy(copy: OneModuleCopy, target: string): string {
  const relative = path.relative(copy.checkout, target);
  const held =
    copy.rootFiles.includes(relative) ||
    copy.packages.some((dir) => relative === dir || relative.startsWith(`${dir}/`));
  return held ? path.join(copy.root, relative) : target;
}

export interface ImportDifference {
  readonly file: string;
  readonly specifier?: string;
  readonly original: string;
  readonly copy: string;
}

export interface CopyComparison {
  readonly files: number;
  readonly resolved: number;
  readonly unresolvedInBoth: readonly string[];
  readonly differences: readonly ImportDifference[];
}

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
