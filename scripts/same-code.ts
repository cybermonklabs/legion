#!/usr/bin/env bun
// Usage: bun scripts/same-code.ts <from-revision> <to-revision>
//
// Prints `same` when every file that differs between the two revisions holds the same code once
// comments are taken out, and otherwise the first difference: the file, and on each side the
// line number and text of the first token that differs. Exit 0 for same, 1 for a difference.
// A port's comments commit is checked with it: that commit may delete comments and nothing else.

import ts from "typescript";

interface Token {
  readonly text: string;
  readonly line: number;
}

export interface Difference {
  readonly path: string;
  readonly fromLine: number;
  readonly fromText: string;
  readonly toLine: number;
  readonly toText: string;
}

const goOperators = [
  "<<=",
  ">>=",
  "&^=",
  "...",
  "&&",
  "||",
  "<-",
  "++",
  "--",
  "==",
  "!=",
  "<=",
  ">=",
  ":=",
  "+=",
  "-=",
  "*=",
  "/=",
  "%=",
  "&=",
  "|=",
  "^=",
  "<<",
  ">>",
  "&^",
];

// A newline ends a Go statement after an identifier, a literal, one of these operators, or the
// keywords break, continue, fallthrough and return; after the other keywords it does not.
const goEndsStatement = /^(?:[\p{L}_][\p{L}\p{N}_]*|\.?[0-9].*|["'`].*|\+\+|--|\)|\]|\})$/u;
const goKeywordsThatDoNot: Record<string, true> = {
  case: true,
  chan: true,
  const: true,
  default: true,
  defer: true,
  else: true,
  for: true,
  func: true,
  go: true,
  goto: true,
  if: true,
  import: true,
  interface: true,
  map: true,
  package: true,
  range: true,
  select: true,
  struct: true,
  switch: true,
  type: true,
  var: true,
};

// Go's tokens, comments left out, with the semicolons Go inserts at a newline (and at a comment
// that holds one) written as tokens, so that a comment that ended a statement still ends it.
function goTokens(text: string): Token[] {
  const tokens: Token[] = [];
  let line = 1;
  let i = 0;
  const newline = () => {
    const last = tokens.at(-1);
    if (
      last &&
      last.text !== ";" &&
      goEndsStatement.test(last.text) &&
      !Object.hasOwn(goKeywordsThatDoNot, last.text)
    ) {
      tokens.push({ text: ";", line: last.line });
    }
  };
  while (i < text.length) {
    const c = text[i];
    if (c === "\n") {
      newline();
      line++;
      i++;
    } else if (c === " " || c === "\t" || c === "\r") {
      i++;
    } else if (text.startsWith("//", i)) {
      while (i < text.length && text[i] !== "\n") i++;
    } else if (text.startsWith("/*", i)) {
      const end = text.indexOf("*/", i + 2);
      const stop = end < 0 ? text.length : end + 2;
      const breaks = text.slice(i, stop).split("\n").length - 1;
      if (breaks > 0) newline();
      line += breaks;
      i = stop;
    } else if (c === '"' || c === "'" || c === "`") {
      let j = i + 1;
      while (j < text.length && text[j] !== c) j += c !== "`" && text[j] === "\\" ? 2 : 1;
      const literal = text.slice(i, j + 1);
      tokens.push({ text: literal, line });
      line += literal.split("\n").length - 1;
      i = j + 1;
    } else {
      const word =
        /^(?:[\p{L}_][\p{L}\p{N}_]*|[0-9][0-9a-zA-Z_.]*(?:[eEpP][+-][0-9_]+)?i?|\.[0-9][0-9a-zA-Z_]*)/u.exec(
          text.slice(i, i + 256)
        );
      const operator = word ? undefined : goOperators.find((op) => text.startsWith(op, i));
      const token = word?.[0] ?? operator ?? c;
      tokens.push({ text: token, line });
      i += token.length;
    }
  }
  newline();
  return tokens;
}

function scriptKind(path: string): ts.ScriptKind | undefined {
  if (/\.[cm]?tsx$/.test(path)) return ts.ScriptKind.TSX;
  if (/\.[cm]?ts$/.test(path)) return ts.ScriptKind.TS;
  if (/\.[cm]?jsx$/.test(path)) return ts.ScriptKind.JSX;
  if (/\.[cm]?js$/.test(path)) return ts.ScriptKind.JS;
  return undefined;
}

// The leaf tokens of the parsed file, so a comment marker inside a string, a template or a
// regular expression stays code. A JSX comment, `{/* ... */}`, is an empty JSX expression and is
// left out with the comment it held.
function scriptTokens(path: string, text: string, kind: ts.ScriptKind): Token[] {
  const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true, kind);
  const tokens: Token[] = [];
  const push = (node: ts.Node, words: string) =>
    tokens.push({
      text: words,
      line: file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1,
    });
  const visit = (node: ts.Node) => {
    if (node.kind >= ts.SyntaxKind.FirstJSDocNode && node.kind <= ts.SyntaxKind.LastJSDocNode)
      return;
    if (ts.isJsxExpression(node) && node.expression === undefined) return;
    if (ts.isJsxText(node)) {
      const words = node.text.replace(/\s+/g, " ").trim();
      if (words !== "") push(node, words);
      return;
    }
    const children = node.getChildren(file);
    if (children.length === 0) {
      if (node.kind !== ts.SyntaxKind.EndOfFileToken) push(node, node.getText(file));
      return;
    }
    for (const child of children) visit(child);
  };
  visit(file);
  return tokens;
}

const hashCommented =
  /(?:\.(?:sh|bash|bazel|bzl|ya?ml|py|toml)|(?:^|\/)(?:BUILD|Dockerfile|WORKSPACE|MODULE)[^/]*)$/;

// A line's text with a # comment taken off: a # that starts a word, outside quotes.
function withoutHashComment(line: string): string {
  let quote = "";
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quote !== "") {
      if (c === "\\" && quote === '"') i++;
      else if (c === quote) quote = "";
    } else if (c === '"' || c === "'") {
      quote = c;
    } else if (c === "#" && (i === 0 || /\s/.test(line[i - 1]))) {
      return line.slice(0, i);
    }
  }
  return line;
}

// The file's lines as tokens, each with a # comment taken off for the languages that write
// one, trailing blanks cut, and blank lines left out.
function lineTokens(path: string, text: string): Token[] {
  const strip = hashCommented.test(path);
  return text.split("\n").flatMap((raw, index) => {
    const kept = (strip ? withoutHashComment(raw) : raw).trimEnd();
    return kept === "" ? [] : [{ text: kept, line: index + 1 }];
  });
}

function tokensOf(path: string, text: string): Token[] {
  if (path.endsWith(".go")) return goTokens(text);
  const kind = scriptKind(path);
  return kind === undefined ? lineTokens(path, text) : scriptTokens(path, text, kind);
}

/** The first difference of the code of `from` and `to`, two versions of the file `path`, or null
 *  where only their comments differ. */
export function firstDifference(path: string, from: string, to: string): Difference | null {
  const a = tokensOf(path, from);
  const b = tokensOf(path, to);
  const fromLines = from.split("\n");
  const toLines = to.split("\n");
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    if (a[i]?.text === b[i]?.text) continue;
    const fromLine = a[i]?.line ?? fromLines.length;
    const toLine = b[i]?.line ?? toLines.length;
    return {
      path,
      fromLine,
      fromText: (fromLines[fromLine - 1] ?? "").trim(),
      toLine,
      toText: (toLines[toLine - 1] ?? "").trim(),
    };
  }
  return null;
}

function git(...args: string[]): { ok: boolean; out: string } {
  const result = Bun.spawnSync(["git", ...args]);
  return { ok: result.exitCode === 0, out: result.stdout.toString() };
}

function main(argv: string[]): number {
  if (argv.length !== 2) {
    console.error("usage: bun scripts/same-code.ts <from-revision> <to-revision>");
    return 2;
  }
  const [from, to] = argv;
  const changed = git("diff", "--name-only", "--no-renames", "-z", from, to);
  if (!changed.ok) {
    console.error(`same-code: git diff ${from} ${to} failed`);
    return 2;
  }
  for (const path of changed.out.split("\0").filter((name) => name !== "")) {
    const before = git("show", `${from}:${path}`);
    const after = git("show", `${to}:${path}`);
    if (!before.ok || !after.ok) {
      console.log(`${path} is ${before.ok ? "deleted" : "added"} between ${from} and ${to}`);
      return 1;
    }
    const difference = firstDifference(path, before.out, after.out);
    if (difference !== null) {
      console.log(
        `${path} differs:\n  ${from}:${difference.fromLine}: ${difference.fromText}\n  ${to}:${difference.toLine}: ${difference.toText}`
      );
      return 1;
    }
  }
  console.log("same");
  return 0;
}

if (import.meta.main) process.exit(main(Bun.argv.slice(2)));
