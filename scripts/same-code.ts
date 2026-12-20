#!/usr/bin/env bun
// Usage: bun scripts/same-code.ts <from-revision> <to-revision>
//
// Prints `same` when every file that differs between the two revisions keeps its mode and holds
// the same code once comments are taken out, and otherwise the first difference: the file, and on
// each side the line number and text of the first token that differs. Exit 0 for same, 1 for a
// difference. A comment a tool reads is code: Go's //go:, //line, //export, //extern, // +build and
// //nolint, cgo's preamble, TypeScript's @ts- and triple-slash directives and lint suppressions,
// Gazelle's # keep and # gazelle:, # shellcheck, Python's # noqa, # flake8: noqa, # ruff: noqa,
// # type: ignore, # pyright: comments and coding declaration, and a shebang. So is
// text that only looks like a comment inside a heredoc or a string. A port's comments commit is
// checked with it: that commit may delete comments and nothing else.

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

// A // comment the Go toolchain or its linters read: a //go: or //line directive, cgo's //export
// and //extern, an old // +build constraint, and golangci-lint's //nolint.
const goDirective = /^\/\/(?:go:|line |export |extern |nolint\b|\s*\+build\s)/;

// Go's tokens, comments left out, with the semicolons Go inserts at a newline (and at a comment
// that holds one) written as tokens, so that a comment that ended a statement still ends it. A
// directive comment is a token, and so is the cgo preamble: the comments right above
// `import "C"`, which cgo compiles as C.
function goTokens(text: string): Token[] {
  const tokens: Token[] = [];
  let line = 1;
  let i = 0;
  // group is the comments since the last token or blank line; preamble is the group that stood
  // right above the last `import`.
  let group: Token[] = [];
  let preamble: Token[] = [];
  let blank = true;
  const push = (token: Token) => {
    if (token.text === '"C"' && tokens.at(-1)?.text === "import") {
      tokens.push(token, ...preamble);
    } else {
      if (token.text === "import") preamble = group;
      tokens.push(token);
    }
    group = [];
    blank = false;
  };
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
      if (blank) group = [];
      blank = true;
      newline();
      line++;
      i++;
    } else if (c === " " || c === "\t" || c === "\r") {
      i++;
    } else if (text.startsWith("//", i)) {
      const end = text.indexOf("\n", i);
      const comment = text.slice(i, end < 0 ? text.length : end).trimEnd();
      if (goDirective.test(comment)) push({ text: comment, line });
      else group.push({ text: comment, line });
      blank = false;
      i += comment.length;
      while (i < text.length && text[i] !== "\n") i++;
    } else if (text.startsWith("/*", i)) {
      const end = text.indexOf("*/", i + 2);
      const stop = end < 0 ? text.length : end + 2;
      const comment = text.slice(i, stop);
      group.push({ text: comment, line });
      blank = false;
      const breaks = comment.split("\n").length - 1;
      if (breaks > 0) newline();
      line += breaks;
      i = stop;
    } else if (c === '"' || c === "'" || c === "`") {
      let j = i + 1;
      while (j < text.length && text[j] !== c) j += c !== "`" && text[j] === "\\" ? 2 : 1;
      const literal = text.slice(i, j + 1);
      push({ text: literal, line });
      line += literal.split("\n").length - 1;
      i = j + 1;
    } else {
      const word =
        /^(?:[\p{L}_][\p{L}\p{N}_]*|[0-9][0-9a-zA-Z_.]*(?:[eEpP][+-][0-9_]+)?i?|\.[0-9][0-9a-zA-Z_]*)/u.exec(
          text.slice(i, i + 256)
        );
      const operator = word ? undefined : goOperators.find((op) => text.startsWith(op, i));
      const token = word?.[0] ?? operator ?? c;
      push({ text: token, line });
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

// A comment a script's tools read: TypeScript's @ts- pragmas and triple-slash directives, a JSX
// pragma, and the linters' and formatter's suppressions.
const scriptDirective =
  /^(?:\/\/\/?|\/\*+)\s*(?:@ts-|@jsx|<reference\s|<amd-|eslint|biome-ignore|prettier-ignore)/;

// The leaf tokens of the parsed file, so a comment marker inside a string, a template or a
// regular expression stays code. A JSX comment, `{/* ... */}`, is an empty JSX expression and is
// left out with the comment it held. The shebang and each directive comment are tokens.
function scriptTokens(path: string, text: string, kind: ts.ScriptKind): Token[] {
  const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true, kind);
  const tokens: Token[] = [];
  const shebang = ts.getShebang(text);
  if (shebang !== undefined) tokens.push({ text: shebang, line: 1 });
  const push = (pos: number, words: string) =>
    tokens.push({ text: words, line: file.getLineAndCharacterOfPosition(pos).line + 1 });
  const directives = (node: ts.Node) => {
    for (const range of ts.getLeadingCommentRanges(text, node.pos) ?? []) {
      const comment = text.slice(range.pos, range.end).trimEnd();
      if (scriptDirective.test(comment)) push(range.pos, comment);
    }
  };
  const visit = (node: ts.Node) => {
    if (node.kind >= ts.SyntaxKind.FirstJSDocNode && node.kind <= ts.SyntaxKind.LastJSDocNode)
      return;
    if (ts.isJsxExpression(node) && node.expression === undefined) {
      const comment = node.getText(file).slice(1, -1).trim();
      if (scriptDirective.test(comment)) push(node.getStart(file), comment);
      return;
    }
    if (ts.isJsxText(node)) {
      const words = node.text.replace(/\s+/g, " ").trim();
      if (words !== "") push(node.getStart(file), words);
      return;
    }
    const children = node.getChildren(file);
    if (children.length === 0) {
      directives(node);
      if (node.kind !== ts.SyntaxKind.EndOfFileToken) push(node.getStart(file), node.getText(file));
      return;
    }
    for (const child of children) visit(child);
  };
  visit(file);
  return tokens;
}

const hashCommented =
  /(?:\.(?:sh|bash|bazel|bzl|ya?ml|pyi?|toml)|(?:^|\/)(?:BUILD|Dockerfile|WORKSPACE|MODULE)[^/]*)$/;
// The languages whose """ and ''' strings run over lines, and those that write heredocs.
const tripleQuoted = /(?:\.(?:bazel|bzl|pyi?|toml)|(?:^|\/)(?:BUILD|WORKSPACE|MODULE)[^/]*)$/;
const withHeredocs = /(?:\.(?:sh|bash)|(?:^|\/)Dockerfile[^/]*)$/;
const yaml = /\.ya?ml$/;

// A heredoc's opening, `<<WORD`, `<<-WORD` or a quoted word; not a here-string, `<<<`.
const heredocStart = /(?<!<)<<(-?)\s*(['"]?)([A-Za-z_][A-Za-z0-9_]*)\2/;
// A YAML key or list item whose value is a block scalar, `|` or `>` with its indicators.
const blockScalar = /(?:^|:|-)\s*[|>][0-9+-]*$/;

// The state a file's lines carry into the next: a heredoc's closing word, the quote a """ or '''
// string closes with, and the indent a YAML block scalar's lines are deeper than.
interface LineState {
  heredoc?: { word: string; tabs: boolean };
  triple?: string;
  block?: number;
}

// The # comments a tool reads, by the files it reads them in: Gazelle's `# keep` (alone, or
// `# keep: <reason>`) and `# gazelle:` directives in a BUILD or .bazel file, ShellCheck's
// `# shellcheck` directive in a shell script, and in a Python file or stub the linters' `# noqa`,
// `# flake8: noqa` and `# ruff: noqa`, the type checkers' `# type: ignore`, and Pyright's
// `# pyright:` comments, `ignore` and a setting such as `strict` alike, each matched in any case.
// A Python directive is read after another comment on its line too, `# why  # noqa: F401`, as
// flake8 and Pyright read it. A comment that merely starts with the word keep is prose.
const gazelleDirective = /^#\s*(?:keep\s*$|keep:\s|gazelle:)/;
const shellcheckDirective = /^#\s*shellcheck\s/;
const pythonDirective =
  /#\s*(?:noqa\b|(?:flake8[:=]|ruff:)\s*noqa\b|type:\s*ignore\b|pyright:\s*\w)/i;
// A Python file and a Python stub, which the same tools read.
const python = /\.pyi?$/;

function hashDirectiveOf(path: string): RegExp | null {
  if (/(?:\.bazel|(?:^|\/)BUILD)$/.test(path)) return gazelleDirective;
  if (/\.(?:sh|bash)$/.test(path)) return shellcheckDirective;
  if (python.test(path)) return pythonDirective;
  return null;
}

// Python's encoding declaration, which it reads on a file's first or second line (PEP 263).
const codingCookie = /^[ \t\f]*#.*?coding[:=][ \t]*[-\w.]+/;

// A line's code with a # comment taken off: a # that starts a word, outside quotes, unless the
// comment is a directive a tool reads in this file (directive, hashDirectiveOf). A """ or '''
// string that opens and does not close on the line leaves the rest of the line, and the state,
// in it.
function withoutHashComment(
  line: string,
  state: LineState,
  triple: boolean,
  directive: RegExp | null
): string {
  let quote = "";
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quote !== "") {
      if (c === "\\" && quote === '"') i++;
      else if (c === quote) quote = "";
    } else if (triple && (line.startsWith('"""', i) || line.startsWith("'''", i))) {
      const close = line.indexOf(line.slice(i, i + 3), i + 3);
      if (close < 0) {
        state.triple = line.slice(i, i + 3);
        return line;
      }
      i = close + 2;
    } else if (c === '"' || c === "'") {
      quote = c;
    } else if (c === "#" && (i === 0 || /\s/.test(line[i - 1]))) {
      return directive?.test(line.slice(i)) ? line : line.slice(0, i);
    }
  }
  return line;
}

// The file's lines as tokens. A file of a language that writes # comments has each comment taken
// off, trailing blanks cut, and blank lines left out; what only looks like a comment stays: a
// shebang, a directive a tool reads (hashDirective), Python's coding declaration on a file's first
// two lines, and every line of a heredoc, of a """ or ''' string and of a YAML block scalar, which
// are kept whole, blank ones included. A file of a language this script reads no comments of
// keeps every line whole, so a trailing space a Markdown hard break holds is code too.
function lineTokens(path: string, text: string): Token[] {
  const strip = hashCommented.test(path);
  const triple = tripleQuoted.test(path);
  const heredocs = withHeredocs.test(path);
  const blocks = yaml.test(path);
  const pythonFile = python.test(path);
  const directive = hashDirectiveOf(path);
  const state: LineState = {};
  const tokens: Token[] = [];
  text.split("\n").forEach((raw, index) => {
    const line = index + 1;
    if (!strip) {
      tokens.push({ text: raw, line });
      return;
    }
    if (state.heredoc !== undefined) {
      tokens.push({ text: raw, line });
      const closing = state.heredoc.tabs ? raw.replace(/^\t+/, "") : raw;
      if (closing.trimEnd() === state.heredoc.word) state.heredoc = undefined;
      return;
    }
    if (state.triple !== undefined) {
      const close = raw.indexOf(state.triple);
      if (close < 0) {
        tokens.push({ text: raw, line });
        return;
      }
      state.triple = undefined;
      tokens.push({ text: raw.slice(0, close + 3), line });
      raw = " ".repeat(close + 3) + raw.slice(close + 3);
    }
    if (state.block !== undefined) {
      if (raw.trim() === "" || raw.search(/\S/) > state.block) {
        tokens.push({ text: raw, line });
        return;
      }
      state.block = undefined;
    }
    const kept = (
      strip &&
      !(index === 0 && raw.startsWith("#!")) &&
      !(pythonFile && index < 2 && codingCookie.test(raw))
        ? withoutHashComment(raw, state, triple, directive)
        : raw
    ).trimEnd();
    if (kept.trim() !== "") tokens.push({ text: kept, line });
    const opened = heredocs ? heredocStart.exec(kept) : null;
    if (opened !== null) state.heredoc = { word: opened[3], tabs: opened[1] === "-" };
    if (blocks && blockScalar.test(kept)) state.block = raw.search(/\S/);
  });
  return tokens;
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

function git(...args: string[]): { ok: boolean; out: string; bytes: Uint8Array } {
  const result = Bun.spawnSync(["git", ...args]);
  return { ok: result.exitCode === 0, out: result.stdout.toString(), bytes: result.stdout };
}

const strictUTF8 = new TextDecoder("utf-8", { fatal: true });

function isUTF8(bytes: Uint8Array): boolean {
  try {
    strictUTF8.decode(bytes);
    return true;
  } catch {
    return false;
  }
}

function main(argv: string[]): number {
  if (argv.length !== 2) {
    console.error("usage: bun scripts/same-code.ts <from-revision> <to-revision>");
    return 2;
  }
  const [from, to] = argv;
  // --raw names each changed file with its mode on each side, so a change of mode alone, which
  // makes a script runnable or not, is a difference too.
  const changed = git("diff", "--raw", "--no-renames", "-z", from, to);
  if (!changed.ok) {
    console.error(`same-code: git diff ${from} ${to} failed`);
    return 2;
  }
  const fields = changed.out.split("\0");
  for (let at = 0; at + 1 < fields.length; at += 2) {
    const [fromMode, toMode] = fields[at].slice(1).split(" ");
    const path = fields[at + 1];
    const before = git("show", `${from}:${path}`);
    const after = git("show", `${to}:${path}`);
    if (!before.ok || !after.ok) {
      console.log(`${path} is ${before.ok ? "deleted" : "added"} between ${from} and ${to}`);
      return 1;
    }
    if (fromMode !== toMode) {
      console.log(`${path} changes mode from ${fromMode} to ${toMode} between ${from} and ${to}`);
      return 1;
    }
    // A file that is not UTF-8 text is compared byte for byte: decoding it would turn each
    // invalid byte into the same replacement character.
    if (
      (!isUTF8(before.bytes) || !isUTF8(after.bytes)) &&
      !Buffer.from(before.bytes).equals(after.bytes)
    ) {
      console.log(`${path} is not UTF-8 text, and its bytes differ between ${from} and ${to}`);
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
