import { directiveToMarkdown } from "mdast-util-directive";
import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import {
  escapingHeadingLines,
  escapingParagraphLines,
  readsAsDirective,
} from "./directive-like-lines.js";
import { engineReader } from "./engine-reader.js";
import {
  ENCODED_SPACE,
  opensHtmlBlock,
  PAST_ANY_BLOCK,
  writeHtmlAfterBreak,
} from "./hard-break-before-html.js";
import { pastIndent, TYPED_OPENING } from "./paragraph-lines.js";
import {
  breaksAsSpaces,
  followsCheckbox,
  LINE_BREAK,
  type LiteralKind,
  noteCheckbox,
  noteLiteralLines,
  startsLine,
  withLiteralLines,
  writesOneLine,
} from "./written-lines.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type InlineCode = Parameters<typeof defaultHandlers.inlineCode>[0];
type Html = Parameters<typeof defaultHandlers.html>[0];
type Heading = Parameters<typeof defaultHandlers.heading>[0];
type Paragraph = Parameters<typeof defaultHandlers.paragraph>[0];

interface Tree {
  readonly type: string;
  readonly children?: readonly Tree[];
}

const BAR_IN_CELL = /(?<!\\)((?:\\\\)*)\|/g;

const OPENS_BLOCK = [
  /^#{1,6}(?:[\t ]|$)/,
  /^>/,
  /^[-*+][\t ]+[^\t ]/,
  /^1[.)][\t ]+[^\t ]/,
  /^`{3,}[^`]*$/,
  /^~{3}/,
  /^(?:=+|-+)[\t ]*$/,
  /^(?:(?:-[\t ]*){3,}|(?:\*[\t ]*){3,}|(?:_[\t ]*){3,})$/,
  /^\[\^(?:\\.|[^\t \\[\]])+\]:/,
];
const DELIMITER_ROW = /^(?=.*[|:])\|?[\t ]*:?-+:?[\t ]*(?:\|[\t ]*:?-+:?[\t ]*)*\|?[\t ]*$/;

interface TypedBlock {
  readonly column: number;
  readonly colons: number;
}

const typedBlocks = new WeakMap<State, TypedBlock>();

function nestedTypedBlocks(node: Tree): number {
  const nested = Math.max(0, ...(node.children ?? []).map(nestedTypedBlocks));
  return node.type === "containerDirective" ? nested + 1 : nested;
}

interface Place {
  readonly column: number;
  readonly isHeading: boolean;
  readonly isQuoted: boolean;
  readonly typedBlock: TypedBlock | undefined;
}

function placeOf(node: { readonly type: string }, state: State, info: Info): Place {
  const quote = state.stack.lastIndexOf("blockquote");
  const isInTypedBlock = state.stack.lastIndexOf("containerDirective") > quote;
  return {
    column: info.lineShift,
    isHeading: node.type === "heading",
    isQuoted: quote >= 0,
    typedBlock: isInTypedBlock ? typedBlocks.get(state) : undefined,
  };
}

function closesTypedBlock(line: string, { column, typedBlock }: Place): boolean {
  if (typedBlock === undefined) return false;
  const colons = line.trim();
  const indent = column - typedBlock.column + line.indexOf(":");
  return (
    /^:+$/.test(colons) && colons.length >= typedBlock.colons && indent < PAST_ANY_BLOCK.length
  );
}

function withBlanksAsSpaces(line: string, column: number): string {
  const indent = pastIndent(line, { offset: 0, column });
  return " ".repeat(indent.column - column) + line.slice(indent.offset);
}

function cellsOf(row: string): number {
  const cells = row
    .trim()
    .replace(/^\|/, "")
    .replace(/\\[\\|]/g, "")
    .split("|");
  return cells.at(-1)?.trim() === "" ? cells.length - 1 : cells.length;
}

type LineAbove = string | undefined;

function makesTable(above: LineAbove, line: string, column: number): boolean {
  if (!DELIMITER_ROW.test(line)) return false;
  if (above === undefined) return true;
  const isPastAnyBlock = withBlanksAsSpaces(above, column).startsWith(PAST_ANY_BLOCK);
  return !isPastAnyBlock && cellsOf(above) === cellsOf(line);
}

function continuesParagraph(above: LineAbove, written: string, place: Place): boolean {
  const line = withBlanksAsSpaces(written, place.column);
  const bare = line.trimStart();
  if (bare === "") return false;
  const isPastAnyBlock = line.startsWith(PAST_ANY_BLOCK);
  if (!(isPastAnyBlock && place.isHeading) && TYPED_OPENING.test(bare.trimEnd())) return false;
  if (!(isPastAnyBlock && (place.isHeading || place.isQuoted)) && readsAsDirective(bare)) {
    return false;
  }
  if (isPastAnyBlock) return true;
  return !(
    closesTypedBlock(line, place) ||
    OPENS_BLOCK.some((shape) => shape.test(bare)) ||
    opensHtmlBlock(bare) ||
    makesTable(above, bare, place.column)
  );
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
  return noteLiteralLines(
    opensFence ? write(withoutFence(node.value)) : written,
    "code",
    state,
    info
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
  const written = writeHtmlAfterBreak(node, parent, state, info);
  const isHtmlBlock =
    parent?.children.length === 1 && startsLine(node, info) && startsHtmlBlock(node.value);
  if (isHtmlBlock) return written;
  return noteLiteralLines(written, "html", state, info);
}
htmlHandler.peek = defaultHandlers.html.peek;

const CHECKBOX = "[x] ";

function withoutIndent(line: string): string {
  return line.replace(/^[\t ]+/, "");
}

interface WrittenLine {
  readonly text: string;
  readonly lineBreak: string;
  readonly kind: LiteralKind | undefined;
}

function formThatContinues(
  above: LineAbove,
  { text, kind }: WrittenLine,
  joined: string,
  place: Place
): LineAbove {
  const forms = kind === "html" ? [text, PAST_ANY_BLOCK + withoutIndent(text)] : [text];
  if (kind === undefined) return text;
  return forms.find((form) => continuesParagraph(above, form + joined, place));
}

function joinedWhereNeeded(lines: readonly WrittenLine[], place: Place): string {
  const alone: LineAbove[] = [];
  for (const line of lines) alone.push(formThatContinues(alone.at(-1), line, "", place));
  const written: string[] = [];
  let joined = "";
  for (const [index, line] of [...lines.entries()].reverse()) {
    const kept = joined === "" ? alone[index] : formThatContinues(undefined, line, joined, place);
    if (kept === undefined) {
      joined = ` ${line.kind === "html" ? withoutIndent(line.text) : line.text}${joined}`;
    } else {
      written.push(line.lineBreak + kept + joined);
      joined = "";
    }
  }
  return written.reverse().join("");
}

function keepingLiterals(write: Handle): Handle {
  return (node, parent, state, info) => {
    const { written, kinds } = withLiteralLines(state, () => write(node, parent, state, info));
    if (kinds.size === 0) return written;
    const place = placeOf(node, state, info);
    const first = node.children?.[0];
    const checkbox = first !== undefined && followsCheckbox(first) ? CHECKBOX : "";
    const parts = (checkbox + written).split(new RegExp(`(${LINE_BREAK.source})`));
    const lines: WrittenLine[] = [];
    for (let index = 0; index < parts.length; index += 2) {
      const [text = ""] = parts.slice(index, index + 1);
      const [lineBreak = ""] = index === 0 ? [] : parts.slice(index - 1, index);
      lines.push({ text, lineBreak, kind: kinds.get(info.now.line + index / 2) });
    }
    return joinedWhereNeeded(lines, place).slice(checkbox.length);
  };
}

const writeHeading = escapingHeadingLines(keepingLiterals(defaultHandlers.heading));
const writeParagraph = escapingParagraphLines(keepingLiterals(defaultHandlers.paragraph));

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
  return writeHeading({ ...node, depth: 3 }, parent, state, info).slice(3 - node.depth);
}

function withoutBreakAfterLoneHtml(node: Paragraph): Paragraph {
  const [html, last, ...more] = node.children ?? [];
  if (html?.type !== "html" || last?.type !== "break" || more.length > 0) return node;
  const readsAsBlock =
    opensHtmlBlock(html.value) || engineReader.parse(html.value).children[0]?.type === "html";
  const value = readsAsBlock ? ENCODED_SPACE + html.value : html.value;
  return { ...node, children: [{ ...html, value }] };
}

function paragraphHandler(
  held: Paragraph,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const node = withoutBreakAfterLoneHtml(held);
  const first = node.children?.[0];
  noteCheckbox(held, parent, first);
  const written = writeParagraph(node, parent, state, info);
  const readsAsHtmlBlock =
    first?.type === "html" &&
    node.children.length > 1 &&
    startsLine(first, info) &&
    startsHtmlBlock(written);
  return (readsAsHtmlBlock ? ENCODED_SPACE : "") + written;
}

const writeTypedBlock = directiveToMarkdown().handlers?.containerDirective as Handle;

function typedBlockHandler(...args: Parameters<Handle>): string {
  const [node, , state, info] = args;
  const outer = typedBlocks.get(state);
  typedBlocks.set(state, { column: info.lineShift, colons: 2 + nestedTypedBlocks(node) });
  const written = writeTypedBlock(...args);
  if (outer === undefined) typedBlocks.delete(state);
  else typedBlocks.set(state, outer);
  return written;
}

export const literalLineBreakHandlers = {
  containerDirective: typedBlockHandler,
  heading: headingHandler,
  html: htmlHandler,
  inlineCode: inlineCodeHandler,
  paragraph: paragraphHandler,
};
