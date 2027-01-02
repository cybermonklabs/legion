import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { directiveLikeLineHandlers } from "./directive-like-lines.js";
import {
  engineReader,
  forgetWrittenHtml,
  goReadsAsDirective,
  hardBreakHandlers,
  opensHtmlBlock,
  PAST_ANY_BLOCK,
  startsOnBreakLine,
} from "./hard-break-before-html.js";
import { breaksAsSpaces, LINE_BREAK, startsLine, writesOneLine } from "./written-lines.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type InlineCode = Parameters<typeof defaultHandlers.inlineCode>[0];
type Html = Parameters<typeof defaultHandlers.html>[0];
type Heading = Parameters<typeof defaultHandlers.heading>[0];

interface TreeNode {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly TreeNode[];
}

const MARKERS_ALONE = /^[-*_=:|\t ]*$/;

const LITERALS = ["html", "inlineCode"] as const;
type Literal = (typeof LITERALS)[number];

interface Lines {
  readonly doubtful: Set<Literal>;
  readonly settled: Set<Literal>;
}
const linesOf = new WeakMap<State, Lines>();

function opensNoBlock(indented: string): boolean {
  const line = indented.replace(/^[\t ]+/, "");
  switch (line.charAt(0)) {
    case "#":
      return /^#{1,6}[^#\t ]|^#{7}/.test(line);
    case "-":
    case "*":
      return /^.[^\t ]/.test(line) && !MARKERS_ALONE.test(line);
    case "_":
    case "=":
    case "|":
      return !MARKERS_ALONE.test(line);
    case "`":
    case "~":
      return /^(.)\1?(?!\1)/.test(line);
    case "<":
      return !/^<\/?meta/i.test(line) && !opensHtmlBlock(line);
    case "[":
      return !line.startsWith("[^");
    default:
      return /^\d+[.)][^\t ]|^(?!0*1[.)])\d+[.)]/.test(line);
  }
}

function withBreaksPutBack(value: string, written: string, joined: string, state: State): string {
  const lines = written.split(LINE_BREAK);
  const breaks = value.match(new RegExp(LINE_BREAK, "g")) ?? [];
  const values = value.split(LINE_BREAK);
  let settled = values[0] ?? "";
  let end = lines[0]?.length ?? 0;
  breaks.forEach((lineBreak, index) => {
    const line = lines[index + 1] ?? "";
    const keeps = joined.startsWith(lineBreak, end);
    const putsBack = !keeps && opensNoBlock(line);
    if (putsBack) linesOf.get(state)?.doubtful.add("inlineCode");
    settled += (keeps || putsBack ? lineBreak : " ") + (values[index + 1] ?? "");
    end += (keeps ? lineBreak.length : 1) + line.length;
  });
  return settled;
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
  const write = (value: string, as: State) =>
    defaultHandlers.inlineCode({ ...node, value }, parent, as);
  if (!LINE_BREAK.test(node.value)) return write(node.value, state);
  if (writesOneLine(state)) return write(breaksAsSpaces(node.value), state);
  const keepingBreaks = { ...state, unsafe: [] };
  const fenced = startsLine(node, info) && write(node.value, keepingBreaks).startsWith("```");
  const value = fenced ? withoutFence(node.value) : node.value;
  const joined = write(value, state);
  if (linesOf.get(state)?.settled.has("inlineCode")) return joined;
  const written = write(value, keepingBreaks);
  return written === joined
    ? joined
    : write(withBreaksPutBack(value, written, joined, state), keepingBreaks);
}

function inlineCodeHandler(...args: Parameters<typeof writtenCode>): string {
  const written = writtenCode(...args);
  return args[2].stack.includes("tableCell") ? written.replace(/\|/g, "\\|") : written;
}
inlineCodeHandler.peek = () => "`";

function htmlHandler(node: Html, parent: Parent | undefined, state: State, info: Info): string {
  if (writesOneLine(state)) return breaksAsSpaces(defaultHandlers.html(node));
  const written = hardBreakHandlers.html(node, parent, state, info);
  if (startsOnBreakLine(node, state) || startsLine(node, info)) return written;
  const [first = "", ...later] = written.split("\n");
  const indented = later.map((line) => {
    const bare = line.replace(/^[\t ]+/, "");
    return /^\p{L}/u.test(bare) || opensNoBlock(bare) ? line : PAST_ANY_BLOCK + bare;
  });
  const lines = linesOf.get(state);
  const refused = state.stack.includes("blockquote") && later.some(goReadsAsDirective);
  if (!refused && !lines?.settled.has("html")) {
    if (indented.some((line, index) => line !== later[index])) lines?.doubtful.add("html");
    return written;
  }
  return [first, ...indented].join("\n");
}
htmlHandler.peek = hardBreakHandlers.html.peek;

function literalsIn(node: TreeNode): string[] {
  const value = node.value ?? "";
  if (node.type === "inlineCode") return [breaksAsSpaces(value)];
  if (node.type === "html") return LINE_BREAK.test(value) ? [value.replace(/\s+/g, " ")] : [];
  return (node.children ?? []).flatMap(literalsIn);
}

function readsWithItsLiterals(written: string, node: TreeNode): boolean {
  const [block, ...rest] = engineReader.parse(`a ${written}`).children as TreeNode[];
  return (
    block?.type === node.type &&
    rest.length === 0 &&
    JSON.stringify(literalsIn(block)) === JSON.stringify(literalsIn(node))
  );
}

function keepingLiterals(write: Handle): Handle {
  return (node, parent, state, info) => {
    const lines: Lines = { doubtful: new Set(), settled: new Set() };
    linesOf.set(state, lines);
    let written = write(node, parent, state, info);
    for (const literal of LITERALS) {
      if (!lines.doubtful.has(literal)) continue;
      if (readsWithItsLiterals(written, node)) break;
      lines.settled.add(literal);
      lines.doubtful.clear();
      forgetWrittenHtml(state);
      written = write(node, parent, state, info);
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
  const [first] = node.children;
  return node.depth < 3 && first?.type === "html" && opensHtmlBlock(first.value)
    ? writeHeading({ ...node, depth: 3 }, parent, state, info).slice(3 - node.depth)
    : writeHeading(node, parent, state, info);
}

export const literalLineBreakHandlers = {
  heading: headingHandler,
  html: htmlHandler,
  inlineCode: inlineCodeHandler,
  paragraph: keepingLiterals(directiveLikeLineHandlers.paragraph),
};
