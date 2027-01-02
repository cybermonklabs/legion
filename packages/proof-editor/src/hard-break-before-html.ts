import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { TYPED_OPENING } from "./paragraph-lines.js";
import { applyParseRemarkPlugins } from "./remark-plugins.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Phrasing = Parent["children"][number];
type Break = Parameters<typeof defaultHandlers.break>[0];
type Html = Parameters<typeof defaultHandlers.html>[0];
type Root = Parameters<typeof defaultHandlers.root>[0];

export const PAST_ANY_BLOCK = "    ";

const UNNAMED_BLOCK_START = /^<(?:!--|\?|![A-Za-z]|!\[CDATA\[)/;
const RAW_BLOCK_START = new RegExp(`^<(?:${htmlRawNames.join("|")})(?:[\\t\\n\\r >]|$)`, "i");
const NAMED_BLOCK_START = new RegExp(
  `^</?(?:${htmlBlockNames.join("|")})(?:[\\t\\n\\r >]|/>|$)`,
  "i"
);
const SELF_CLOSING_RAW_TAG = new RegExp(`^<(?:${htmlRawNames.join("|")})/>`, "i");
const META_BLOCK_START = /^<\/?meta(?:[\n\r >]|\/>|$)/i;
const GOLDMARK_ATTRIBUTE = `(?:[\\r\\n \\t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[\\r\\n \\t]*=[\\r\\n \\t]*(?:[^"'=<>\`\\x00-\\x20]+|'[^']*'|"[^"]*"))?)`;
const META_COMPLETE_TAG = new RegExp(`^<meta(?=\\t)${GOLDMARK_ATTRIBUTE}+ *\\/?> *$`, "i");

function opensGoldmarkOnlyBlock(html: string, alone: boolean): boolean {
  return (
    SELF_CLOSING_RAW_TAG.test(html) ||
    META_BLOCK_START.test(html) ||
    (alone && META_COMPLETE_TAG.test(html.split("\n", 1)[0] ?? ""))
  );
}

function interruptsParagraph(html: string, alone: boolean): boolean {
  return (
    UNNAMED_BLOCK_START.test(html) ||
    RAW_BLOCK_START.test(html) ||
    NAMED_BLOCK_START.test(html) ||
    opensGoldmarkOnlyBlock(html, alone)
  );
}

export function opensHtmlBlock(html: string): boolean {
  return interruptsParagraph(html, true);
}

export function indexIn(parent: Parent, node: unknown, state: State): number {
  const index = state.indexStack[state.indexStack.length - 1] ?? -1;
  return parent.children[index] === node
    ? index
    : (parent.children as readonly unknown[]).indexOf(node);
}

function breaksLineBeforeHtml(parent: Parent, index: number, state: State, info: Info): boolean {
  const child = parent.children[index];
  const next = parent.children[index + 1];
  return (
    child?.type === "break" &&
    next?.type === "html" &&
    breakLineHtml.get(state)?.has(next) === true &&
    defaultHandlers.break(child, parent, state, info).endsWith("\n")
  );
}

function breakBeforeHtmlHandler(
  node: Break,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const written = defaultHandlers.break(node, parent, state, info);
  const spelled = written.endsWith("\n") && info.before === "\\" ? "  \n" : written;
  if (parent === undefined) return spelled;
  const index = indexIn(parent, node, state);
  if (parent.children[index + 1]?.type !== "html") return spelled;
  return breaksLineBeforeHtml(parent, index, state, info) ? spelled.slice(0, -1) : written;
}
breakBeforeHtmlHandler.peek = defaultHandlers.break;

interface TreeNode {
  readonly type: string;
  readonly depth?: number;
  readonly value?: unknown;
  readonly children?: readonly TreeNode[];
}

function htmlOnBreakLines(root: TreeNode): ReadonlySet<TreeNode> {
  const found = new Set<TreeNode>();
  let open = false;
  const phrasing = (node: TreeNode): void => {
    if (node.type === "break") open = true;
    else if (typeof node.value === "string") {
      if (node.type === "html" && open) found.add(node);
      if (/[\n\r]/.test(node.value)) open = false;
    }
    for (const child of node.children ?? []) phrasing(child);
  };
  const flow = (node: TreeNode): void => {
    if (node.type === "tableCell" || (node.type === "heading" && (node.depth ?? 0) >= 3)) return;
    if (node.type !== "paragraph" && node.type !== "heading") {
      for (const child of node.children ?? []) flow(child);
      return;
    }
    open = false;
    for (const child of node.children ?? []) phrasing(child);
  };
  flow(root);
  return found;
}

const breakLineHtml = new WeakMap<State, ReadonlySet<TreeNode>>();

export function startsOnBreakLine(html: Html, state: State): boolean {
  return breakLineHtml.get(state)?.has(html) === true;
}

function rootHandler(node: Root, parent: Parent | undefined, state: State, info: Info): string {
  breakLineHtml.set(state, htmlOnBreakLines(node));
  return defaultHandlers.root(node, parent, state, info);
}

function firstLineEnds(value: string, parent: Parent, next: Phrasing | undefined): boolean {
  return (
    value.includes("\n") ||
    (next === undefined
      ? parent.type === "paragraph" || parent.type === "heading"
      : next.type === "text" && next.value.startsWith("\n"))
  );
}

function writesLineEnding(node: Phrasing, parent: Parent, state: State, info: Info): boolean {
  if (node.type === "break") return defaultHandlers.break(node, parent, state, info).endsWith("\n");
  if ("value" in node && typeof node.value === "string") return /[\n\r]/.test(node.value);
  return (
    "children" in node &&
    (node.children as readonly Phrasing[]).some((child) =>
      writesLineEnding(child, node as Parent, state, info)
    )
  );
}

const htmlWritten = new WeakMap<State, WeakMap<Html, string>>();

export function forgetWrittenHtml(state: State): void {
  htmlWritten.delete(state);
}

function lineBefore(
  parent: Parent,
  index: number,
  state: State,
  info: Info,
  after: string
): string | undefined {
  for (let start = index - 1; start >= 0; start--) {
    const child = parent.children[start];
    if (child !== undefined && writesLineEnding(child, parent, state, info)) {
      const siblings = { ...parent, children: parent.children.slice(start, index) } as Parent;
      const written = state.containerPhrasing(siblings, { ...info, before: "\n", after });
      return written.slice(Math.max(written.lastIndexOf("\n"), written.lastIndexOf("\r")) + 1);
    }
  }
  return undefined;
}

export function goReadsAsDirective(line: string): boolean {
  const read = line.trimStart();
  if (read.startsWith(":::")) return read !== ":::" && !TYPED_OPENING.test(read);
  return /^::[A-Za-z0-9_-]/.test(read) || (/^:[A-Za-z0-9_-]/.test(read) && read.includes("{"));
}

export const engineReader = applyParseRemarkPlugins(unified().use(remarkParse), {
  rawHtml: "refuse",
  softBreaks: "space",
  typedBlocks: { mode: "none" },
});

function engineKeepsLine(above: string, line: string): boolean {
  const [paragraph, ...rest] = engineReader.parse(`|\n${above}\n${line}`).children;
  return rest.length === 0 && paragraph?.type === "paragraph" && paragraph.position?.end.line === 3;
}

export function changesParagraph(
  line: string,
  above: string | undefined,
  quoted: boolean
): boolean {
  return (
    opensGoldmarkOnlyBlock(line, true) ||
    (quoted && goReadsAsDirective(line)) ||
    !engineKeepsLine(above ?? "|", line) ||
    (above === undefined &&
      engineReader.parse(`|\n${line}\n${line}`).children.some((block) => block.type === "table"))
  );
}

function htmlAfterBreakHandler(
  node: Html,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const cached = htmlWritten.get(state)?.get(node);
  if (cached !== undefined) return cached;
  const value = defaultHandlers.html(node);
  if (parent === undefined) return value;
  const index = indexIn(parent, node, state);
  const afterBreak = breaksLineBeforeHtml(parent, index - 1, state, info);
  const indent =
    afterBreak &&
    interruptsParagraph(value, firstLineEnds(value, parent, parent.children[index + 1]))
      ? PAST_ANY_BLOCK
      : "";
  const [first = "", ...later] = value.split("\n");
  let html = value;
  if (later.length > 0 && breakLineHtml.get(state)?.has(node) === true) {
    const quoted = state.stack.includes("blockquote");
    const lines = [first];
    const before = afterBreak ? indent : lineBefore(parent, index, state, info, value.charAt(0));
    let above = before === undefined ? undefined : before + first;
    let held = false;
    for (const line of later) {
      const bare = line.replace(/^[\t ]+/, "");
      held ||= bare === "" || TYPED_OPENING.test(bare) || (!quoted && goReadsAsDirective(bare));
      const written = held
        ? line
        : changesParagraph(bare, above, quoted)
          ? PAST_ANY_BLOCK + bare
          : bare;
      lines.push(written);
      above = written;
    }
    html = lines.join("\n");
  }
  const written = afterBreak ? `\n${indent}${html}` : html;
  let cache = htmlWritten.get(state);
  if (cache === undefined) {
    cache = new WeakMap();
    htmlWritten.set(state, cache);
  }
  cache.set(node, written);
  return written;
}
htmlAfterBreakHandler.peek = defaultHandlers.html.peek;

export const hardBreakHandlers = {
  root: rootHandler,
  break: breakBeforeHtmlHandler,
  html: htmlAfterBreakHandler,
};
