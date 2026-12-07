// The bridge of legion-carry's specifier pass (tools/moves/internal/tsbridge embeds and runs it):
// TypeScript's parser and module resolution, and Bun's resolution, behind one JSON request per
// line on standard input and one JSON answer per line on standard output, in order.
//
//   bun --no-install bridge.ts <typescript.js>
//
// {"op":"parse","path":P,"source":<base64 bytes>} answers the relative specifiers of the file,
// {"specifiers":[...],"diagnostics":[...]}. {"op":"resolve","root":R,"importer":I,"specifier":S,
// "form":F} resolves the specifier S of the form F that the file I (a path relative to the tree at
// the absolute path R) holds: {"api":"module",...} for a module specifier, {"api":"url",...} for a
// new URL one. A request that fails answers {"error":"..."}.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
// Only TypeScript's types: the module itself is the typescript.js the command line names.
import type * as TS from "typescript";

type TypeScript = typeof TS;

/** A form of relative specifier, as the carry names it. */
type Form =
  | "import"
  | "export"
  | "import-call"
  | "require"
  | "mock-module"
  | "import-type"
  | "import-equals"
  | "new-url";

/** TypeScript's typings leave out the syntax errors createSourceFile keeps on the file. */
interface ParsedSourceFile extends TS.SourceFile {
  readonly parseDiagnostics?: readonly TS.DiagnosticWithLocation[];
}

const tsPath = process.argv[2];
if (!tsPath) {
  process.stderr.write("usage: bridge.ts <typescript.js>\n");
  process.exit(2);
}
// The path is chosen at run time, so a static import cannot name it.
const tsModule: TypeScript & { readonly default?: TypeScript } = await import(
  pathToFileURL(tsPath).href
);
const ts: TypeScript = tsModule.default ?? tsModule;

function scriptKindFor(filePath: string): TS.ScriptKind {
  if (filePath.endsWith(".tsx")) {
    return ts.ScriptKind.TSX;
  }
  if (filePath.endsWith(".jsx")) {
    return ts.ScriptKind.JSX;
  }
  if (filePath.endsWith(".js") || filePath.endsWith(".mjs") || filePath.endsWith(".cjs")) {
    return ts.ScriptKind.JS;
  }
  return ts.ScriptKind.TS;
}

function isRelative(value: string): boolean {
  return value === "." || value === ".." || value.startsWith("./") || value.startsWith("../");
}

function isImportMetaUrl(expr: TS.Expression | undefined): boolean {
  return (
    expr !== undefined &&
    ts.isPropertyAccessExpression(expr) &&
    !expr.questionDotToken &&
    ts.isMetaProperty(expr.expression) &&
    expr.expression.keywordToken === ts.SyntaxKind.ImportKeyword &&
    expr.expression.name.text === "meta" &&
    ts.isIdentifier(expr.name) &&
    expr.name.text === "url"
  );
}

/** The byte offset in the UTF-8 encoding of text of each UTF-16 offset of text, and of its end. */
function buildByteOffsets(text: string): Int32Array {
  const len = text.length;
  const offsets = new Int32Array(len + 1);
  let bytePos = 0;
  for (let i = 0; i < len; i++) {
    offsets[i] = bytePos;
    const code = text.charCodeAt(i);
    if (code < 0x80) {
      bytePos += 1;
    } else if (code < 0x800) {
      bytePos += 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < len) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        offsets[i + 1] = bytePos;
        bytePos += 4;
        i++;
        continue;
      }
      bytePos += 3;
    } else {
      bytePos += 3;
    }
  }
  offsets[len] = bytePos;
  return offsets;
}

/**
 * A relative specifier: the byte range of its literal in the file, from the opening quote to just
 * past the closing one, its form, its source text, its opening quote and its decoded value.
 */
interface Specifier {
  start: number;
  end: number;
  form: Form;
  text: string;
  quote: string;
  value: string;
}

/** A parse diagnostic: its 1-based line and its message. */
interface Diagnostic {
  line: number;
  message: string;
}

/**
 * The decoder of a source file. ignoreBOM keeps a leading byte order mark in the text, as the
 * file's bytes hold it, so that TypeScript's offsets count it.
 */
const utf8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

/** The relative specifiers of the file at filePath, in order, and its parse diagnostics. */
function parse(
  filePath: string,
  bytes: Uint8Array
): { specifiers: Specifier[]; diagnostics: Diagnostic[] } {
  let text: string;
  try {
    text = utf8.decode(bytes);
  } catch {
    return { specifiers: [], diagnostics: [{ line: 1, message: "the file is not valid UTF-8" }] };
  }
  const sf: ParsedSourceFile = ts.createSourceFile(
    filePath,
    text,
    ts.ScriptTarget.Latest,
    false,
    scriptKindFor(filePath)
  );
  const diagnostics = (sf.parseDiagnostics ?? []).map((d) => ({
    line: sf.getLineAndCharacterOfPosition(d.start).line + 1,
    message: ts.flattenDiagnosticMessageText(d.messageText, " "),
  }));

  let byteOffsets: Int32Array | null = null;
  const isAscii = bytes.length === text.length;

  function toByteOffset(pos16: number): number {
    if (isAscii) {
      return pos16;
    }
    if (byteOffsets === null) {
      byteOffsets = buildByteOffsets(text);
    }
    const pos8 = byteOffsets[pos16];
    if (pos8 === undefined) {
      throw new Error(`bridge.ts: offset ${pos16} is past the end of ${filePath}`);
    }
    return pos8;
  }

  const specifiers: Specifier[] = [];
  function record(lit: TS.Node | undefined, form: Form): void {
    if (!lit) {
      return;
    }
    if (!ts.isStringLiteral(lit) && !ts.isNoSubstitutionTemplateLiteral(lit)) {
      return;
    }
    if (!isRelative(lit.text)) {
      return;
    }
    const start16 = lit.getStart(sf);
    const end16 = lit.getEnd();
    specifiers.push({
      start: toByteOffset(start16),
      end: toByteOffset(end16),
      form,
      text: text.slice(start16, end16),
      quote: text[start16] ?? "",
      value: lit.text,
    });
  }

  function visit(node: TS.Node): void {
    if (ts.isImportDeclaration(node)) {
      record(node.moduleSpecifier, "import");
    } else if (ts.isExportDeclaration(node)) {
      if (node.moduleSpecifier) {
        record(node.moduleSpecifier, "export");
      }
    } else if (ts.isCallExpression(node)) {
      if (node.expression.kind === ts.SyntaxKind.ImportKeyword && node.arguments.length >= 1) {
        record(node.arguments[0], "import-call");
      } else if (
        !node.questionDotToken &&
        ts.isIdentifier(node.expression) &&
        node.expression.text === "require" &&
        node.arguments.length >= 1
      ) {
        record(node.arguments[0], "require");
      } else if (
        !node.questionDotToken &&
        ts.isPropertyAccessExpression(node.expression) &&
        !node.expression.questionDotToken &&
        ts.isIdentifier(node.expression.expression) &&
        node.expression.expression.text === "mock" &&
        ts.isIdentifier(node.expression.name) &&
        node.expression.name.text === "module" &&
        node.arguments.length >= 1
      ) {
        record(node.arguments[0], "mock-module");
      }
    } else if (ts.isImportTypeNode(node)) {
      if (ts.isLiteralTypeNode(node.argument)) {
        record(node.argument.literal, "import-type");
      }
    } else if (ts.isImportEqualsDeclaration(node)) {
      if (ts.isExternalModuleReference(node.moduleReference)) {
        record(node.moduleReference.expression, "import-equals");
      }
    } else if (ts.isNewExpression(node)) {
      if (
        ts.isIdentifier(node.expression) &&
        node.expression.text === "URL" &&
        node.arguments &&
        node.arguments.length === 2 &&
        isImportMetaUrl(node.arguments[1])
      ) {
        record(node.arguments[0], "new-url");
      }
    }
    ts.forEachChild(node, visit);
  }

  visit(sf);
  specifiers.sort((a, b) => a.start - b.start);
  return { specifiers, diagnostics };
}

/**
 * A tsconfig.json read once per tree: its parse (undefined where TypeScript could not read it),
 * the files of its program, its errors, and the module resolution cache of its options.
 */
interface Config {
  path: string;
  parsed: TS.ParsedCommandLine | undefined;
  files: Set<string>;
  errors: string[];
  cache: TS.ModuleResolutionCache;
}

/**
 * The config whose options resolve an importer's module specifiers: its path ("" for none), its
 * options and cache, and the errors of every config read to choose it.
 */
interface Choice {
  path: string;
  options: TS.CompilerOptions;
  cache: TS.ModuleResolutionCache;
  errors: string[];
}

/** A host of module resolution and of config parsing, which both read the tree through it. */
type Host = TS.ModuleResolutionHost & TS.ParseConfigHost & { getCurrentDirectory(): string };

/** A tree: a host that reads nothing outside its root, and what was read of it. */
interface Tree {
  root: string;
  host: Host;
  configs: Map<string, Config>;
  choices: Map<string, Choice>;
  /** The cache of TypeScript's default options, for an importer that no config holds. */
  cache: TS.ModuleResolutionCache;
}

/**
 * The tree of the last query. The carry resolves one batch at a time in a tree, which it then
 * removes or moves to a new root, so a query of another root replaces it.
 */
let current: Tree | undefined;

function inside(root: string, p: string): boolean {
  return p === root || p.startsWith(`${root}/`);
}

function treeFor(root: string): Tree {
  if (current?.root === root) {
    return current;
  }
  const host: Host = {
    useCaseSensitiveFileNames: true,
    fileExists: (p) => inside(root, p) && ts.sys.fileExists(p),
    directoryExists: (p) => inside(root, p) && ts.sys.directoryExists(p),
    readFile: (p) => (inside(root, p) ? ts.sys.readFile(p) : undefined),
    realpath: (p) => p,
    getCurrentDirectory: () => root,
    getDirectories: (p) => (inside(root, p) ? ts.sys.getDirectories(p) : []),
    readDirectory: (p, extensions, excludes, includes, depth) =>
      inside(root, p) ? ts.sys.readDirectory(p, extensions, excludes, includes, depth) : [],
  };
  current = {
    root,
    host,
    configs: new Map(),
    choices: new Map(),
    cache: ts.createModuleResolutionCache(root, (x) => x, {}),
  };
  return current;
}

/** The config at configPath, read once per tree, with the errors TypeScript gives for it. */
function readConfig(tree: Tree, configPath: string): Config {
  const known = tree.configs.get(configPath);
  if (known) {
    return known;
  }
  const diagnostics: TS.Diagnostic[] = [];
  const parsed = ts.getParsedCommandLineOfConfigFile(configPath, undefined, {
    ...tree.host,
    onUnRecoverableConfigFileDiagnostic: (d) => diagnostics.push(d),
  });
  diagnostics.push(...(parsed?.errors ?? []));
  const config: Config = {
    path: configPath,
    parsed,
    files: new Set(parsed?.fileNames),
    errors: diagnostics.map((d) => ts.flattenDiagnosticMessageText(d.messageText, " ")),
    cache: ts.createModuleResolutionCache(tree.root, (x) => x, parsed?.options ?? {}),
  };
  tree.configs.set(configPath, config);
  return config;
}

/**
 * The config of the program that holds file: configPath's when its files include file, else the
 * first such config depth-first through its project references. Each config read joins read.
 */
function owner(tree: Tree, configPath: string, file: string, read: Config[]): Config | undefined {
  if (read.some((c) => c.path === configPath)) {
    return undefined;
  }
  const config = readConfig(tree, configPath);
  read.push(config);
  if (config.files.has(file)) {
    return config;
  }
  for (const ref of config.parsed?.projectReferences ?? []) {
    const found = owner(tree, ts.resolveProjectReferencePath(ref), file, read);
    if (found) {
      return found;
    }
  }
  return undefined;
}

/**
 * The importer's own config: the nearest tsconfig.json at or above its directory, never above the
 * root, then the config of the program that holds the importer, else the nearest config itself.
 */
function chooseConfig(tree: Tree, file: string): Choice {
  const known = tree.choices.get(file);
  if (known) {
    return known;
  }
  const nearest = ts.findConfigFile(path.dirname(file), tree.host.fileExists, "tsconfig.json");
  let choice: Choice = { path: "", options: {}, cache: tree.cache, errors: [] };
  if (nearest !== undefined) {
    const read: Config[] = [];
    const config = owner(tree, nearest, file, read) ?? readConfig(tree, nearest);
    choice = {
      path: config.path,
      options: config.parsed?.options ?? {},
      cache: config.cache,
      errors: read.flatMap((c) => c.errors),
    };
  }
  tree.choices.set(file, choice);
  return choice;
}

/** The tree-relative slash path of p, "." for the root itself. */
function rel(tree: Tree, p: string): string {
  const r = path.relative(tree.root, p);
  return r === "" ? "." : r.split(path.sep).join("/");
}

interface Target {
  path: string;
  directory: boolean;
}

/** Resolves the new URL value of file as WHATWG does: a path of the tree, file or directory. */
function resolveURL(tree: Tree, file: string, value: string) {
  let url = "";
  const targets: Target[] = [];
  try {
    const resolved = new URL(value, pathToFileURL(file));
    url = resolved.href;
    const p = fileURLToPath(resolved);
    const target = p.replace(/\/$/, "");
    if (inside(tree.root, target)) {
      const st = fs.statSync(p, { throwIfNoEntry: false });
      if (st) {
        targets.push({ path: rel(tree, target), directory: st.isDirectory() });
      }
    }
  } catch {
    // A value no file path stands for resolves to nothing.
  }
  return { api: "url", url, targets };
}

/**
 * Resolves the module specifier of file as TypeScript does, with the importer's own config and the
 * resolution mode TypeScript gives its form, and as Bun does: each one's path in the tree, and
 * their union.
 */
function resolveModule(tree: Tree, file: string, specifier: string, form: Form) {
  const config = chooseConfig(tree, file);
  let mode: TS.ResolutionMode;
  if (form === "import-call") {
    mode = ts.ModuleKind.ESNext;
  } else if (form === "require" || form === "import-equals") {
    mode = ts.ModuleKind.CommonJS;
  } else {
    mode = ts.getImpliedNodeFormatForFile(
      file,
      config.cache.getPackageJsonInfoCache(),
      tree.host,
      config.options
    );
  }
  const resolved = ts.resolveModuleName(
    specifier,
    file,
    config.options,
    tree.host,
    config.cache,
    undefined,
    mode
  ).resolvedModule;
  const typescript: string[] = [];
  if (resolved && inside(tree.root, resolved.resolvedFileName)) {
    typescript.push(rel(tree, resolved.resolvedFileName));
  }
  const bun: string[] = [];
  try {
    const resolvedByBun = Bun.resolveSync(specifier, path.dirname(file));
    if (inside(tree.root, resolvedByBun)) {
      bun.push(rel(tree, resolvedByBun));
    }
  } catch {
    // Bun resolves the specifier to nothing.
  }
  const targets = [...new Set([...typescript, ...bun])]
    .sort()
    .map((p): Target => ({ path: p, directory: false }));
  return {
    api: "module",
    tsconfig: config.path === "" ? "" : rel(tree, config.path),
    configErrors: config.errors,
    typescript,
    bun,
    targets,
  };
}

function resolve(root: string, importer: string, specifier: string, form: Form) {
  const tree = treeFor(root);
  const file = path.join(root, importer);
  if (form === "new-url") {
    return resolveURL(tree, file, specifier);
  }
  return resolveModule(tree, file, specifier, form);
}

const out = Bun.stdout.writer();
for await (const line of console) {
  if (line === "") {
    continue;
  }
  let answer: unknown;
  try {
    const req = JSON.parse(line);
    if (req.op === "parse") {
      answer = parse(req.path, Buffer.from(req.source, "base64"));
    } else if (req.op === "resolve") {
      answer = resolve(req.root, req.importer, req.specifier, req.form);
    } else {
      answer = { error: `unknown op ${req.op}` };
    }
  } catch (err) {
    answer = { error: String(err) };
  }
  out.write(`${JSON.stringify(answer)}\n`);
  await out.flush();
}
