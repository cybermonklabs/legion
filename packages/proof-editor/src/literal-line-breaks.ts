import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { directiveLikeLineHandlers, readsAsDirective } from "./directive-like-lines.js";
import {
  engineReader,
  forgetWrittenHtml,
  hardBreakHandlers,
  opensHtmlBlock,
  PAST_ANY_BLOCK,
} from "./hard-break-before-html.js";
import { TYPED_OPENING } from "./paragraph-lines.js";
import { breaksAsSpaces, LINE_BREAK, startsLine, writesOneLine } from "./written-lines.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type InlineCode = Parameters<typeof defaultHandlers.inlineCode>[0];
type Html = Parameters<typeof defaultHandlers.html>[0];
type Heading = Parameters<typeof defaultHandlers.heading>[0];
type Paragraph = Parameters<typeof defaultHandlers.paragraph>[0];

interface TreeNode {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly TreeNode[];
}

const ENCODED_SPACE = "&#x20;";
const LEADING_BLANKS = /^[\t ]+/;
const BAR_IN_CELL = /(?<!\\)((?:\\\\)*)\|/g;
const TAB_WIDTH = 4;

const MAY_OPEN_BLOCK =
  /^(?:$|#{1,6}(?:[\t ]|$)|[-*+](?:[\t ]|$)|[-*_=|][-*_=:|\t ]*$|`{3}|~{3}|>|:|\[\^|0*1[.)](?:[\t ]|$)|<\/?meta)/i;
const OPENS_BLOCK = /^(?:#{1,6}[\t ]|>|[-*+][\t ]+[^\t ]|1[.)][\t ]+[^\t ])/;

interface Writing {
  readonly keepsUnsafe: boolean;
  readonly column: number;
  doubtful: boolean;
  broken: boolean;
}
const writingOf = new WeakMap<State, Writing>();

function isSafe(line: string): boolean {
  const bare = line.replace(LEADING_BLANKS, "");
  if (line.startsWith(PAST_ANY_BLOCK)) return bare !== "" && !bare.startsWith(":");
  return !MAY_OPEN_BLOCK.test(bare) && !opensHtmlBlock(bare);
}

function withBlanksAsSpaces(line: string, column: number): string {
  const [blanks = ""] = LEADING_BLANKS.exec(line) ?? [];
  let end = column;
  for (const blank of blanks) end += blank === "\t" ? TAB_WIDTH - (end % TAB_WIDTH) : 1;
  return " ".repeat(end - column) + line.slice(blanks.length);
}

function opensBlock(line: string, column: number): boolean {
  const bare = line.replace(LEADING_BLANKS, "");
  if (bare === "") return true;
  return (
    !withBlanksAsSpaces(line, column).startsWith(PAST_ANY_BLOCK) &&
    (OPENS_BLOCK.test(bare) || opensHtmlBlock(bare))
  );
}

function keepsLine(line: string, state: State): boolean {
  const writing = writingOf.get(state);
  if (writing === undefined || isSafe(line)) return true;
  writing.doubtful = true;
  writing.broken ||= opensBlock(line, writing.column);
  return writing.keepsUnsafe;
}

function withoutFence(value: string): string {
  const backtick = value.indexOf("`");
  return breaksAsSpaces(value.slice(0, backtick)) + value.slice(backtick);
}

function writtenCode(
  node: InlineCode,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const keepingBreaks = { ...state, unsafe: [] };
  const write = (value: string) =>
    defaultHandlers.inlineCode({ ...node, value }, parent, keepingBreaks);
  const written = write(node.value);
  if (!LINE_BREAK.test(written)) return written;
  if (writesOneLine(state)) return write(breaksAsSpaces(node.value));
  const opensFence = startsLine(node, info) && written.startsWith("```");
  const value = opensFence ? withoutFence(node.value) : node.value;
  const [, ...later] = write(value).split(LINE_BREAK);
  const kept = later.map((line) => keepsLine(line, state));
  let index = 0;
  return write(
    value.replace(new RegExp(LINE_BREAK, "g"), (lineBreak) => (kept[index++] ? lineBreak : " "))
  );
}

function inlineCodeHandler(...args: Parameters<typeof writtenCode>): string {
  const written = writtenCode(...args);
  return args[2].stack.includes("tableCell") ? written.replace(/\|/g, "\\|") : written;
}
inlineCodeHandler.peek = () => "`";

function startsHtmlBlock(html: string): boolean {
  if (opensHtmlBlock(html)) return true;
  const [first = "", ...later] = html.split(LINE_BREAK);
  return (
    later.length > 0 &&
    first.trimEnd().endsWith(">") &&
    engineReader.parse(first).children[0]?.type === "html"
  );
}

function htmlHandler(node: Html, parent: Parent | undefined, state: State, info: Info): string {
  if (writesOneLine(state)) {
    const line = breaksAsSpaces(defaultHandlers.html(node));
    return state.stack.includes("tableCell") ? line.replace(BAR_IN_CELL, "$1\\|") : line;
  }
  const written = hardBreakHandlers.html(node, parent, state, info);
  const isHtmlBlock =
    parent?.children.length === 1 && startsLine(node, info) && startsHtmlBlock(node.value);
  if (isHtmlBlock) return written;
  const quoted = state.stack.includes("blockquote");
  const [first = "", ...later] = written.split(LINE_BREAK);
  return later.reduce((above, line, index) => {
    const followsBreak = index === 0 && first === "";
    if (followsBreak || keepsLine(line, state)) return `${above}\n${line}`;
    const bare = line.replace(LEADING_BLANKS, "");
    const joins = bare === "" || bare.startsWith(quoted ? ":::" : ":");
    return above + (joins ? " " : `\n${PAST_ANY_BLOCK}`) + bare;
  }, first);
}
htmlHandler.peek = hardBreakHandlers.html.peek;

function literalsIn(node: TreeNode): string[] {
  return node.type === "inlineCode" || node.type === "html"
    ? [(node.value ?? "").replace(/\s+/g, " ")]
    : (node.children ?? []).flatMap(literalsIn);
}

function readsWithItsLiterals(
  written: string,
  node: TreeNode,
  column: number,
  quoted: boolean
): boolean {
  const [opening = "", ...below] = written.split("\n");
  const lines = below.map((line) => withBlanksAsSpaces(line, column));
  const later = lines.map((line) => line.replace(quoted ? /^ {0,3}/ : LEADING_BLANKS, ""));
  if (later.some((line) => TYPED_OPENING.test(line) || readsAsDirective(line))) return false;
  const [block, ...rest] = engineReader.parse([opening, ...lines].join("\n"))
    .children as TreeNode[];
  return (
    block?.type === node.type &&
    rest.length === 0 &&
    JSON.stringify(literalsIn(block)) === JSON.stringify(literalsIn(node))
  );
}

function keepingLiterals(write: Handle): Handle {
  return (node, parent, state, info) => {
    const column = info.lineShift;
    const writing: Writing = { keepsUnsafe: true, column, doubtful: false, broken: false };
    writingOf.set(state, writing);
    const written = write(node, parent, state, info);
    if (!writing.doubtful) return written;
    const first = node.children?.[0];
    const opening = first === undefined || startsLine(first, info) ? "" : "a ";
    const quoted = state.stack.includes("blockquote");
    if (!writing.broken && readsWithItsLiterals(opening + written, node, column, quoted)) {
      return written;
    }
    writingOf.set(state, { ...writing, keepsUnsafe: false });
    forgetWrittenHtml(state);
    return write(node, parent, state, info);
  };
}

const writeHeading = keepingLiterals(directiveLikeLineHandlers.heading);

function headingHandler(
  node: Heading,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const written = writeHeading(node, parent, state, info);
  if (node.depth > 2 || node.children?.[0]?.type !== "html" || !startsHtmlBlock(written)) {
    return written;
  }
  forgetWrittenHtml(state);
  return writeHeading({ ...node, depth: 3 }, parent, state, info).slice(3 - node.depth);
}

const paragraphHandler = keepingLiterals((...args) => {
  const [node, , , info]: [Paragraph, unknown, State, Info] = args;
  const first = node.children?.[0];
  const written = directiveLikeLineHandlers.paragraph(...args);
  const readsAsHtmlBlock =
    first?.type === "html" &&
    node.children.length > 1 &&
    startsLine(first, info) &&
    startsHtmlBlock(written);
  return (readsAsHtmlBlock ? ENCODED_SPACE : "") + written;
});

export const literalLineBreakHandlers = {
  heading: headingHandler,
  html: htmlHandler,
  inlineCode: inlineCodeHandler,
  paragraph: paragraphHandler,
};
