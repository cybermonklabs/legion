// The bridge of legion-carry's specifier pass (tools/moves/internal/tsbridge embeds and runs it):
// TypeScript's parser and module resolution, and Bun's resolution, behind one JSON request per
// line on standard input and one JSON answer per line on standard output, in order.
//
//   bun --no-install bridge.ts <typescript.js>
//
// {"op":"parse","path":P,"source":<base64 bytes>,"first":B} answers the relative specifiers of
// the file, {"specifiers":[...],"diagnostics":[...]}. A parse request whose first is true starts
// a batch, and the bridge keeps the text of each file of the last batch.
// {"op":"resolve","root":R,"importer":I,"source":P,"index":N,"specifier":S,"form":F} resolves the
// value S of a specifier of the form F that the file I (a path relative to the tree at the
// absolute path R) holds, where that specifier is the relative specifier N (from 0) of the file P
// of the last batch: {"module":{...},"targets":[...]} for a module specifier, in the resolution
// mode TypeScript gives that specifier's literal read at I's path, and {"url":{...},
// "targets":[...]} for a new URL one. A request that is not one of these two shapes, or that
// fails, answers {"error":"..."}.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
// Only TypeScript's types: the module itself is the typescript.js the command line names.
import type * as TS from "typescript";

type TypeScript = typeof TS;

/** The forms of relative specifier, as the carry names them. */
const forms = [
  "import",
  "export",
  "import-call",
  "require",
  "mock-module",
  "import-type",
  "import-equals",
  "new-url",
] as const;

type Form = (typeof forms)[number];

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

/** A parse request: the file's path, its bytes in base64, and whether it starts a batch. */
interface ParseRequest {
  op: "parse";
  path: string;
  source: string;
  first: boolean;
}

/**
 * A resolve request: the tree's root, the importer's tree-relative path, the path of the file of
 * the last batch that holds the specifier and the specifier's index among that file's relative
 * specifiers, the value to resolve, and the specifier's form.
 */
interface ResolveRequest {
  op: "resolve";
  root: string;
  importer: string;
  source: string;
  index: number;
  specifier: string;
  form: Form;
}

function isObject(x: unknown): x is Record<string, unknown> {
  return typeof x === "object" && x !== null && !Array.isArray(x);
}

function isForm(x: unknown): x is Form {
  return forms.some((form) => form === x);
}

function isParseRequest(req: unknown): req is ParseRequest {
  return (
    isObject(req) &&
    req.op === "parse" &&
    typeof req.path === "string" &&
    typeof req.source === "string" &&
    typeof req.first === "boolean"
  );
}

function isResolveRequest(req: unknown): req is ResolveRequest {
  return (
    isObject(req) &&
    req.op === "resolve" &&
    typeof req.root === "string" &&
    typeof req.importer === "string" &&
    typeof req.source === "string" &&
    typeof req.index === "number" &&
    Number.isSafeInteger(req.index) &&
    req.index >= 0 &&
    typeof req.specifier === "string" &&
    isForm(req.form)
  );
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

/**
 * A file's bytes, and its text as the UTF-8 branch of TypeScript's ts.sys.readFile decodes them:
 * from byte 3 (start) where they begin with the UTF-8 byte order mark, else from byte 0, with
 * Buffer's toString, which puts U+FFFD for each maximal subpart of a sequence that is not valid
 * UTF-8, as the WHATWG UTF-8 decoder does.
 */
interface Decoded {
  bytes: Uint8Array;
  start: number;
  text: string;
}

function decode(bytes: Buffer): Decoded {
  const start = bytes[0] === 0xef && bytes[1] === 0xbb && bytes[2] === 0xbf ? 3 : 0;
  return { bytes, start, text: bytes.toString("utf8", start) };
}

/**
 * The byte offset in the file of each UTF-16 offset of its decoded text, and of the text's end:
 * the WHATWG UTF-8 decoder (https://encoding.spec.whatwg.org/#utf-8-decoder) walks the file's own
 * bytes from where the text starts, and each code unit it decodes is at the offset of the bytes it
 * decodes from. Both units of a supplementary code point are at its sequence's start, and a
 * U+FFFD is at the start of the bytes it stands for: the offsets count the file's bytes, never a
 * re-encoding of the text, where a U+FFFD is 3 bytes whatever it replaced. It throws where the
 * walk decodes other code units than the text holds.
 */
function byteOffsets(filePath: string, file: Decoded): Int32Array {
  const { bytes, text } = file;
  const offsets = new Int32Array(text.length + 1);
  // unit is the UTF-16 offset of the next code unit the walk decodes.
  let unit = 0;
  const emit = (codePoint: number, at: number): void => {
    const units =
      codePoint > 0xffff
        ? [0xd800 + ((codePoint - 0x10000) >> 10), 0xdc00 + ((codePoint - 0x10000) & 0x3ff)]
        : [codePoint];
    for (const u of units) {
      if (text.charCodeAt(unit) !== u) {
        throw new Error(
          `the bytes of ${filePath} from offset ${at} decode to other UTF-16 code units than its text holds at offset ${unit}`
        );
      }
      offsets[unit++] = at;
    }
  };
  // A sequence started at byte start needs needed more bytes, each between lower and upper.
  let needed = 0;
  let codePoint = 0;
  let lower = 0x80;
  let upper = 0xbf;
  let start = file.start;
  for (let i = file.start; i < bytes.length; i++) {
    const byte = bytes[i] as number;
    if (needed > 0) {
      if (byte >= lower && byte <= upper) {
        lower = 0x80;
        upper = 0xbf;
        codePoint = (codePoint << 6) | (byte & 0x3f);
        needed--;
        if (needed === 0) {
          emit(codePoint, start);
        }
        continue;
      }
      // A byte outside the bounds ends the sequence as one U+FFFD, and is read again.
      needed = 0;
      lower = 0x80;
      upper = 0xbf;
      emit(0xfffd, start);
    }
    start = i;
    if (byte <= 0x7f) {
      emit(byte, i);
    } else if (byte >= 0xc2 && byte <= 0xdf) {
      needed = 1;
      codePoint = byte & 0x1f;
    } else if (byte >= 0xe0 && byte <= 0xef) {
      lower = byte === 0xe0 ? 0xa0 : 0x80;
      upper = byte === 0xed ? 0x9f : 0xbf;
      needed = 2;
      codePoint = byte & 0xf;
    } else if (byte >= 0xf0 && byte <= 0xf4) {
      lower = byte === 0xf0 ? 0x90 : 0x80;
      upper = byte === 0xf4 ? 0x8f : 0xbf;
      needed = 3;
      codePoint = byte & 0x7;
    } else {
      emit(0xfffd, i);
    }
  }
  if (needed > 0) {
    emit(0xfffd, start);
  }
  if (unit !== text.length) {
    throw new Error(
      `the bytes of ${filePath} decode to ${unit} UTF-16 code units, and its text holds ${text.length}`
    );
  }
  offsets[unit] = bytes.length;
  return offsets;
}

/** A relative specifier's literal in a parsed file, its form, and its UTF-16 start offset. */
interface Literal {
  node: TS.StringLiteral | TS.NoSubstitutionTemplateLiteral;
  form: Form;
  start: number;
}

/**
 * The literals of the relative specifiers of sf, sorted by where they start. The walk keeps a
 * stack of its own, so a deeply nested expression needs no deep call stack.
 */
function literals(sf: TS.SourceFile): Literal[] {
  const found: Literal[] = [];
  const record = (lit: TS.Node | undefined, form: Form): void => {
    if (
      lit &&
      (ts.isStringLiteral(lit) || ts.isNoSubstitutionTemplateLiteral(lit)) &&
      isRelative(lit.text)
    ) {
      found.push({ node: lit, form, start: lit.getStart(sf) });
    }
  };
  const stack: TS.Node[] = [sf];
  // forEachChild stops at the first callback that returns a value, so push returns none.
  const push = (child: TS.Node): void => {
    stack.push(child);
  };
  for (let node = stack.pop(); node !== undefined; node = stack.pop()) {
    if (ts.isImportDeclaration(node)) {
      record(node.moduleSpecifier, "import");
    } else if (ts.isExportDeclaration(node)) {
      record(node.moduleSpecifier, "export");
    } else if (ts.isCallExpression(node)) {
      if (node.expression.kind === ts.SyntaxKind.ImportKeyword) {
        record(node.arguments[0], "import-call");
      } else if (
        !node.questionDotToken &&
        ts.isIdentifier(node.expression) &&
        node.expression.text === "require"
      ) {
        record(node.arguments[0], "require");
      } else if (
        !node.questionDotToken &&
        ts.isPropertyAccessExpression(node.expression) &&
        !node.expression.questionDotToken &&
        ts.isIdentifier(node.expression.expression) &&
        node.expression.expression.text === "mock" &&
        ts.isIdentifier(node.expression.name) &&
        node.expression.name.text === "module"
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
    ts.forEachChild(node, push);
  }
  return found.sort((a, b) => a.start - b.start);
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
 * The text of each file of the last parse batch, by its path; null for a path the batch holds
 * twice, which names no one file.
 */
const batch = new Map<string, string | null>();

/**
 * The file of the batch that the last module query parsed for its resolution mode, at its
 * importer's absolute path, with the literals of its relative specifiers. Only the last one is
 * kept, since every file's parse would cost too much memory, and queries come grouped by file.
 */
let importer: { source: string; file: string; sf: TS.SourceFile; literals: Literal[] } | undefined;

/** The relative specifiers of the file, in order, and its parse diagnostics. */
function parse(req: ParseRequest): { specifiers: Specifier[]; diagnostics: Diagnostic[] } {
  if (req.first) {
    batch.clear();
    importer = undefined;
  }
  const file = decode(Buffer.from(req.source, "base64"));
  batch.set(req.path, batch.has(req.path) ? null : file.text);
  const sf: ParsedSourceFile = ts.createSourceFile(req.path, file.text, ts.ScriptTarget.Latest);
  const diagnostics = (sf.parseDiagnostics ?? []).map((d) => ({
    line: sf.getLineAndCharacterOfPosition(d.start).line + 1,
    message: ts.flattenDiagnosticMessageText(d.messageText, " "),
  }));

  let offsets: Int32Array | undefined;
  const byteAt = (pos16: number): number => {
    offsets ??= byteOffsets(req.path, file);
    const pos8 = offsets[pos16];
    if (pos8 === undefined) {
      throw new Error(`bridge.ts: offset ${pos16} is past the end of ${req.path}`);
    }
    return pos8;
  };
  const specifiers = literals(sf).map(
    ({ node, form, start }): Specifier => ({
      start: byteAt(start),
      end: byteAt(node.end),
      form,
      text: file.text.slice(start, node.end),
      quote: file.text[start] ?? "",
      value: node.text,
    })
  );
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

/**
 * The file URL u written relative to the tree's root, as the tree's paths are: its percent-encoded
 * pathname relative to the root's, with its "/" at the end where it has one, then its search and
 * its hash. The root itself is "./", and a path above it "../...".
 */
function treeURL(tree: Tree, u: URL): string {
  const p = path.posix.relative(pathToFileURL(tree.root).pathname, u.pathname) || ".";
  return (u.pathname.endsWith("/") ? `${p}/` : p) + u.search + u.hash;
}

interface Target {
  path: string;
  directory: boolean;
}

/**
 * Resolves the new URL value of file as WHATWG does: the URL it resolves to, relative to the
 * tree's root ("" for none), and the path of the tree it names, a file or a directory.
 */
function resolveURL(tree: Tree, file: string, value: string) {
  let url = "";
  const targets: Target[] = [];
  try {
    const resolved = new URL(value, pathToFileURL(file));
    url = treeURL(tree, resolved);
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
  return { url: { url }, targets };
}

/**
 * The parse of the query's file of the last batch at file, the importer's absolute path, as
 * TypeScript's program parses a file there: with the module format TypeScript implies for that
 * path under the config's options, and the parent of each node set. Its literal is the query's
 * specifier, found by its index with parse's own walk.
 */
function usage(
  tree: Tree,
  req: ResolveRequest,
  file: string,
  config: Choice
): { sf: TS.SourceFile; literal: Literal } {
  let parsed = importer;
  if (parsed?.source !== req.source || parsed.file !== file) {
    const text = batch.get(req.source);
    if (text === undefined) {
      throw new Error(`${req.source} is no file of the last parse batch`);
    }
    if (text === null) {
      throw new Error(`the last parse batch holds ${req.source} twice`);
    }
    const sf = ts.createSourceFile(
      file,
      text,
      {
        languageVersion: ts.ScriptTarget.Latest,
        impliedNodeFormat: ts.getImpliedNodeFormatForFile(
          file,
          config.cache.getPackageJsonInfoCache(),
          tree.host,
          config.options
        ),
      },
      true
    );
    parsed = { source: req.source, file, sf, literals: literals(sf) };
    importer = parsed;
  }
  const literal = parsed.literals[req.index];
  if (literal === undefined) {
    throw new Error(
      `${req.source} holds ${parsed.literals.length} relative specifiers, and the query names specifier ${req.index}`
    );
  }
  if (literal.form !== req.form) {
    throw new Error(
      `specifier ${req.index} of ${req.source} is of the form ${literal.form}, and the query's of the form ${req.form}`
    );
  }
  return { sf: parsed.sf, literal };
}

/**
 * Resolves the query's module specifier as TypeScript does, with the importer's own config and the
 * resolution mode TypeScript gives the specifier's literal (getModeForUsageLocation), and as Bun
 * does: each one's path in the tree, and their union.
 */
function resolveModule(tree: Tree, file: string, req: ResolveRequest) {
  const config = chooseConfig(tree, file);
  const { sf, literal } = usage(tree, req, file, config);
  const mode = ts.getModeForUsageLocation(sf, literal.node, config.options);
  const resolved = ts.resolveModuleName(
    req.specifier,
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
    const resolvedByBun = Bun.resolveSync(req.specifier, path.dirname(file));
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
    module: {
      tsconfig: config.path === "" ? "" : rel(tree, config.path),
      configErrors: config.errors,
      typescript,
      bun,
    },
    targets,
  };
}

function resolve(req: ResolveRequest) {
  const tree = treeFor(req.root);
  const file = path.join(req.root, req.importer);
  if (req.form === "new-url") {
    return resolveURL(tree, file, req.specifier);
  }
  return resolveModule(tree, file, req);
}

/** The answer to one request line. */
function answer(line: string): unknown {
  const req: unknown = JSON.parse(line);
  const op = isObject(req) ? req.op : undefined;
  if (op === "parse") {
    if (!isParseRequest(req)) {
      return {
        error: "a parse request has a string path, a base64 string source and a boolean first",
      };
    }
    return parse(req);
  }
  if (op === "resolve") {
    if (!isResolveRequest(req)) {
      if (isObject(req) && !isForm(req.form)) {
        return { error: `unknown form ${JSON.stringify(req.form)}` };
      }
      return {
        error:
          "a resolve request has a string root, importer, source and specifier, an index that is an integer from 0, and a form",
      };
    }
    return resolve(req);
  }
  return { error: `unknown op ${JSON.stringify(op)}` };
}

const out = Bun.stdout.writer();
for await (const line of console) {
  if (line === "") {
    continue;
  }
  let reply: unknown;
  try {
    reply = answer(line);
  } catch (err) {
    reply = { error: String(err) };
  }
  out.write(`${JSON.stringify(reply)}\n`);
  await out.flush();
}
