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
const INDENTING_CONTAINERS: readonly string[] = ["blockquote", "footnoteDefinition", "listItem"];

const STARTS_WITH_MARKER = /^[\t ]*(?:$|[-#*_=`~<|[+>:\d])/;
const MAY_OPEN_BLOCK =
  /^(?:$|#{1,6}(?:[\t ]|$)|[-*+](?:[\t ]|$)|[-*_=|][-*_=:|\t ]*$|`{3}|~{3}|>|:|\[\^|0*1[.)](?:[\t ]|$)|<\/?meta)/i;
const OPENS_BLOCK = /^(?:$|#{1,6}[\t ]|>|[-*+][\t ]+[^\t ]|0*1[.)][\t ]+[^\t ])/;

const ATTEMPTS = ["every line", "safe lines", "plain lines"] as const;

interface Writing {
  readonly keeps: (typeof ATTEMPTS)[number];
  doubtful: boolean;
  broken: boolean;
}
const writingOf = new WeakMap<State, Writing>();

function isSafe(line: string): boolean {
  const bare = line.replace(LEADING_BLANKS, "");
  if (line.startsWith(PAST_ANY_BLOCK)) return bare !== "" && !bare.startsWith(":");
  return !MAY_OPEN_BLOCK.test(bare) && !opensHtmlBlock(bare);
}

function opensBlock(line: string, state: State): boolean {
  if (isSafe(line)) return false;
  const bare = line.replace(LEADING_BLANKS, "");
  return line.slice(0, line.length - bare.length).includes("\t")
    ? state.stack.some((construct) => INDENTING_CONTAINERS.includes(construct))
    : OPENS_BLOCK.test(bare) || opensHtmlBlock(bare);
}

function keepsLine(line: string, state: State): boolean {
  const writing = writingOf.get(state);
  if (writing === undefined || !STARTS_WITH_MARKER.test(line)) return true;
  if (writing.keeps === "plain lines" || (writing.keeps === "safe lines" && !isSafe(line))) {
    return false;
  }
  writing.doubtful = true;
  writing.broken ||= opensBlock(line, state);
  return true;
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

function holdsWords(parent: Parent | undefined): boolean {
  return (
    parent?.type === "paragraph" &&
    (parent.children ?? []).some(
      (child) => child.type !== "html" && !(child.type === "text" && child.value.trim() === "")
    )
  );
}

function htmlHandler(node: Html, parent: Parent | undefined, state: State, info: Info): string {
  if (writesOneLine(state)) {
    const line = breaksAsSpaces(defaultHandlers.html(node));
    return state.stack.includes("tableCell") ? line.replace(BAR_IN_CELL, "$1\\|") : line;
  }
  const written = hardBreakHandlers.html(node, parent, state, info);
  if (startsLine(node, info) && !holdsWords(parent)) return written;
  const quoted = state.stack.includes("blockquote");
  const [first = "", ...later] = written.split("\n");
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
  const value = node.value ?? "";
  if (node.type === "inlineCode") return [breaksAsSpaces(value)];
  if (node.type === "html") return LINE_BREAK.test(value) ? [value.replace(/\s+/g, " ")] : [];
  return (node.children ?? []).flatMap(literalsIn);
}

function readsWithItsLiterals(written: string, node: TreeNode, quoted: boolean): boolean {
  const indent = quoted ? /^ {0,3}/ : LEADING_BLANKS;
  const [, ...later] = written.split("\n").map((line) => line.replace(indent, ""));
  if (later.some((line) => TYPED_OPENING.test(line) || readsAsDirective(line))) return false;
  const [block, ...rest] = engineReader.parse(written).children as TreeNode[];
  return (
    block?.type === node.type &&
    rest.length === 0 &&
    JSON.stringify(literalsIn(block)) === JSON.stringify(literalsIn(node))
  );
}

function keepingLiterals(write: Handle): Handle {
  return (node, parent, state, info) => {
    const first = node.children?.[0];
    const opening = first === undefined || startsLine(first, info) ? "" : "a ";
    let written = "";
    for (const keeps of ATTEMPTS) {
      const writing: Writing = { keeps, doubtful: false, broken: false };
      writingOf.set(state, writing);
      if (keeps !== "every line") forgetWrittenHtml(state);
      written = write(node, parent, state, info);
      const reads = () =>
        readsWithItsLiterals(opening + written, node, state.stack.includes("blockquote"));
      if (!writing.doubtful || (!writing.broken && reads())) break;
    }
    return written;
  };
}

const writeHeading = keepingLiterals(directiveLikeLineHandlers.heading);

function headingHandler(
  node: Heading,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const first = node.children?.[0];
  return node.depth < 3 && first?.type === "html" && opensHtmlBlock(first.value)
    ? writeHeading({ ...node, depth: 3 }, parent, state, info).slice(3 - node.depth)
    : writeHeading(node, parent, state, info);
}

const paragraphHandler = keepingLiterals((...args) => {
  const [node, , , info]: [Paragraph, unknown, State, Info] = args;
  const first = node.children?.[0];
  const hidesWords =
    first?.type === "html" &&
    opensHtmlBlock(first.value) &&
    startsLine(first, info) &&
    holdsWords(node);
  return (hidesWords ? ENCODED_SPACE : "") + directiveLikeLineHandlers.paragraph(...args);
});

export const literalLineBreakHandlers = {
  heading: headingHandler,
  html: htmlHandler,
  inlineCode: inlineCodeHandler,
  paragraph: paragraphHandler,
};
