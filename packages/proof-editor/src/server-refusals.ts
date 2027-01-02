import type {
  RefusedTypedBlock,
  TextCounts,
  TextRefusalKind,
  WideRow,
} from "@legion/contracts/dispatch-editor-text";
import { htmlBlockNames } from "micromark-util-html-tag-name";
import { maxBlockNesting } from "./block-nesting.js";
import { type BlockSchema, typedBlockRefusal } from "./block-schema.js";
import {
  ancestorsOf,
  endOf,
  firstIn,
  HOLD_WORDS,
  type Lines,
  nextBlock,
  pathOf,
  type Seat,
  startOf,
} from "./block-seats.js";
import { maxDirectiveNesting } from "./directive-container.js";
import { deepestMarks } from "./mark-depth.js";
import { TYPED_BLOCK_OPENING } from "./paragraph-lines.js";
import { typedDefinitionRefusal, unclosedTypedBlock } from "./strict-typed-refusals.js";
import { type MdastNode, openingLineOf } from "./typed-block-drawing.js";

interface RefusedForm {
  readonly row?: WideRow;
  readonly typed?: RefusedTypedBlock;
}

export class ServerRefusal extends Error {
  readonly kind: TextRefusalKind;
  readonly form: RefusedForm;

  constructor(kind: TextRefusalKind, reason: string, form: RefusedForm = {}) {
    super(reason);
    this.kind = kind;
    this.form = form;
  }
}

export interface FoundRefusal {
  readonly seat: Seat;
  readonly readInOldTexts: boolean;
  readonly refusal: ServerRefusal;
}

const MAX_INLINE_NESTING = 100;

const MAX_ELEMENTS = 65_536;

const MAX_PADDING_CELLS = 10_000;

const OPENING_WORDS = 40;

const CONTAINERS: Readonly<Record<string, true>> = {
  blockquote: true,
  containerDirective: true,
  footnoteDefinition: true,
  list: true,
  listItem: true,
};

const SCHEMA = (reason: string) => new ServerRefusal("schema", reason);

const BLOCK_HTML = "block HTML is not accepted by Proof";

const BROWSER_BLOCK_HTML =
  "opens with HTML the browser editor's parser reads as a block of HTML where goldmark reads the text of a paragraph: that parser takes a tab in the line's indentation, inside the tag or after it as goldmark takes spaces, and reads a closing tag of script, pre or style as a block as well; escape the < to write it as text";

const ATTRIBUTE =
  "(?:[ \\t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[ \\t]*=[ \\t]*(?:[^\"'=<>`\\x00-\\x20]+|'[^']*'|\"[^\"]*\"))?)";

const COMPLETE_TAG = new RegExp(
  `^ {0,3}<(/ *)?([a-zA-Z]+[a-zA-Z0-9-]*)(${ATTRIBUTE}*) *(?:>|/>) *$`
);

const BLOCK_TAG = /^ {0,3}<(?:\/ *)?([a-zA-Z]+[a-zA-Z0-9-]*)(?: .*|>.*|\/>.*|)$/;

const OTHER_HTML =
  /^ {0,3}<(?:!--|\?|![a-z]|!\[CDATA\[|(?:script|pre|style|textarea)(?:\s.*|>.*|\/>.*|)$)/i;

const TAG_NAME = /^[ \t]*<(\/?)([a-zA-Z][a-zA-Z0-9-]*)/;

const RAW_NAMES = new Set(["script", "pre", "style"]);

function isBlockTag(name: string): boolean {
  return htmlBlockNames.includes(name.toLowerCase());
}

function goldmarkReadsABlock(line: string): boolean {
  if (OTHER_HTML.test(line)) return true;
  const complete = COMPLETE_TAG.exec(line);
  if (complete !== null) {
    const [, closing, name, attributes] = complete;
    if (isBlockTag(name)) return true;
    if (!RAW_NAMES.has(name.toLowerCase()) && !(closing === "/" && attributes !== "")) return true;
  }
  const block = BLOCK_TAG.exec(line);
  return block !== null && isBlockTag(block[1]);
}

function isATagAlone(line: string): boolean {
  const tag = TAG_NAME.exec(line);
  if (tag === null || isBlockTag(tag[2])) return false;
  return tag[1] === "/" || !/^(?:script|pre|style|textarea)$/i.test(tag[2]);
}

function isIndentedCode(node: MdastNode, text: string): boolean {
  return (
    node.type === "code" && !/^(?:`{3}|~{3})/.test(text.slice(startOf(node), startOf(node) + 3))
  );
}

function opensNoItemInAParagraph(list: MdastNode, lines: Lines): boolean {
  const { ordered, start } = list as { ordered?: boolean | null; start?: number | null };
  return (
    (ordered === true && start !== 1) ||
    /^(?:[-+*]|[0-9]+[.)])[ \t]*$/.test(lines.restOfLine(startOf(list)))
  );
}

function isUnderlined(heading: MdastNode, lines: Lines): boolean {
  return !lines.restOfLine(startOf(heading)).startsWith("#");
}

function continuesAParagraph(node: MdastNode, lines: Lines): boolean {
  switch (node.type) {
    case "containerDirective":
    case "definition":
    case "paragraph":
    case "table":
      return true;
    case "code":
      return isIndentedCode(node, lines.text);
    case "heading":
      return isUnderlined(node, lines);
    case "html":
      return isATagAlone((node.value ?? "").split("\n")[0]);
    case "list":
      return opensNoItemInAParagraph(node, lines);
  }
  return false;
}

function continuesLazily(seat: Seat, lines: Lines): boolean {
  const following = nextBlock(seat);
  return (
    following !== undefined &&
    following.after !== seat &&
    !(seat.node.type === "table" && following.next.type === "list") &&
    lines.followsRightAfter(following.next, seat.node) &&
    continuesAParagraph(following.next, lines)
  );
}

function htmlRefusal(seat: Seat, lines: Lines): ServerRefusal | undefined {
  const { node } = seat;
  const written = (node.value ?? "").split("\n");
  if (goldmarkReadsABlock(written[0])) return new ServerRefusal("html", BLOCK_HTML);
  if (isATagAlone(written[0]) && written.length === 1 && !continuesLazily(seat, lines))
    return undefined;
  const line = lines.lineOf(startOf(node));
  return new ServerRefusal(
    "html",
    `${BLOCK_HTML}: line ${lines.numberOf(startOf(node))}, ${JSON.stringify(lines.restOfLine(lines.startOf(line)))}, ${BROWSER_BLOCK_HTML}`
  );
}

const BARE_DASH = /^-[ \t]*$/;

function underlinesTheTable(seat: Seat, lines: Lines): boolean {
  const { node, siblings, index } = seat;
  const [table, list] = siblings.slice(index + 1, index + 3);
  return (
    table?.type === "table" &&
    list?.type === "list" &&
    lines.followsRightAfter(table, node) &&
    lines.followsRightAfter(list, table) &&
    BARE_DASH.test(lines.restOfLine(startOf(list)))
  );
}

const LABEL_WITH_A_SPACE = /^\[\^((?:\\[!-/:-@[-`{-~]|[^[\]\n])*)\]:/;

const FOOTNOTE_LABEL_WITH_A_SPACE =
  "a footnote definition whose label holds whitespace, which the browser editor's parser reads as a paragraph";

export function opensAFootnoteWithASpace(line: string): boolean {
  const label = LABEL_WITH_A_SPACE.exec(line)?.[1];
  return label !== undefined && /[ \t]/.test(label) && label.trim() !== "";
}

const OPENS_A_CONTAINER =
  /^(?:>|(?:[-+*]|[0-9]{1,9}[.)])(?:[ \t]|$)|:::[A-Za-z0-9_-]+\{.*\}$|\[\^(?:\\.|[^[\]\s\\])+\]:)/;

const OPENS_A_LIST = /^(?:[-+*]|[0-9]{1,9}[.)])(?:[ \t]|$)/;

export function* linesOfWords(
  seat: Seat,
  lines: Lines
): Generator<{ offset: number; written: string }> {
  const ancestors = ancestorsOf(seat);
  const from = lines.lineOf(startOf(seat.node));
  const to = lines.lineOf(endOf(seat.node));
  for (let line = from; line <= to; line++) {
    const { offset, indent } =
      line === from ? { offset: startOf(seat.node), indent: 0 } : lines.wordsOf(line, ancestors);
    if (indent < 4) yield { offset, written: lines.restOfLine(offset) };
  }
}

function paragraphLineRefusal(seat: Seat, lines: Lines): ServerRefusal | undefined {
  for (const { written } of linesOfWords(seat, lines)) {
    if (opensAFootnoteWithASpace(written)) return SCHEMA(FOOTNOTE_LABEL_WITH_A_SPACE);
  }
  return undefined;
}

function blockOpenedTooDeep(seat: Seat, lines: Lines): ServerRefusal | undefined {
  if (seat.node.type !== "paragraph") return undefined;
  const around = ancestorsOf(seat).filter(({ type }) => CONTAINERS[type]);
  const nesting = around.length;
  const isInTypedBlocks =
    around.filter(({ type }) => type === "containerDirective").length >= maxDirectiveNesting;
  if (!isInTypedBlocks && nesting + 2 <= maxBlockNesting) return undefined;
  for (const { offset, written } of linesOfWords(seat, lines)) {
    if (isInTypedBlocks && TYPED_BLOCK_OPENING.test(written)) {
      return SCHEMA(
        `line ${lines.numberOf(offset)} opens a typed block inside ${maxDirectiveNesting} typed blocks; a document nests at most ${maxDirectiveNesting} typed blocks`
      );
    }
    const opens = OPENS_A_LIST.test(written) ? 2 : 1;
    if (nesting + opens > maxBlockNesting && OPENS_A_CONTAINER.test(written)) {
      return SCHEMA(
        `line ${lines.numberOf(offset)} opens a block inside ${maxBlockNesting} blocks; a document nests at most ${maxBlockNesting} blocks (quotes, lists and their items, typed blocks and footnote definitions)`
      );
    }
  }
  return undefined;
}

function codeRefusal({ node, siblings, index }: Seat, lines: Lines): ServerRefusal | undefined {
  if (!isIndentedCode(node, lines.text)) {
    const written = /^[ \t]*(?:`{3,}|~{3,})[ \t]*([^ \t]*)/.exec(openingLineOf(node, lines.text));
    const { lang } = node as { lang?: string | null };
    return (written?.[1] ?? "").replaceAll("\0", "\ufffd") === (lang ?? "")
      ? undefined
      : SCHEMA(
          "a code block whose language holds a backslash escape or a character reference, which the browser editor's parser decodes and goldmark keeps as written"
        );
  }
  const before = siblings[index - 1];
  const held =
    before?.type === "list"
      ? "list"
      : before?.type === "blockquote" && lines.followsRightAfter(node, before)
        ? "quote"
        : undefined;
  if (held === undefined) return undefined;
  const next = siblings[index + 1];
  const split = next !== undefined && isIndentedCode(next, lines.text);
  return split || node.value?.includes("\n")
    ? SCHEMA(
        `an indented code block right after a ${held}, which the browser editor's parser splits after its first line`
      )
    : undefined;
}

function firstWords(text: string): string {
  const characters = Array.from(text);
  if (characters.length <= OPENING_WORDS) return text;
  return `${characters.slice(0, OPENING_WORDS).join("").replace(/ +$/, "")}…`;
}

function tableRefusal(seat: Seat, lines: Lines): ServerRefusal | undefined {
  const { node } = seat;
  if (continuesLazily(seat, lines)) {
    return SCHEMA(
      "a table a line continuing its container lazily would be a row of, which the browser editor's parser reads as ending the table and the container"
    );
  }
  const next = seat.siblings[seat.index + 1];
  const opensABlock =
    next !== undefined &&
    lines.followsRightAfter(next, node) &&
    (isIndentedCode(next, lines.text) ||
      (next.type === "list" &&
        opensNoItemInAParagraph(next, lines) &&
        !BARE_DASH.test(lines.restOfLine(startOf(next)))));
  if (opensABlock) {
    return SCHEMA(
      "a table a line opening another block would be a row of - a list item that cannot interrupt a paragraph, or indented code - which the browser editor's parser reads as that block after the table"
    );
  }
  const [header, ...rows] = node.children ?? [];
  const width = header?.children?.length ?? 0;
  for (const row of rows) {
    const cells = row.children ?? [];
    if (!cells.slice(width).some(({ children = [] }) => children.length > 0)) continue;
    const opening = firstWords(lines.text.slice(startOf(row), endOf(row)).trim());
    const wide = { cells: cells.length, width, opening };
    return new ServerRefusal(
      "row",
      `a table row holding ${cells.length} cells where its table has ${width}, written "${opening}"`,
      { row: wide }
    );
  }
  return undefined;
}

const MALFORMED_DIRECTIVE =
  "typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported";

function isAnOldOpener(directive: MdastNode, lines: Lines): boolean {
  const opening = openingLineOf(directive, lines.text);
  return !TYPED_BLOCK_OPENING.test(opening) || lines.endsInCr(startOf(directive) + opening.length);
}

const ATTRIBUTE_WRITTEN =
  /\s*(?:#([^\s"#&'.<=>`}]+)|\.[A-Za-z0-9_-]+|([A-Za-z0-9_-]+)(?:="([^"]*)"|(?= |$)))(?=\s|$)/y;

function repeatsOrMisspellsAnAttribute(opening: string): boolean {
  const written = opening.slice(opening.indexOf("{") + 1, opening.lastIndexOf("}")).trim();
  const named = new Set<string>();
  ATTRIBUTE_WRITTEN.lastIndex = 0;
  while (ATTRIBUTE_WRITTEN.lastIndex < written.length) {
    const attribute = ATTRIBUTE_WRITTEN.exec(written);
    if (attribute === null) return true;
    const [, id, key = id === undefined ? undefined : "id", value] = attribute;
    if (key === undefined) continue;
    if (key === "blockId" || named.has(key) || (key === "id" && !(id ?? value))) return true;
    named.add(key);
  }
  return false;
}

function lazyParagraphIn(seat: Seat, lines: Lines): boolean {
  let last: Seat = seat;
  for (;;) {
    const children = HOLD_WORDS[last.node.type] ? [] : (last.node.children ?? []);
    const node = children.at(-1);
    if (node === undefined) break;
    if (node.type === "containerDirective") return false;
    last = { node, siblings: children, index: children.length - 1, above: last };
  }
  if (last.node.type !== "paragraph") return false;
  const following = nextBlock(last);
  return (
    following !== undefined &&
    pathOf(following.after).length < pathOf(seat).length &&
    lines.followsRightAfter(following.next, last.node) &&
    continuesAParagraph(following.next, lines)
  );
}

function holds(seat: Seat, type: string): boolean {
  for (let at = seat.above; at !== undefined; at = at.above) {
    if (at.node.type === type) return true;
  }
  return false;
}

function directiveRefusal(
  seat: Seat,
  lines: Lines,
  schema: BlockSchema
): ServerRefusal | undefined {
  const { node, above } = seat;
  const { name = "", attributes = {} } = node;
  if (
    isAnOldOpener(node, lines) ||
    repeatsOrMisspellsAnAttribute(openingLineOf(node, lines.text))
  ) {
    return SCHEMA(MALFORMED_DIRECTIVE);
  }
  if (above === undefined) {
    const unclosed = unclosedTypedBlock({ type: "root", children: [node] }, lines.text);
    if (unclosed !== undefined) return SCHEMA(unclosed.reason);
  }
  if (lazyParagraphIn(seat, lines)) {
    return SCHEMA(
      `typed block ${JSON.stringify(name)} holds a line continuing a paragraph in a typed block from outside the block's container, which the browser editor's parser reads as ending the typed block`
    );
  }
  const reason = typedBlockRefusal(schema, { name, attributes });
  if (reason === undefined) return undefined;
  const typed = { name, attributes: { ...attributes }, line: lines.numberOf(startOf(node)) };
  return new ServerRefusal("typed", reason, { typed });
}

function paragraphRefusal(seat: Seat, lines: Lines): ServerRefusal | undefined {
  if (underlinesTheTable(seat, lines)) {
    return SCHEMA(
      "a lone - under a table that text stands before in its paragraph, which the browser editor's parser reads as an empty list item after the table, and goldmark as the underline of a heading holding that text"
    );
  }
  return paragraphLinesRefusal(seat, lines);
}

const CONTINUES_A_PARAGRAPH = /^("(?:[^"\\]|\\.)*") (continues .* lines around it)(; .*)$/;

function paragraphLinesRefusal(seat: Seat, lines: Lines): ServerRefusal | undefined {
  const directive = lines.directiveLineIn(seat);
  if (directive === undefined) return paragraphLineRefusal(seat, lines);
  const [, written, continues, advice] = CONTINUES_A_PARAGRAPH.exec(directive.reason) ?? [];
  return SCHEMA(
    written === undefined
      ? directive.reason
      : `line ${lines.numberOf(directive.offset)}, ${written}, ${continues}, and inline text holds no block${advice}`
  );
}

function definitionRefusal(seat: Seat): ServerRefusal | undefined {
  if (holds(seat, "footnoteDefinition")) {
    return SCHEMA(
      "a footnote definition inside another footnote definition, where the browser editor reads a line of = or - continuing the inner one's paragraph as a heading's underline"
    );
  }
  if (!holds(seat, "containerDirective")) return undefined;
  const reason = typedDefinitionRefusal(seat.node, holds(seat, "listItem"));
  return reason === undefined ? undefined : SCHEMA(reason);
}

function blockRefusal(seat: Seat, lines: Lines, schema: BlockSchema): ServerRefusal | undefined {
  const { node } = seat;
  switch (node.type) {
    case "code":
      return codeRefusal(seat, lines);
    case "containerDirective":
      return directiveRefusal(seat, lines, schema);
    case "definition":
      return SCHEMA(
        opensAFootnoteWithASpace(lines.restOfLine(startOf(node)))
          ? FOOTNOTE_LABEL_WITH_A_SPACE
          : "unsupported markdown block LinkReferenceDefinition"
      );
    case "footnoteDefinition":
      return definitionRefusal(seat);
    case "heading":
      return isUnderlined(node, lines) ? paragraphLinesRefusal(seat, lines) : undefined;
    case "html":
      return htmlRefusal(seat, lines);
    case "paragraph":
      return paragraphRefusal(seat, lines);
    case "table":
      return tableRefusal(seat, lines);
  }
  return undefined;
}

export function refusedBlocks(
  blocks: readonly MdastNode[],
  lines: Lines,
  schema: BlockSchema
): FoundRefusal[] {
  const refused: FoundRefusal[] = [];
  firstIn(blocks, (seat) => {
    const refusal = blockRefusal(seat, lines, schema);
    if (refusal === undefined) return undefined;
    const readInOldTexts =
      seat.node.type === "containerDirective" && isAnOldOpener(seat.node, lines);
    refused.push({ seat, refusal, readInOldTexts });
    return undefined;
  });
  return refused;
}

export function opensHtmlBeforeDefinitions(blocks: readonly MdastNode[], lines: Lines): boolean {
  const first = firstIn(blocks, (seat) => {
    if (seat.node.type === "definition") return "definition";
    return seat.node.type === "html" && htmlRefusal(seat, lines) !== undefined ? "html" : undefined;
  });
  return first === "html";
}

function endsAQuote(seat: Seat, last: Seat): boolean {
  for (let at: Seat | undefined = seat; at !== undefined; at = at.above) {
    if (at.node.type === "blockquote") return true;
    if (at === last) return false;
  }
  return false;
}

export function refusedSpacing(
  blocks: readonly MdastNode[],
  lines: Lines
): ServerRefusal | undefined {
  return firstIn(blocks, (seat) => {
    if (seat.node.type !== "listItem" || (seat.node.children ?? []).length > 0) return undefined;
    const following = nextBlock(seat);
    if (
      following === undefined ||
      lines.lineOf(startOf(following.next)) < lines.lineOf(endOf(seat.node)) + 2 ||
      !holds(following.after, "listItem") ||
      endsAQuote(seat, following.after)
    ) {
      return undefined;
    }
    return SCHEMA(
      "an empty list item followed by a blank line inside another list item, where goldmark ends the outer item and the browser editor does not"
    );
  });
}

export function refusedReference(tree: MdastNode, keyOf: (label: string) => string) {
  type Labelled = MdastNode & { identifier?: string; label?: string };
  const defined = new Map<string, string>();
  const references: Labelled[] = [];
  const look = (node: Labelled) => {
    const { identifier = "", label = "" } = node;
    if (node.type === "footnoteDefinition" && !defined.has(identifier))
      defined.set(identifier, label);
    if (node.type === "footnoteReference") references.push(node);
    node.children?.forEach(look);
  };
  look(tree);
  for (const { identifier = "", label = "" } of references) {
    const definition = defined.get(identifier);
    if (definition === undefined || keyOf(definition) === keyOf(label)) continue;
    return SCHEMA(
      `footnote reference ${JSON.stringify(label)} matches its definition ${JSON.stringify(definition)} only as written, before their character references are decoded, which the document's markdown cannot keep`
    );
  }
  return undefined;
}

const SIGNS_OF_MARKS = /[[*_~`<]/g;

const IMAGES: ReadonlySet<string> = new Set(["image", "imageReference"]);

const LINKS: ReadonlySet<string> = new Set(["link", "linkReference"]);

function couldNestTooDeep(written: string, around: number): boolean {
  const signs = written.match(SIGNS_OF_MARKS)?.length ?? 0;
  return around + signs >= MAX_INLINE_NESTING;
}

function descriptionOf(image: MdastNode, text: string): string {
  const described = text.slice(startOf(image) + 1, endOf(image));
  return `\\${described.replace(/(\r\n?|\n)[\t >]+/g, "$1")}`;
}

const OPENS_A_MARK = /^\s*<span\b.*\s(?:data-proof="(?:comment|suggestion)"|data-dispatch="ask")/s;

const CLOSES_A_MARK = /^\s*<\/span>\s*$/i;

interface AroundWords {
  readonly text: string;
  readonly marks: number;
  readonly spans: number | undefined;
}

function imageNestsTooDeep(image: MdastNode & { alt?: string | null }, around: AroundWords) {
  const { text, marks } = around;
  const description = descriptionOf(image, text);
  if (!image.alt || !couldNestTooDeep(description.slice(2), marks + 1)) return false;
  return marks + 1 + deepestMarks(description) > MAX_INLINE_NESTING;
}

function nestsTooDeep(node: MdastNode, around: AroundWords): boolean {
  const { children = [], type } = node;
  if (IMAGES.has(type)) return imageNestsTooDeep(node, around);
  if (children.length === 0 && type !== "inlineCode") return false;
  const { marks, spans = 0 } = around;
  const holdsAnImageAlone =
    LINKS.has(type) && children.length === 1 && IMAGES.has(children[0].type);
  if (marks + (holdsAnImageAlone ? 0 : spans) >= MAX_INLINE_NESTING) return true;
  return holdTooManyMarks(children, { ...around, marks: marks + 1 });
}

function holdTooManyMarks(run: readonly MdastNode[], around: AroundWords): boolean {
  let { spans } = around;
  return run.some((node) => {
    if (around.spans === undefined || spans === undefined || node.type !== "html") {
      return nestsTooDeep(node, { ...around, spans });
    }
    const tag = node.value ?? "";
    if (OPENS_A_MARK.test(tag)) spans += 1;
    else if (CLOSES_A_MARK.test(tag)) spans = Math.max(around.spans, spans - 1);
    return around.marks + spans > MAX_INLINE_NESTING;
  });
}

function runsOfWords(node: MdastNode): readonly (readonly MdastNode[])[] {
  const { children = [] } = node;
  return node.type === "table"
    ? children.flatMap((row) => (row.children ?? []).flatMap(runsOfWords))
    : [children];
}

export function refusedNesting(
  blocks: readonly MdastNode[],
  lines: Lines,
  countsSpans: boolean
): ServerRefusal | undefined {
  return firstIn(blocks, (seat) => {
    const { node } = seat;
    const deepBlock = blockOpenedTooDeep(seat, lines);
    if (deepBlock !== undefined || !HOLD_WORDS[node.type]) return deepBlock;
    if (!couldNestTooDeep(lines.text.slice(startOf(node), endOf(node)), 0)) return undefined;
    const words = { text: lines.text, marks: 0, spans: countsSpans ? 0 : undefined };
    if (!runsOfWords(node).some((run) => holdTooManyMarks(run, words))) return undefined;
    return SCHEMA(
      `line ${lines.numberOf(startOf(node))} starts text nested inside more than ${MAX_INLINE_NESTING} inline marks; a document nests at most ${MAX_INLINE_NESTING} inline marks (emphasis, strong, strikethrough, links, images and code)`
    );
  });
}

export function refusedSize({ elements, cells }: TextCounts): ServerRefusal | undefined {
  if (elements > MAX_ELEMENTS) {
    return new ServerRefusal(
      "elements",
      `this write's markdown makes more than ${MAX_ELEMENTS} elements`
    );
  }
  if (cells > MAX_PADDING_CELLS) {
    return new ServerRefusal(
      "cells",
      `table padding: tables in this write would add ${cells} cells (limit ${MAX_PADDING_CELLS})`
    );
  }
  return undefined;
}
