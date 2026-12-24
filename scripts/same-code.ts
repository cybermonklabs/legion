#!/usr/bin/env bun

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

const goDirective = /^\/\/(?:go:|line |export |extern |nolint\b|\s*\+build\s)/;

function goTokens(text: string): Token[] {
  const tokens: Token[] = [];
  let line = 1;
  let i = 0;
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

const scriptDirective =
  /^(?:\/\/\/?|\/\*+)\s*(?:@ts-|@jsx|<reference\s|<amd-|eslint|biome-ignore|prettier-ignore)/;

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
const tripleQuoted = /(?:\.(?:bazel|bzl|pyi?|toml)|(?:^|\/)(?:BUILD|WORKSPACE|MODULE)[^/]*)$/;
const withHeredocs = /(?:\.(?:sh|bash)|(?:^|\/)Dockerfile[^/]*)$/;
const yaml = /\.ya?ml$/;

const heredocStart = /(?<!<)<<(-?)\s*(['"]?)([A-Za-z_][A-Za-z0-9_]*)\2/;
const blockScalar = /(?:^|:|-)\s*[|>][0-9+-]*$/;

interface LineState {
  heredoc?: { word: string; tabs: boolean };
  triple?: string;
  block?: number;
}

const gazelleDirective = /^#\s*(?:keep\s*$|keep:\s|gazelle:)/;
const shellcheckDirective = /^#\s*shellcheck\s/;
const pythonDirective =
  /#\s*(?:noqa\b|(?:flake8[:=]|ruff:)\s*noqa\b|type:\s*ignore\b|pyright:\s*\w)/i;
const python = /\.pyi?$/;

function hashDirectiveOf(path: string): RegExp | null {
  if (/(?:\.bazel|(?:^|\/)BUILD)$/.test(path)) return gazelleDirective;
  if (/\.(?:sh|bash)$/.test(path)) return shellcheckDirective;
  if (python.test(path)) return pythonDirective;
  return null;
}

const codingCookie = /^[ \t\f]*#.*?coding[:=][ \t]*[-\w.]+/;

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
