import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { extname, join, relative } from "node:path";
import ts from "typescript";
import { Language, Parser } from "web-tree-sitter";

function hasPrefix(value: string, prefixes: readonly string[]): boolean {
  return prefixes.some((prefix) => value.startsWith(prefix));
}

function license(text: string): boolean {
  const prefixes = [
    "copyright ",
    "spdx-",
    "licensed under ",
    "@license",
    "@preserve",
    "permission is hereby granted",
  ];
  return text
    .split("\n")
    .some((line) => hasPrefix(commentText(line.trimStart()).toLowerCase(), prefixes));
}

function directive(raw: string, text: string): boolean {
  return (
    raw.startsWith("/*!") ||
    text.includes("kept for one release: ") ||
    (raw.startsWith("///") &&
      hasPrefix(text, ["<reference ", "<amd-module ", "<amd-dependency "])) ||
    hasPrefix(text, [
      "@ts-",
      "biome-ignore",
      "eslint-",
      "eslint ",
      "global ",
      "globals ",
      "prettier-ignore",
      "oxlint-",
      "@vite-ignore",
      "@jsx",
      "@__PURE__",
      "#__PURE__",
      "@__NO_SIDE_EFFECTS__",
      "#__NO_SIDE_EFFECTS__",
      "# sourceURL=",
      "# sourceMappingURL=",
      "webpack",
      "istanbul ignore",
      "c8 ignore",
      "jscpd:ignore-",
      "design-allow ",
      "SLOW(",
      "fixture-secret: ",
      "fixture-secret-next-line: ",
    ])
  );
}

function commentText(raw: string): string {
  let start = 0;
  while (raw[start] === "/" || raw[start] === "*") start++;
  return raw.slice(start).trimStart();
}

function generated(text: string): boolean {
  const lower = text.toLowerCase();
  return (
    lower
      .split("\n")
      .some((line) =>
        hasPrefix(commentText(line.trimStart()), [
          "@generated",
          "automatically generated",
          "code generated",
          "this file is generated",
          "this file was generated",
        ])
      ) ||
    (lower.includes("do not edit") && lower.includes("generated"))
  );
}

function lineBreak(ch: string | undefined): boolean {
  return ch === "\n" || ch === "\r" || ch === "\u2028" || ch === "\u2029";
}

function horizontalSpace(ch: string | undefined): boolean {
  return ch === " " || ch === "\t";
}

const scrollReads = ["scrollY", "pageYOffset", "scrollingElement"];
const scrollCalls = ["scrollTo", "scrollBy", "scrollIntoView", "scrollIntoViewIfNeeded", "scroll"];

function memberName(node: ts.Node): string | undefined {
  if (ts.isIdentifier(node)) return node.text;
  if (ts.isPropertyAccessExpression(node)) return node.name.text;
  if (ts.isElementAccessExpression(node) && ts.isStringLiteralLike(node.argumentExpression))
    return node.argumentExpression.text;
}

function readerPlaceSite(node: ts.Node): ts.Node | undefined {
  if (ts.isIdentifier(node) && scrollReads.includes(node.text)) return node;
  if (
    ts.isPropertyAccessExpression(node) &&
    node.name.text === "scrollTop" &&
    memberName(node.expression) === "documentElement"
  )
    return node.name;
  if (
    ts.isBinaryExpression(node) &&
    node.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
    node.operatorToken.kind <= ts.SyntaxKind.LastAssignment &&
    memberName(node.left) === "scrollTop"
  )
    return node.operatorToken;
  if (
    (ts.isPrefixUnaryExpression(node) || ts.isPostfixUnaryExpression(node)) &&
    (node.operator === ts.SyntaxKind.PlusPlusToken ||
      node.operator === ts.SyntaxKind.MinusMinusToken) &&
    memberName(node.operand) === "scrollTop"
  )
    return node.operand;
  if (ts.isCallExpression(node)) {
    let target = node.expression;
    if (
      ts.isPropertyAccessExpression(target) &&
      (target.name.text === "call" || target.name.text === "apply")
    )
      target = target.expression;
    if (scrollCalls.includes(memberName(target) ?? "")) {
      if (ts.isPropertyAccessExpression(target)) return target.name;
      if (ts.isElementAccessExpression(target)) return target.argumentExpression;
      return target;
    }
  }
}

function pragmaStarts(tree: ts.SourceFile): Set<number> {
  const starts = new Set<number>();
  const add = (entry: unknown) => {
    if (!entry || typeof entry !== "object" || !("range" in entry)) return;
    const range = entry.range;
    if (range && typeof range === "object" && "pos" in range && typeof range.pos === "number")
      starts.add(range.pos);
  };
  if ("pragmas" in tree && tree.pragmas instanceof Map) {
    for (const entry of tree.pragmas.values()) {
      if (Array.isArray(entry)) entry.forEach(add);
      else add(entry);
    }
  }
  return starts;
}

const e2eDirectory = "packages/dispatch/e2e";

async function browserReasonLines(paths: readonly string[]): Promise<Map<string, number[]>> {
  const reasons = new Map<string, number[]>();
  if (!paths.some((path) => path.startsWith(`${e2eDirectory}/`))) return reasons;
  const { suiteFiles, waitsOfFiles } = await import(
    `${process.cwd()}/${e2eDirectory}/fixed-waits.ts`
  );
  const { probesOfFiles } = await import(`${process.cwd()}/${e2eDirectory}/zero-wait-probes.ts`);
  const files: string[] = suiteFiles(e2eDirectory);
  const add = ({ file, line, reason }: { file: string; line: number; reason: string }) => {
    if (!reason) return;
    const path = `${e2eDirectory}/${file}`;
    const kept = reasons.get(path);
    if (kept) kept.push(line - 1);
    else reasons.set(path, [line - 1]);
  };
  const selected = new Set(paths);
  for (const site of [
    ...waitsOfFiles(e2eDirectory, files),
    ...probesOfFiles(e2eDirectory, files),
  ]) {
    if (selected.has(`${e2eDirectory}/${site.file}`)) add(site);
  }
  return reasons;
}

type CloneLines = readonly [first: number, last: number];

const cloneRoots = ["packages/dispatch/web/src", "packages/proof-editor/src"];

function isCloneSource(path: string): boolean {
  return (
    cloneRoots.some((root) => path.startsWith(`${root}/`)) &&
    [".ts", ".mts", ".cts", ".tsx"].includes(extname(path)) &&
    !path.includes("/__tests__/") &&
    !path.includes(".test.")
  );
}

async function cloneCommentLines(paths: readonly string[]): Promise<Map<string, CloneLines[]>> {
  const ranges = new Map<string, CloneLines[]>();
  const affected = new Set(paths.filter(isCloneSource));
  if (affected.size === 0) return ranges;
  const listed = Bun.spawnSync([
    "git",
    "ls-files",
    "-z",
    "--deduplicate",
    "--cached",
    "--others",
    "--exclude-standard",
    "--",
    ...cloneRoots,
  ]);
  if (listed.exitCode !== 0) throw new Error(`list clone inputs: ${listed.stderr.toString()}`);
  const files = new TextDecoder("utf-8", { fatal: true })
    .decode(listed.stdout)
    .split("\0")
    .filter(isCloneSource);
  const dir = mkdtempSync(join(tmpdir(), "uncomment-clones-"));
  try {
    const config = join(dir, "jscpd.json");
    await Bun.write(config, "{}");
    const result = Bun.spawnSync([
      "packages/dispatch/node_modules/.bin/jscpd",
      ...files,
      "--min-tokens",
      "50",
      "--min-lines",
      "5",
      "--format",
      "typescript,tsx",
      "--cross-formats",
      "typescript,tsx",
      "--max-size",
      "4194304",
      "--absolute",
      "--fail-on-empty",
      "--config",
      config,
      "--reporters",
      "json",
      "--output",
      dir,
    ]);
    if (result.exitCode !== 0) throw new Error(`read clone ranges: ${result.stderr.toString()}`);
    const report: unknown = await Bun.file(join(dir, "jscpd-report.json")).json();
    if (
      !report ||
      typeof report !== "object" ||
      !("duplicates" in report) ||
      !Array.isArray(report.duplicates)
    )
      throw new Error("clone report has no duplicate list");
    for (const value of report.duplicates) {
      const pair: unknown = value;
      if (!pair || typeof pair !== "object" || !("firstFile" in pair) || !("secondFile" in pair))
        throw new Error("clone report has an incomplete pair");
      for (const part of [pair.firstFile, pair.secondFile]) {
        if (
          !part ||
          typeof part !== "object" ||
          !("name" in part) ||
          typeof part.name !== "string" ||
          !("start" in part) ||
          typeof part.start !== "number" ||
          !Number.isSafeInteger(part.start) ||
          !("end" in part) ||
          typeof part.end !== "number" ||
          !Number.isSafeInteger(part.end) ||
          part.start < 1 ||
          part.end < part.start
        )
          throw new Error("clone report has an invalid source range");
        const path = relative(process.cwd(), part.name);
        if (!affected.has(path)) continue;
        const range: CloneLines = [part.start, part.end];
        const lines = ranges.get(path);
        if (lines) lines.push(range);
        else ranges.set(path, [range]);
      }
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
  return ranges;
}

export function stripJS(
  path: string,
  source: string,
  browserReasons: readonly number[] = [],
  cloneLines: readonly CloneLines[] = []
): string {
  const tree = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true);
  if (
    "parseDiagnostics" in tree &&
    Array.isArray(tree.parseDiagnostics) &&
    tree.parseDiagnostics.length > 0
  ) {
    const diagnostic: ts.Diagnostic = tree.parseDiagnostics[0];
    throw new Error(ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n"));
  }
  const variant =
    path.endsWith(".tsx") || path.endsWith(".jsx")
      ? ts.LanguageVariant.JSX
      : ts.LanguageVariant.Standard;
  const scanner = ts.createScanner(ts.ScriptTarget.Latest, false, variant, source);
  const comments: { start: number; end: number; keep: boolean }[] = [];
  const js = [".js", ".jsx", ".mjs", ".cjs"].some((ext) => path.endsWith(ext));
  const keepsDoc = pragmaStarts(tree);
  const jsxTextGuards: Array<[start: number, end: number]> = [];
  const reasonLines = new Map<number, number>();
  for (const line of browserReasons) reasonLines.set(line, 1);
  const checksFireEvent = path.startsWith("packages/dispatch/web/src/");
  const checksReaderPlace =
    (checksFireEvent || path.startsWith("packages/proof-editor/src/")) &&
    !path.includes(".test.") &&
    !path.includes("/__tests__/") &&
    path !== "packages/dispatch/web/src/features/doc/readers-place.ts";
  let offset = 0;

  function trivia(end: number) {
    scanner.setTextPos(offset);
    while (scanner.getTextPos() < end) {
      const kind = scanner.scan();
      const start = scanner.getTokenStart();
      const stop = scanner.getTextPos();
      if (stop > end) throw new Error(`unexpected token at offset ${start}`);
      if (
        kind === ts.SyntaxKind.SingleLineCommentTrivia ||
        kind === ts.SyntaxKind.MultiLineCommentTrivia
      ) {
        const raw = source.slice(start, stop);
        const text = commentText(raw);
        const header = start === 0 && path.endsWith(".e2e.ts") && raw.includes("@stack ");
        comments.push({
          start,
          end: stop,
          keep:
            header ||
            directive(raw, text) ||
            keepsDoc.has(start) ||
            jsxTextGuards.some(([open, close]) => open < start && stop < close),
        });
      }
    }
    offset = end;
  }

  function visit(node: ts.Node) {
    if (ts.isJsxElement(node) || ts.isJsxFragment(node)) {
      const visible = node.children.filter(
        (child) => !(ts.isJsxText(child) && child.text.trim() === "")
      );
      for (const [index, child] of visible.entries()) {
        if (!ts.isJsxExpression(child) || child.expression !== undefined) continue;
        const guardsSpace = [visible[index - 1], visible[index + 1]].some(
          (other) =>
            other &&
            ts.isJsxExpression(other) &&
            other.expression &&
            ts.isStringLiteralLike(other.expression) &&
            other.expression.text.trim() === ""
        );
        if (guardsSpace) jsxTextGuards.push([child.getStart(tree), child.end]);
      }
    }
    if (checksReaderPlace) {
      const site = readerPlaceSite(node);
      if (site) reasonLines.set(tree.getLineAndCharacterOfPosition(site.getStart(tree)).line, 1);
    }
    if (
      checksFireEvent &&
      ts.isIdentifier(node) &&
      (node.text === "fireEvent" || node.text.endsWith("$fireEvent"))
    ) {
      let next = node.end;
      while (horizontalSpace(source[next])) next++;
      if (source[next] === "." || source[next] === "(") {
        const line = tree.getLineAndCharacterOfPosition(node.getStart(tree)).line;
        if (!reasonLines.has(line)) reasonLines.set(line, 5);
      }
    }
    if (ts.isJSDoc(node)) {
      if (
        ts.isInternalDeclaration(node, tree) ||
        node.tags?.some((tag) => {
          if (
            ts.isJSDocDeprecatedTag(tag) ||
            ts.isJSDocOverloadTag(tag) ||
            ts.isJSDocImportTag(tag)
          )
            return true;
          if (!js) return false;
          return (
            tag.kind !== ts.SyntaxKind.JSDocTag &&
            tag.kind !== ts.SyntaxKind.JSDocAuthorTag &&
            tag.kind !== ts.SyntaxKind.JSDocSeeTag
          );
        })
      )
        keepsDoc.add(node.getStart(tree));
      return;
    }
    const children = node.getChildren(tree);
    if (children.length === 0) {
      const start = ts.isJsxText(node) ? node.getFullStart() : node.getStart(tree);
      if (start >= offset) trivia(start);
      offset = Math.max(offset, node.end);
      return;
    }
    for (const child of children) visit(child);
  }
  visit(tree);
  trivia(source.length);

  for (const [line, window] of reasonLines) {
    const lines = tree.getLineStarts();
    for (let i = comments.length - 1; i >= 0; i--) {
      const comment = comments[i];
      if (comment.start >= lines[line]) continue;
      if (comment.end < lines[Math.max(0, line - window)]) break;
      const startLine = tree.getLineAndCharacterOfPosition(comment.start).line;
      const prefix = source.slice(lines[startLine], comment.start).trim();
      if (prefix === "" || prefix === "{") {
        comment.keep = true;
        if (browserReasons.includes(line)) {
          for (let previous = i - 1; previous >= 0; previous--) {
            const before = comments[previous];
            const after = comments[previous + 1];
            const gap = source.slice(before.end, after.start);
            if (gap.trim() !== "" || gap.indexOf("\n") !== gap.lastIndexOf("\n")) break;
            before.keep = true;
          }
        }
        break;
      }
    }
  }

  if (cloneLines.length !== 0) {
    for (const comment of comments) {
      if (comment.keep) continue;
      const start = tree.getLineAndCharacterOfPosition(comment.start).line + 1;
      const end = tree.getLineAndCharacterOfPosition(comment.end - 1).line + 1;
      comment.keep = cloneLines.some(([first, last]) => first <= end && start <= last);
    }
  }

  const headerEnd = tree.statements[0]?.getStart(tree) ?? source.length;
  if (
    comments.some(
      ({ start, end }) => start < headerEnd && generated(commentText(source.slice(start, end)))
    )
  )
    return source;
  const chunks: string[] = [];
  let written = 0;
  for (let i = 0; i < comments.length; ) {
    let j = i + 1;
    while (j < comments.length) {
      const gap = source.slice(comments[j - 1].end, comments[j].start);
      const firstBreak = [...gap].findIndex(lineBreak);
      if (firstBreak === -1 || gap.trim() !== "") break;
      const next =
        gap[firstBreak] === "\r" && gap[firstBreak + 1] === "\n" ? firstBreak + 2 : firstBreak + 1;
      if ([...gap.slice(next)].some(lineBreak)) break;
      j++;
    }
    const group = comments.slice(i, j);
    i = j;
    if (group.some(({ start, end }) => license(commentText(source.slice(start, end))))) continue;
    for (const comment of group) {
      if (comment.keep) continue;
      let { start, end } = comment;
      while (start > written && horizontalSpace(source[start - 1])) start--;
      while (horizontalSpace(source[end])) end++;
      const onlyOnLine = start === 0 || lineBreak(source[start - 1]);
      const endsLine = end === source.length || lineBreak(source[end]);
      let separator = "";
      if (endsLine && onlyOnLine) {
        if (source[end] === "\r" && source[end + 1] === "\n") end += 2;
        else if (end < source.length) end++;
      } else if (!endsLine) {
        const removed = source.slice(comment.start, comment.end);
        let newline = 0;
        while (newline < removed.length && !lineBreak(removed[newline])) newline++;
        if (newline < removed.length) {
          const firstBreak = removed[newline];
          separator = firstBreak === "\r" && removed[newline + 1] === "\n" ? "\r\n" : firstBreak;
          const line = tree.getLineStarts()[tree.getLineAndCharacterOfPosition(start).line];
          let indent = line;
          while (indent < start && horizontalSpace(source[indent])) indent++;
          separator += source.slice(line, indent);
        } else if (
          !onlyOnLine &&
          source[start - 1] !== "(" &&
          source[start - 1] !== "{" &&
          source[end] !== ")" &&
          source[end] !== "}"
        )
          separator = " ";
        else if (onlyOnLine) start = comment.start;
      }
      chunks.push(source.slice(written, start), separator);
      written = end;
    }
  }
  if (written === 0) return source;
  chunks.push(source.slice(written));
  return chunks.join("");
}

let shellParser: Promise<Parser> | undefined;

async function loadShellParser() {
  await Parser.init();
  const wasm = import.meta.resolve("tree-sitter-bash/tree-sitter-bash.wasm");
  const bytes = await Bun.file(new URL(wasm)).arrayBuffer();
  const parser = new Parser();
  parser.setLanguage(await Language.load(new Uint8Array(bytes)));
  return parser;
}

export async function shellCommentRanges(source: string): Promise<[number, number][]> {
  shellParser ??= loadShellParser();
  const parser = await shellParser;
  const tree = parser.parse(source);
  if (!tree) throw new Error("Bash grammar did not return a syntax tree");
  const ranges: [number, number][] = [];
  let chars = 0;
  let bytes = 0;
  const cursor = tree.walk();
  try {
    for (;;) {
      if (cursor.nodeType === "comment") {
        const start = cursor.startIndex;
        const end = cursor.endIndex;
        bytes += Buffer.byteLength(source.slice(chars, start));
        chars = end;
        const length = Buffer.byteLength(source.slice(start, end));
        ranges.push([bytes, bytes + length]);
        bytes += length;
      } else if (cursor.gotoFirstChild()) {
        continue;
      }
      while (!cursor.gotoNextSibling()) {
        if (!cursor.gotoParent()) return ranges;
      }
    }
  } finally {
    cursor.delete();
    tree.delete();
  }
}

function isPaths(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((path: unknown) => typeof path === "string");
}

async function scanFiles() {
  const input: unknown = await Bun.stdin.json();
  if (
    !input ||
    typeof input !== "object" ||
    !("scripts" in input && isPaths(input.scripts)) ||
    !("shell" in input && isPaths(input.shell))
  ) {
    throw new Error("expected lists of script and shell paths");
  }
  const browserReasons = await browserReasonLines(input.scripts);
  const cloneLines = await cloneCommentLines(input.scripts);
  const changes = new Map<string, string>();
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  const shell = new Map<string, [number, number][]>();
  for (const path of [...input.scripts, ...input.shell]) {
    try {
      const source = decoder.decode(await Bun.file(path).arrayBuffer());
      if (input.shell.includes(path)) {
        shell.set(path, await shellCommentRanges(source));
      } else {
        const rewritten = stripJS(path, source, browserReasons.get(path), cloneLines.get(path));
        if (source !== rewritten) changes.set(path, rewritten);
      }
    } catch (err) {
      throw new Error(`${path}: ${err instanceof Error ? err.message : String(err)}`);
    }
  }
  console.log(
    JSON.stringify({ scripts: Object.fromEntries(changes), shell: Object.fromEntries(shell) })
  );
}

if (import.meta.main) await scanFiles();
