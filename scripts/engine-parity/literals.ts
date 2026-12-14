// literals.ts - every string a test file holds, as the Markdown inputs of that test.
//
// A test of a Markdown reader or writer spells its inputs as string literals of its own source, or
// as string values of a JSON table beside it. The side-by-side run reads each such string as a
// Markdown text, with pmdoc's answer at the base as its reference, so a test the change deletes or
// rewrites leaves its inputs in the run. A string that is no Markdown input (a test's name, an
// error it expects) is still a text both readers read, so taking every string over-reads and
// misses none. A literal joined to the next by `+` is taken joined; a string a test builds at run
// time (strings.Repeat, a template with substitutions) is not taken.
import ts from "typescript";
import type { JSONNode } from "./engine.ts";

const decoder = new TextDecoder("utf-8", { fatal: false });

/** The bytes of Go's escape at `source[at]` (just past the backslash), and where it ends. */
function goEscape(source: string, at: number): { bytes: number[]; end: number } {
  const simple: Record<string, number> = {
    a: 7,
    b: 8,
    f: 12,
    n: 10,
    r: 13,
    t: 9,
    v: 11,
    "\\": 92,
    "'": 39,
    '"': 34,
  };
  const letter = source[at] ?? "";
  if (letter in simple) return { bytes: [simple[letter] as number], end: at + 1 };
  if (letter === "x")
    return { bytes: [Number.parseInt(source.slice(at + 1, at + 3), 16)], end: at + 3 };
  if (letter === "u" || letter === "U") {
    const width = letter === "u" ? 4 : 8;
    const point = Number.parseInt(source.slice(at + 1, at + 1 + width), 16);
    const text =
      point > 0x10ffff || (point >= 0xd800 && point <= 0xdfff)
        ? "\uFFFD"
        : String.fromCodePoint(point);
    return { bytes: [...Buffer.from(text, "utf8")], end: at + 1 + width };
  }
  if (/[0-7]/.test(letter))
    return { bytes: [Number.parseInt(source.slice(at, at + 3), 8)], end: at + 3 };
  return { bytes: [...Buffer.from(letter, "utf8")], end: at + 1 };
}

/** Every string literal of a Go source, each `+`-joined run of literals as one string. */
export function goStringLiterals(source: string): string[] {
  const found: string[] = [];
  let joining: string | undefined;
  let at = 0;
  const flush = () => {
    if (joining !== undefined) found.push(joining);
    joining = undefined;
  };
  while (at < source.length) {
    const char = source[at];
    if (source.startsWith("//", at)) {
      at = source.indexOf("\n", at);
      if (at < 0) break;
      continue;
    }
    if (source.startsWith("/*", at)) {
      const end = source.indexOf("*/", at + 2);
      at = end < 0 ? source.length : end + 2;
      continue;
    }
    if (char === "`") {
      const end = source.indexOf("`", at + 1);
      const text = source.slice(at + 1, end < 0 ? source.length : end).replaceAll("\r", "");
      joining = (joining ?? "") + text;
      at = end < 0 ? source.length : end + 1;
      continue;
    }
    if (char === '"' || char === "'") {
      const bytes: number[] = [];
      let index = at + 1;
      while (index < source.length && source[index] !== char && source[index] !== "\n") {
        if (source[index] === "\\") {
          const decoded = goEscape(source, index + 1);
          bytes.push(...decoded.bytes);
          index = decoded.end;
          continue;
        }
        const point = source.codePointAt(index) ?? 0;
        const text = String.fromCodePoint(point);
        bytes.push(...Buffer.from(text, "utf8"));
        index += text.length;
      }
      if (char === '"') joining = (joining ?? "") + decoder.decode(Uint8Array.from(bytes));
      else flush();
      at = index + 1;
      continue;
    }
    if (char === "+" && joining !== undefined) {
      at++;
      continue;
    }
    if (char !== undefined && /\s/.test(char)) {
      at++;
      continue;
    }
    flush();
    at++;
  }
  flush();
  return found;
}

/** The value of `node` where it is a string literal or a `+` join of string literals. */
function stringValue(node: ts.Node): string | undefined {
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return node.text;
  if (ts.isParenthesizedExpression(node)) return stringValue(node.expression);
  if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    const left = stringValue(node.left);
    const right = left === undefined ? undefined : stringValue(node.right);
    return left === undefined || right === undefined ? undefined : left + right;
  }
  return undefined;
}

/** Every string literal of a TypeScript source, each `+`-joined run of literals as one string. */
export function tsStringLiterals(path: string, source: string): string[] {
  const file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, false);
  const found: string[] = [];
  const visit = (node: ts.Node) => {
    if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) return;
    const value = stringValue(node);
    if (value !== undefined) {
      found.push(value);
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return found;
}

/** A base64 blob (a Yjs update), which no test reads as Markdown. */
const BLOB = /^[A-Za-z0-9+/=_-]{64,}$/;

/** Every string of a JSON value, and every ProseMirror document in it, its strings its own. */
export function jsonInputs(value: unknown): { texts: string[]; trees: JSONNode[] } {
  const texts: string[] = [];
  const trees: JSONNode[] = [];
  const walk = (held: unknown) => {
    if (typeof held === "string") {
      if (!BLOB.test(held)) texts.push(held);
      return;
    }
    if (Array.isArray(held)) {
      for (const item of held) walk(item);
      return;
    }
    if (held === null || typeof held !== "object") return;
    const node = held as Record<string, unknown>;
    if (node.type === "doc" && Array.isArray(node.content)) {
      trees.push(node as unknown as JSONNode);
      return;
    }
    for (const item of Object.values(node)) walk(item);
  };
  walk(value);
  return { texts, trees };
}

/**
 * The JSON values of a file, one after another, as Go's json.Decoder reads them:
 * `gh api --paginate` writes one value per page into a single file.
 */
export function jsonValues(text: string, name: string): unknown[] {
  const values: unknown[] = [];
  for (let start = jsonSpaceEnd(text, 0); start < text.length; ) {
    const end = jsonValueEnd(text, start);
    try {
      values.push(JSON.parse(text.slice(start, end)));
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      throw new Error(`${name}: the value at character ${start} is not JSON: ${reason}`);
    }
    start = jsonSpaceEnd(text, end);
  }
  return values;
}

function isJSONSpace(code: number): boolean {
  return code === 0x20 || code === 0x09 || code === 0x0a || code === 0x0d;
}

function jsonSpaceEnd(text: string, from: number): number {
  let at = from;
  while (at < text.length && isJSONSpace(text.charCodeAt(at))) at++;
  return at;
}

/** Where the value that starts at `start` ends: past its closing bracket or quote, else at the next space. */
function jsonValueEnd(text: string, start: number): number {
  let depth = 0;
  let inString = false;
  for (let at = start; at < text.length; at++) {
    const c = text[at];
    if (inString) {
      if (c === "\\") at++;
      else if (c === '"') {
        inString = false;
        if (depth === 0) return at + 1;
      }
    } else if (c === '"') inString = true;
    else if (c === "{" || c === "[") depth++;
    else if (c === "}" || c === "]") {
      depth--;
      if (depth <= 0) return at + 1;
    } else if (depth === 0 && isJSONSpace(text.charCodeAt(at))) return at;
  }
  return text.length;
}
