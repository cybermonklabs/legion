import fs from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import type * as TS from "typescript";

type TypeScript = typeof TS;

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

interface ParsedSourceFile extends TS.SourceFile {
  readonly parseDiagnostics?: readonly TS.DiagnosticWithLocation[];
}

const tsPath = process.argv[2];
if (!tsPath) {
  process.stderr.write("usage: bridge.ts <typescript.js>\n");
  process.exit(2);
}
const tsModule: TypeScript & { readonly default?: TypeScript } = await import(
  pathToFileURL(tsPath).href
);
const ts: TypeScript = tsModule.default ?? tsModule;

interface Place {
  root: string;
  importer: string;
}

interface ParseRequest {
  op: "parse";
  path: string;
  source: string;
  at: Place[];
}

type Mode = 0 | NonNullable<TS.ResolutionMode>;

interface ResolveRequest {
  op: "resolve";
  root: string;
  importer: string;
  specifier: string;
  form: Form;
  mode: Mode;
}

function isObject(x: unknown): x is Record<string, unknown> {
  return typeof x === "object" && x !== null && !Array.isArray(x);
}

function isForm(x: unknown): x is Form {
  return forms.some((form) => form === x);
}

function isMode(x: unknown): x is Mode {
  return x === 0 || x === ts.ModuleKind.CommonJS || x === ts.ModuleKind.ESNext;
}

function isPlace(x: unknown): x is Place {
  return isObject(x) && typeof x.root === "string" && typeof x.importer === "string";
}

function isParseRequest(req: unknown): req is ParseRequest {
  return (
    isObject(req) &&
    req.op === "parse" &&
    typeof req.path === "string" &&
    typeof req.source === "string" &&
    Array.isArray(req.at) &&
    req.at.every(isPlace)
  );
}

function isResolveRequest(req: unknown): req is ResolveRequest {
  return (
    isObject(req) &&
    req.op === "resolve" &&
    typeof req.root === "string" &&
    typeof req.importer === "string" &&
    typeof req.specifier === "string" &&
    isForm(req.form) &&
    isMode(req.mode)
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

interface Decoded {
  bytes: Uint8Array;
  start: number;
  text: string;
}

function decode(bytes: Buffer): Decoded {
  const start = bytes[0] === 0xef && bytes[1] === 0xbb && bytes[2] === 0xbf ? 3 : 0;
  return { bytes, start, text: bytes.toString("utf8", start) };
}

function byteOffsets(filePath: string, file: Decoded): Int32Array {
  const { bytes, text } = file;
  const offsets = new Int32Array(text.length + 1);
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

interface Literal {
  node: TS.StringLiteral | TS.NoSubstitutionTemplateLiteral;
  form: Form;
  start: number;
}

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

interface Specifier {
  start: number;
  end: number;
  form: Form;
  text: string;
  quote: string;
  value: string;
  modes: Mode[];
}

interface Diagnostic {
  line: number;
  message: string;
}

interface Parsed {
  specifiers: Specifier[];
  diagnostics: Diagnostic[];
  tooDeep?: true;
}

function parseSource(filePath: string, text: string): ParsedSourceFile | undefined {
  try {
    return ts.createSourceFile(filePath, text, ts.ScriptTarget.Latest, true);
  } catch (err) {
    if (err instanceof RangeError && err.message.includes("Maximum call stack size exceeded")) {
      return undefined;
    }
    throw err;
  }
}

function parse(req: ParseRequest): Parsed {
  const file = decode(Buffer.from(req.source, "base64"));
  const sf = parseSource(req.path, file.text);
  if (sf === undefined) {
    return { specifiers: [], diagnostics: [], tooDeep: true };
  }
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
  let views: View[] | undefined;
  const modes = (node: TS.StringLiteralLike): Mode[] => {
    views ??= req.at.map((place) => viewAt(sf, place));
    return views.map((v) => ts.getModeForUsageLocation(v.file, node, v.options) ?? 0);
  };
  const specifiers = literals(sf).map(
    ({ node, form, start }): Specifier => ({
      start: byteAt(start),
      end: byteAt(node.end),
      form,
      text: file.text.slice(start, node.end),
      quote: file.text[start] ?? "",
      value: node.text,
      modes: modes(node),
    })
  );
  return { specifiers, diagnostics };
}

interface Config {
  path: string;
  parsed: TS.ParsedCommandLine | undefined;
  files: Set<string>;
  errors: string[];
  cache: TS.ModuleResolutionCache;
}

interface Choice {
  path: string;
  options: TS.CompilerOptions;
  cache: TS.ModuleResolutionCache;
  errors: string[];
}

type Host = TS.ModuleResolutionHost & TS.ParseConfigHost & { getCurrentDirectory(): string };

interface Tree {
  root: string;
  host: Host;
  configs: Map<string, Config>;
  choices: Map<string, Choice>;
  cache: TS.ModuleResolutionCache;
}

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

function rel(tree: Tree, p: string): string {
  const r = path.relative(tree.root, p);
  return r === "" ? "." : r.split(path.sep).join("/");
}

function treeURL(tree: Tree, u: URL): string {
  const p = path.posix.relative(pathToFileURL(tree.root).pathname, u.pathname) || ".";
  return (u.pathname.endsWith("/") ? `${p}/` : p) + u.search + u.hash;
}

interface Target {
  path: string;
  directory: boolean;
}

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
  } catch {}
  return { url: { url }, targets };
}

interface View {
  file: TS.SourceFile;
  options: TS.CompilerOptions;
}

function viewAt(sf: TS.SourceFile, place: Place): View {
  const tree = treeFor(place.root);
  const fileName = path.join(place.root, place.importer);
  const config = chooseConfig(tree, fileName);
  const impliedNodeFormat = ts.getImpliedNodeFormatForFile(
    fileName,
    config.cache.getPackageJsonInfoCache(),
    tree.host,
    config.options
  );
  const file: TS.SourceFile = Object.create(sf, {
    fileName: { value: fileName },
    impliedNodeFormat: { value: impliedNodeFormat },
  });
  return { file, options: config.options };
}

function resolveModule(tree: Tree, file: string, req: ResolveRequest) {
  const config = chooseConfig(tree, file);
  const resolved = ts.resolveModuleName(
    req.specifier,
    file,
    config.options,
    tree.host,
    config.cache,
    undefined,
    req.mode === 0 ? undefined : req.mode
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
  } catch {}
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

function answer(line: string): unknown {
  const req: unknown = JSON.parse(line);
  const op = isObject(req) ? req.op : undefined;
  if (op === "parse") {
    if (!isParseRequest(req)) {
      return {
        error:
          "a parse request has a string path, a base64 string source, and a list of places, each a string root and importer",
      };
    }
    return parse(req);
  }
  if (op === "resolve") {
    if (!isResolveRequest(req)) {
      if (isObject(req) && !isForm(req.form)) {
        return { error: `unknown form ${JSON.stringify(req.form)}` };
      }
      if (isObject(req) && !isMode(req.mode)) {
        return { error: `unknown mode ${JSON.stringify(req.mode)}` };
      }
      return {
        error: "a resolve request has a string root, importer and specifier, a form, and a mode",
      };
    }
    if (req.form === "new-url" && req.mode !== 0) {
      return { error: `a new-url query has the mode ${req.mode}, and a new URL resolves in none` };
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
