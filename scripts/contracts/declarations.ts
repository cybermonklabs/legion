// Both current sources and immutable historical sources use the same declaration parsers.
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, posix, resolve } from "node:path";
import ts from "typescript";
import {
  type Declaration,
  Modules,
  type ScanRequest,
  type ScanResult,
  scanTypeScript,
} from "../../packages/contracts/scripts/contracts-scan";
import { BASE_REF, type Base, baseText } from "./base";
import { spawn } from "./spawn";

const COMMAND_ROOT = resolve(import.meta.dir, "../..");
/** The TypeScript and JavaScript modules an import closure may pass through. A JavaScript file
 * is not scanned, but a TypeScript program with allowJs resolves types through its imports. */
const MODULE_FILE = /\.(?:[cm]?[jt]s|[jt]sx)$/;

/** The Go half, executed from the command's pinned tools module, not a snapshot's tooling. */
export function goScan(root: string, files: string[], request: ScanRequest): ScanResult | string {
  if (files.length === 0) return { files: 0, declarations: [], failures: [] };
  const ran = spawn(
    ["go", "-C", "tools", "run", "./contractscan", root],
    COMMAND_ROOT,
    { GOWORK: "off" },
    JSON.stringify({ ...request, files })
  );
  if (ran.exitCode !== 0)
    return `GOWORK=off go -C tools run ./contractscan exited ${ran.exitCode}: ${ran.stderr.trim()}`;
  try {
    return JSON.parse(ran.stdout) as ScanResult;
  } catch (error) {
    return `GOWORK=off go -C tools run ./contractscan printed no JSON result: ${error instanceof Error ? error.message : String(error)}`;
  }
}

export function scanDeclarations(
  root: string,
  files: readonly string[],
  request: ScanRequest
): ScanResult {
  const typescript = scanTypeScript(root, files, request);
  const go = goScan(
    root,
    files.filter((file) => file.endsWith(".go")),
    request
  );
  if (typeof go === "string") throw new Error(go);
  return {
    files: typescript.files + go.files,
    declarations: [...typescript.declarations, ...go.declarations],
    failures: [...typescript.failures, ...go.failures],
  };
}

/** Reads source bytes through git show. Empty requirements retain every structural occurrence,
 * including one whose members differ from the head's schemas. Workspace manifests preserve
 * the scanner's distinction between repository imports and external packages. */
export function declarationsAt(
  base: Base,
  paths: Iterable<string>,
  names: readonly string[]
): Declaration[] {
  const scratch = mkdtempSync(join(tmpdir(), "contracts-source-snapshot-"));
  const ref = base.ref ?? BASE_REF;
  try {
    const requested = new Set(paths);
    const selected = new Set(requested);
    const listed = spawn(["git", "ls-tree", "-rz", "--name-only", base.commit], base.root);
    if (listed.exitCode !== 0)
      throw new Error(`git ls-tree ${ref} exited ${listed.exitCode}: ${listed.stderr}`);
    const tree = listed.stdout.split("\0").filter(Boolean);
    const present = new Set(tree);
    for (const file of tree)
      if (file === "package.json" || file.endsWith("/package.json")) selected.add(file);
    const files: string[] = [];
    const texts = new Map<string, string>();
    const materialize = (path: string) => {
      if (texts.has(path)) return;
      const text = baseText(base, path);
      if (text === undefined) return;
      mkdirSync(dirname(join(scratch, path)), { recursive: true });
      writeFileSync(join(scratch, path), text);
      texts.set(path, text);
      files.push(path);
    };
    for (const path of selected) materialize(path);
    const configs = new Set<string>();
    const configuration = (path: string) => {
      if (configs.has(path)) return;
      configs.add(path);
      materialize(path);
      const text = texts.get(path);
      if (text === undefined) return;
      const parsed = ts.parseConfigFileTextToJson(path, text).config;
      const inherited: unknown = parsed?.extends;
      for (const name of typeof inherited === "string"
        ? [inherited]
        : Array.isArray(inherited)
          ? inherited
          : []) {
        if (typeof name !== "string" || !name.startsWith(".")) continue;
        const target = posix.normalize(posix.join(posix.dirname(path), name));
        if (present.has(target)) configuration(target);
        else if (present.has(`${target}.json`)) configuration(`${target}.json`);
      }
    };
    const modules = new Modules(
      scratch,
      tree,
      new Set(tree.filter((path) => MODULE_FILE.test(path)))
    );
    // A literal's SchemaApi or zod type can live in another immutable source file, also behind a
    // JavaScript re-export. Copy only the import closure, never borrow a live workspace
    // declaration for a historical source.
    for (let index = 0; index < files.length; index++) {
      const path = files[index] as string;
      if (!MODULE_FILE.test(path)) continue;
      for (let dir = posix.dirname(path); ; dir = posix.dirname(dir)) {
        const config = dir === "." ? "tsconfig.json" : `${dir}/tsconfig.json`;
        if (present.has(config)) {
          configuration(config);
          break;
        }
        if (dir === ".") break;
      }
      const text = texts.get(path) as string;
      for (const imported of ts.preProcessFile(text, true, true).importedFiles) {
        const dependency = modules.resolve(path, imported.fileName);
        if (dependency !== undefined && present.has(dependency)) materialize(dependency);
      }
    }
    const found = scanDeclarations(scratch, files, { names, requirements: [[]] });
    if (found.failures.length > 0)
      throw new Error(
        found.failures.map((failure) => `${ref}:${failure.path}: ${failure.message}`).join("\n")
      );
    return found.declarations.filter((declaration) => requested.has(declaration.path));
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}
