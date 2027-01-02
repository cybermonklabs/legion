import { MARKDOWN_DOCUMENT_MAX_BYTES } from "@legion/contracts";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { type Processor, unified } from "unified";
import { ancestorsOf, endOf, firstIn, type Lines, type Seat, startOf } from "./block-seats.js";
import { linesOfWords, opensAFootnoteWithASpace, ServerRefusal } from "./server-refusals.js";
import type { MdastNode } from "./typed-block-drawing.js";
import { utf8Length } from "./utf8-offsets.js";

export interface Definition extends MdastNode {
  identifier?: string;
  url?: string;
  title?: string | null;
}

interface ListItem extends MdastNode {
  spread?: boolean | null;
}

interface Reference extends MdastNode {
  identifier?: string;
  alt?: string | null;
  url?: string;
  title?: string | null;
}

const MAX_LINES_OF_DEFINITIONS = 1024;

const OPENS_A_TITLE = /^["'(]/;

const A_TITLE = /^(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\((?:[^()\\]|\\.)*\))/s;

const DEFINES_A_LINK = /^[\t\n ]*\[(?:[^[\]\\]|\\.)+\]:\s*\S/;

const ALL_BUT_ADDRESSES = [
  "attention",
  "autolink",
  "blockQuote",
  "characterEscape",
  "characterReference",
  "codeFenced",
  "codeIndented",
  "codeText",
  "definition",
  "gfmFootnoteCall",
  "gfmFootnoteDefinition",
  "gfmPotentialFootnoteCall",
  "hardBreakEscape",
  "headingAtx",
  "htmlFlow",
  "htmlText",
  "labelEnd",
  "labelStartImage",
  "labelStartLink",
  "list",
  "setextUnderline",
  "strikethrough",
  "table",
  "tasklistCheck",
  "thematicBreak",
];

function remarkAddressesAlone(this: Processor): void {
  const data = this.data();
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push({ disable: { null: ALL_BUT_ADDRESSES } });
}

const ADDRESSES = unified().use(remarkParse).use(remarkGfm).use(remarkAddressesAlone);

function withoutPositions(node: MdastNode): MdastNode {
  const { position: _, children, ...own } = node;
  return children === undefined ? own : { ...own, children: children.map(withoutPositions) };
}

function asText(seat: Seat, lines: Lines): MdastNode {
  const { node } = seat;
  const ancestors = ancestorsOf(seat);
  const from = lines.lineOf(startOf(node));
  const to = lines.lineOf(endOf(node));
  const written: string[] = [];
  for (let line = from; line <= to; line++) {
    const offset = line === from ? startOf(node) : lines.wordsOf(line, ancestors).offset;
    written.push(lines.restOfLine(offset).trim());
  }
  const [paragraph] = ADDRESSES.parse(written.join("\n")).children as MdastNode[];
  const children = (paragraph.children ?? []).map(withoutPositions);
  return { type: "paragraph", children, position: node.position };
}

function holdsText({ type, value = "", children = [] }: MdastNode): boolean {
  if (type === "text" || type === "inlineCode") return value.trim() !== "";
  return children.some(holdsText);
}

function isAnImage({ type }: MdastNode): boolean {
  return type === "image" || type === "imageReference";
}

function keepsItsAddress(reference: Reference): boolean {
  const { children = [] } = reference;
  if (isAnImage(reference) || (children.length === 1 && isAnImage(children[0]))) return true;
  return holdsText(reference);
}

export function referencesIn(node: MdastNode, found: Reference[] = []): Reference[] {
  if (node.type === "linkReference" || node.type === "imageReference") found.push(node);
  for (const child of node.children ?? []) referencesIn(child, found);
  return found;
}

function spelledInline(reference: Reference, { url, title = null }: Definition): void {
  reference.type = reference.type === "imageReference" ? "image" : "link";
  reference.url = url;
  reference.title = title;
}

function refuseLongRuns(seats: readonly Seat[], lines: Lines): void {
  let from = 0;
  let to = 0;
  for (const { node, siblings, index } of seats) {
    const next = siblings[index + 1];
    const runsOn = lines.lineOf(startOf(node)) === to + 1;
    if (!runsOn) from = lines.lineOf(startOf(node));
    const ends = next?.type === "paragraph" && lines.followsRightAfter(next, node) ? next : node;
    to = lines.lineOf(endOf(node));
    if (lines.lineOf(endOf(ends)) - from < MAX_LINES_OF_DEFINITIONS) continue;
    throw new ServerRefusal(
      "schema",
      `line ${lines.numberOf(lines.startOf(from))} opens a paragraph of more than ${MAX_LINES_OF_DEFINITIONS} lines holding link reference definitions; put a blank line between definitions and the prose after them, or write the links inline`
    );
  }
}

function misplacedLine(seat: Seat, lines: Lines): number | undefined {
  const { node, siblings, index, above } = seat;
  const next = siblings[index + 1];
  const runsOn = next?.type === "paragraph" && lines.followsRightAfter(next, node);
  const own = [...linesOfWords(seat, lines)];
  const written = [
    ...own,
    ...(runsOn ? linesOfWords({ node: next, siblings, index: index + 1, above }, lines) : []),
  ];
  const at = written.findIndex((line, place) => place > 0 && OPENS_A_TITLE.test(line.written));
  const holdsTheTitle = (node as Definition).title != null;
  if (at < 0 || (!holdsTheTitle && at !== own.length)) return undefined;
  const wordsFrom = (line: number) =>
    written
      .slice(line)
      .map((each) => each.written)
      .join("\n");
  const title = A_TITLE.exec(wordsFrom(at))?.[0];
  const behind = title === undefined ? wordsFrom(at + 1) : wordsFrom(at).slice(title.length);
  if (title !== undefined && /^[\t ]*(?:\n|$)/.test(behind)) return undefined;
  if (title !== undefined && at > 1) return written[at - 1].offset;
  return DEFINES_A_LINK.test(behind) ? written[at].offset : undefined;
}

function refuseMisplacedLines(seats: readonly Seat[], lines: Lines): void {
  for (const seat of seats) {
    const misplaced = misplacedLine(seat, lines);
    if (misplaced === undefined) continue;
    throw new ServerRefusal(
      "schema",
      `line ${lines.numberOf(misplaced)} stands among link reference definitions in one paragraph, and would be lost or moved; put a blank line around the definitions, or write the links inline`
    );
  }
}

export function definitionsIn(blocks: readonly MdastNode[]): Seat[] {
  const seats: Seat[] = [];
  firstIn(blocks, (seat) => {
    if (seat.node.type === "definition") seats.push(seat);
    return undefined;
  });
  return seats;
}

function settleSpread(item: ListItem): void {
  const { children = [], spread } = item;
  item.spread =
    (spread === true && children.length > 1) ||
    children.some(({ type }, index) => {
      return type === "paragraph" && children[index + 1]?.type === "paragraph";
    });
}

export function spellDefinitionsInline(tree: MdastNode, lines: Lines): void {
  const seats = definitionsIn(tree.children ?? []).filter(({ node }) => {
    return !opensAFootnoteWithASpace(lines.restOfLine(startOf(node)));
  });
  if (seats.length === 0) return;
  refuseLongRuns(seats, lines);
  refuseMisplacedLines(seats, lines);
  const definitions = new Map<string, Definition>();
  for (const { node } of seats) {
    const definition: Definition = node;
    const { identifier = "" } = definition;
    if (!definitions.has(identifier)) definitions.set(identifier, definition);
  }
  const references = referencesIn(tree).filter(({ identifier = "" }) =>
    definitions.has(identifier)
  );
  const defined = ({ identifier = "" }: Reference) => definitions.get(identifier) as Definition;
  const used = new Set(references.filter(keepsItsAddress).map(defined));
  let bytes = 0;
  for (const reference of references) {
    const { url = "", title } = defined(reference);
    bytes += utf8Length(url) + utf8Length(title ?? "");
    if (bytes > MARKDOWN_DOCUMENT_MAX_BYTES) {
      throw new ServerRefusal(
        "elements",
        `spelling this write's reference-style links inline adds more than ${MARKDOWN_DOCUMENT_MAX_BYTES} bytes, passing that at line ${lines.numberOf(startOf(reference))}; shorten the destinations or titles, or split the document`
      );
    }
  }
  for (const reference of references) {
    const definition = defined(reference);
    if (used.has(definition) || (reference.children ?? []).length > 0) continue;
    throw new ServerRefusal(
      "schema",
      `line ${lines.numberOf(startOf(reference))} links no text to ${JSON.stringify(definition.url)}, and a link without text is stored as nothing, so its address would be lost; write the text between its first brackets`
    );
  }
  for (const reference of references) spelledInline(reference, defined(reference));
  for (const seat of seats.reverse()) {
    const siblings = seat.siblings as MdastNode[];
    if (used.has(seat.node)) siblings.splice(seat.index, 1);
    else siblings[seat.index] = asText(seat, lines);
    if (seat.above?.node.type === "listItem") settleSpread(seat.above.node);
  }
}
