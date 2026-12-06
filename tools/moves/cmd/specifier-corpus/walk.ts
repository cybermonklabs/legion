import fs from "node:fs";
import { pathToFileURL } from "node:url";
// Only TypeScript's types: the module itself is the file the command's --typescript names, which
// the walker imports at run time.
import type * as TS from "typescript";

type TypeScript = typeof TS;

/** A form of relative specifier, as the scanner names it. */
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

const [, , tsPath, outPath] = process.argv;
if (!tsPath || !outPath) {
  process.stderr.write("usage: walk.ts <typescript.js> <out.jsonl>\n");
  process.exit(2);
}

const tsMod: TypeScript & { readonly default?: TypeScript } = await import(
  pathToFileURL(tsPath).href
);
const ts: TypeScript = tsMod.default ?? tsMod;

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

function walkFile(
  set: string,
  commit: string,
  filePath: string,
  contentBuf: Buffer,
  lines: string[]
): void {
  const text = contentBuf.toString("utf8");
  const sf: ParsedSourceFile = ts.createSourceFile(
    filePath,
    text,
    ts.ScriptTarget.Latest,
    false,
    scriptKindFor(filePath)
  );

  if (sf.parseDiagnostics && sf.parseDiagnostics.length > 0) {
    for (const diag of sf.parseDiagnostics) {
      const msg = ts.flattenDiagnosticMessageText(diag.messageText, " ");
      lines.push(JSON.stringify({ set, commit, path: filePath, diagnostic: msg }));
    }
  }

  let byteOffsets: Int32Array | null = null;
  const isAscii = contentBuf.length === text.length;

  function toByteOffset(pos16: number): number {
    if (isAscii) {
      return pos16;
    }
    if (byteOffsets === null) {
      byteOffsets = buildByteOffsets(text);
    }
    const pos8 = byteOffsets[pos16];
    if (pos8 === undefined) {
      throw new Error(`walk.ts: offset ${pos16} is past the end of ${filePath}`);
    }
    return pos8;
  }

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
    lines.push(
      JSON.stringify({
        set,
        commit,
        path: filePath,
        start: toByteOffset(start16),
        end: toByteOffset(end16),
        form,
        text: text.slice(start16, end16),
      })
    );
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
}

/** A frame header holds four fields: the set, the commit, the path and the content's length. */
function isFrameHeader(parts: string[]): parts is [string, string, string, string] {
  return parts.length === 4;
}

const input = fs.readFileSync(0);
const outLines: string[] = [];
let offset = 0;
while (offset < input.length) {
  const nl = input.indexOf(0x0a, offset);
  if (nl === -1) {
    throw new Error("walk.ts: truncated frame header on stdin");
  }
  const header = input.subarray(offset, nl).toString("utf8");
  offset = nl + 1;
  if (header.length === 0) {
    continue;
  }
  const parts = header.split("\t");
  if (!isFrameHeader(parts)) {
    throw new Error(`walk.ts: malformed frame header: ${header}`);
  }
  const [set, commit, filePath, sizeStr] = parts;
  const size = Number.parseInt(sizeStr, 10);
  if (!Number.isFinite(size) || size < 0 || offset + size > input.length) {
    throw new Error(`walk.ts: invalid frame length ${sizeStr} for ${filePath}`);
  }
  const contentBuf = input.subarray(offset, offset + size);
  offset += size;
  if (offset < input.length && input[offset] === 0x0a) {
    offset += 1;
  }
  walkFile(set, commit, filePath, contentBuf, outLines);
}

fs.writeFileSync(outPath, outLines.length > 0 ? `${outLines.join("\n")}\n` : "");
