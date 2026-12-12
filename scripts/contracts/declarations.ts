// Both current sources and immutable historical sources use the same declaration parsers.
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, posix, resolve } from "node:path";
import ts from "typescript";
import {
  type Declaration,
  fileLinks,
  Modules,
  type ScanRequest,
  type ScanResult,
  scanTypeScript,
} from "../../packages/contracts/scripts/contracts-scan";
import { BASE_REF, type Base, baseTexts } from "./base";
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

/** Both halves over `files`. Where `request` names targets, the Go half's declarations are
 * those of the targets, as the TypeScript half's are; every Go file is still read, so a
 * package's other files still resolve its types. */
export function scanDeclarations(
  root: string,
  files: readonly string[],
  request: ScanRequest
): ScanResult {
  const typescript = scanTypeScript(root, files, request);
  const go = goScan(
    root,
    files.filter((file) => file.endsWith(".go")),
    { names: request.names, requirements: request.requirements, listed: request.listed }
  );
  if (typeof go === "string") throw new Error(go);
  const targets = request.targets === undefined ? undefined : new Set(request.targets);
  return {
    files: typescript.files + go.files,
    declarations: [
      ...typescript.declarations,
      ...(targets === undefined
        ? go.declarations
        : go.declarations.filter((declaration) => targets.has(declaration.path))),
    ],
    failures: [...typescript.failures, ...go.failures],
  };
}

/** Reads source bytes through `git cat-file --batch`, one wave of newly reached files at a time.
 * Empty requirements retain every structural occurrence, including one whose members differ from
 * the head's schemas. Workspace manifests preserve the scanner's distinction between repository
 * imports and external packages. Only the requested files are reported; the files they import
 * are read, so a parse failure in any of them still fails the read. */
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
    const texts = new Map<string, string>();
    const read = new Set<string>();
    /** Reads each of `wave` no earlier wave read into the scratch tree, in one git process. */
    const readWave = (wave: Iterable<string>) => {
      const unread = [...wave].filter((path) => !read.has(path));
      for (const path of unread) read.add(path);
      for (const [path, text] of baseTexts(base, unread)) {
        mkdirSync(dirname(join(scratch, path)), { recursive: true });
        writeFileSync(join(scratch, path), text);
        texts.set(path, text);
      }
    };
    readWave(selected);
    const modules = new Modules(
      scratch,
      tree,
      new Set(tree.filter((path) => MODULE_FILE.test(path)))
    );
    const imported = new Map<string, string[]>();
    /** The files of the base that the module `path` imports, in the order it names them. */
    const importsOf = (path: string, text: string): string[] => {
      let found = imported.get(path);
      if (found === undefined) {
        found = [];
        const links = fileLinks(ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true));
        for (const name of [...links.modules, ...links.types]) {
          const dependency = modules.resolve(path, name);
          if (dependency !== undefined && present.has(dependency)) found.push(dependency);
        }
        for (const name of links.paths) {
          const target = posix.normalize(posix.join(posix.dirname(path), name));
          for (const candidate of [target, `${target}.ts`, `${target}.tsx`, `${target}.d.ts`]) {
            if (present.has(candidate)) {
              found.push(candidate);
              break;
            }
          }
        }
        imported.set(path, found);
      }
      return found;
    };
    const inherited = new Map<string, string[]>();
    /** The configurations of the base that the configuration `path` extends by relative path. */
    const extendsOf = (path: string, text: string): string[] => {
      let found = inherited.get(path);
      if (found === undefined) {
        found = [];
        const parsed = ts.parseConfigFileTextToJson(path, text).config;
        const named: unknown = parsed?.extends;
        for (const name of typeof named === "string"
          ? [named]
          : Array.isArray(named)
            ? named
            : []) {
          if (typeof name !== "string" || !name.startsWith(".")) continue;
          const target = posix.normalize(posix.join(posix.dirname(path), name));
          if (present.has(target)) found.push(target);
          else if (present.has(`${target}.json`)) found.push(`${target}.json`);
        }
        inherited.set(path, found);
      }
      return found;
    };
    // A literal's SchemaApi or zod type can live in another immutable source file, also behind a
    // JavaScript re-export. Copy only the import closure, never borrow a live workspace
    // declaration for a historical source. Each pass walks the closure over the files read so
    // far, in the order a file-by-file walk takes, and names the files it reaches that are not
    // yet read; the next wave reads them all. A pass that reaches no unread file is the closure.
    const closure = (): { files: string[]; unread: Set<string> } => {
      const files: string[] = [];
      const held = new Set<string>();
      const unread = new Set<string>();
      const materialize = (path: string) => {
        if (held.has(path)) return;
        if (!read.has(path)) unread.add(path);
        else if (texts.has(path)) {
          held.add(path);
          files.push(path);
        }
      };
      for (const path of selected) materialize(path);
      const configs = new Set<string>();
      const configuration = (path: string) => {
        if (configs.has(path)) return;
        configs.add(path);
        materialize(path);
        const text = texts.get(path);
        if (text === undefined) return;
        for (const target of extendsOf(path, text)) configuration(target);
      };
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
        for (const dependency of importsOf(path, texts.get(path) as string))
          materialize(dependency);
      }
      return { files, unread };
    };
    let walked = closure();
    while (walked.unread.size > 0) {
      readWave(walked.unread);
      walked = closure();
    }
    const found = scanDeclarations(scratch, walked.files, {
      names,
      requirements: [[]],
      targets: [...requested],
    });
    if (found.failures.length > 0)
      throw new Error(
        found.failures.map((failure) => `${ref}:${failure.path}: ${failure.message}`).join("\n")
      );
    return found.declarations;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}
