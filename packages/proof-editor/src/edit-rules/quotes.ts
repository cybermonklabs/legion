import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockIdOf } from "../editor/schema/block-ids.js";
import {
  FlatText,
  flatTextOf,
  type Keeps,
  matchesAcross,
  matchesInside,
  type QuoteMatch,
  type Range,
  type Reading,
  readAsMarkdown,
  readAsWritten,
  readSpacedAlike,
  type Spelling,
  spacedAlike,
  textblocksIn,
  trimmed,
} from "./matches.js";
import type { AgentChange, Change } from "./messages.js";
import { quoted } from "./quoted.js";
import { EditRefused, invalidOp, Lacking, type Run } from "./run.js";

export const HEADING_MARKER = /^#{1,6} +/;
const ITEM_MARKER = /^[ \t]*(?:([0-9]{1,9}[.)])|[-*+])[ \t]+/;
export const TASK_BOX = /^\[([ xX])\][ \t]+/;
const ESCAPED_SIGN = /\\[\n\r!-/:-@[-`{-~]/;
const NUMERIC_REFERENCE = /&#(?:[0-9]{1,7}|[xX][0-9a-fA-F]{1,6});/;
const NAMED_REFERENCE = /&[A-Za-z][A-Za-z0-9]{0,31};/g;
export const CELLS: ReadonlySet<string> = new Set(["table_cell", "table_header"]);
const ROWS: ReadonlySet<string> = new Set(["table_row", "table_header_row"]);
const NEAREST = 3;
const NEAREST_LENGTH = 80;
const CONTEXT = 40;

export interface FoundQuote extends Range {
  readonly block: ProseMirrorNode;
  readonly start: number;
  readonly spelled: Spelling;
  readonly byMarker: boolean;
}

interface Asked {
  readonly field: string;
  readonly quote: string;
  readonly occurrence?: number;
}

interface ListItemQuote {
  readonly marker: string;
  readonly list: "ordered_list" | "bullet_list";
  readonly checked?: boolean;
  readonly text: string;
}

interface Matches {
  readonly found: readonly QuoteMatch[];
  readonly across: boolean;
}

export function textOf(nodes: readonly ProseMirrorNode[]): string {
  const content = Fragment.fromArray([...nodes]);
  const text = content.textBetween(0, content.size, undefined, ({ type }) =>
    type.name === "hardbreak" ? "\n" : ""
  );
  return text.replaceAll("\0", "\uFFFD");
}

function listItemQuote(quote: string): ListItemQuote | undefined {
  const marker = ITEM_MARKER.exec(quote);
  if (marker === null) return undefined;
  const written = quote.slice(marker[0].length);
  const box = TASK_BOX.exec(written);
  const text = written.slice(box?.[0].length ?? 0);
  if (text === "") return undefined;
  return {
    marker: quote.slice(0, quote.length - text.length),
    list: marker[1] === undefined ? "bullet_list" : "ordered_list",
    ...(box !== null && { checked: box[1] !== " " }),
    text,
  };
}

export function markerOf(quote: string): string {
  return listItemQuote(quote)?.marker ?? "";
}

function resolvesAReference(run: Run, written: string): boolean {
  if (NUMERIC_REFERENCE.test(written)) return true;
  const named = [...new Set(written.match(NAMED_REFERENCE))];
  const pieces = named.map((markdown) => ({ markdown, place: "opening", source: "sent" }) as const);
  return run.text.readPieces(pieces).some(({ blocks }, index) => textOf(blocks) !== named[index]);
}

function rendered(run: Run, written: string): FlatText | undefined {
  const [reading] = run.text.readPieces([{ markdown: written, place: "opening", source: "sent" }]);
  if (reading.kind !== "answered" && reading.refused !== undefined) return undefined;
  const text = new FlatText(run.schema.topNodeType.create(null, reading.blocks));
  if (text.text === written) return undefined;
  const isMarkdown =
    text.holdsMarkup() || ESCAPED_SIGN.test(written) || resolvesAReference(run, written);
  return isMarkdown ? text : undefined;
}

function* literally(quote: string): Generator<Reading> {
  if (quote !== "") yield readAsWritten(quote);
  if (spacedAlike(quote) !== "") yield readSpacedAlike(quote);
}

function* inEachForm(run: Run, quote: string): Generator<Reading> {
  yield* literally(quote);
  const markdown = rendered(run, quote);
  if (markdown !== undefined && markdown.spaced !== "") yield readAsMarkdown(quote, markdown);
}

function wasSearched(run: Run, words: string): boolean {
  return run.request.words.some((searched) => {
    const own = spacedAlike(searched);
    return own !== "" && words.includes(own);
  });
}

function requireWords(run: Run, readings: readonly Reading[]): void {
  if (run.whole) return;
  const lacking = new Set(
    readings.map(({ words }) => words).filter((words) => !wasSearched(run, words))
  );
  if (lacking.has("")) throw new Lacking({ is: "document" });
  const words = [...lacking].filter(
    (own) => ![...lacking].some((other) => other !== own && own.includes(other))
  );
  if (words.length > 0) throw new Lacking({ is: "blocks with words", words });
}

function cascade(run: Run, readings: Iterable<Reading>, keeps?: Keeps): Matches {
  const tried: Reading[] = [];
  for (const reading of readings) {
    const found = matchesInside(run.doc, reading, keeps);
    if (found.length > 0) return { found, across: false };
    tried.push(reading);
  }
  for (const reading of keeps === undefined ? tried : []) {
    const found = matchesAcross(run.doc, reading);
    if (found.length === 0) continue;
    if (!run.whole) throw new Lacking({ is: "document" });
    return { found, across: true };
  }
  return { found: [], across: false };
}

const isWholeHeading: Keeps = ({ node }, { from, to }, { text }) =>
  node.type.name === "heading" && spacedAlike(text.slice(0, from) + text.slice(to)) === "";

function matchesOf(run: Run, quote: string): Matches {
  const title = quote.replace(HEADING_MARKER, "");
  if (title === quote || title === "") return cascade(run, inEachForm(run, quote));
  if (spacedAlike(title) === "") return { found: [], across: false };
  return cascade(run, inEachForm(run, title), isWholeHeading);
}

function itemsNamed(run: Run, item: ListItemQuote): Matches {
  return cascade(run, inEachForm(run, item.text), ({ node, pos }, match, text) => {
    const $pos = run.doc.resolve(pos);
    const { parent } = $pos;
    return (
      node.type.name === "paragraph" &&
      parent.type.name === "list_item" &&
      $pos.index() === 0 &&
      $pos.node(-1).type.name === item.list &&
      (item.checked === undefined || parent.attrs.checked === item.checked) &&
      text.positionOf(match.from) === 0
    );
  });
}

function readingsOf(run: Run, quote: string): readonly Reading[] {
  const title = quote.replace(HEADING_MARKER, "");
  if (title !== quote && title !== "") {
    return spacedAlike(title) === "" ? [] : [...inEachForm(run, title)];
  }
  const item = listItemQuote(quote);
  return [...inEachForm(run, quote), ...(item === undefined ? [] : inEachForm(run, item.text))];
}

function commonStart(one: string, other: string): number {
  const others = other[Symbol.iterator]();
  let length = 0;
  for (const character of one) {
    if (others.next().value !== character) break;
    length++;
  }
  return length;
}

export function nearestOf(
  words: string,
  texts: readonly string[],
  length: number
): readonly string[] {
  return texts
    .map((text) => ({ text, start: commonStart(words, text) }))
    .sort((one, other) => other.start - one.start)
    .slice(0, NEAREST)
    .map(({ text }) => [...text].slice(0, length).join(""));
}

function nearestBlocks(run: Run, quote: string): readonly string[] {
  const title = quote.replace(HEADING_MARKER, "");
  const words =
    title === quote ? (listItemQuote(quote)?.text ?? rendered(run, quote)?.text ?? quote) : title;
  const texts = textblocksIn(run.doc).map(({ node }) => textOf([node]));
  return nearestOf(words, texts, NEAREST_LENGTH);
}

function opensAMarkItNeverCloses(quote: string): string | undefined {
  const plain = quote.replace(/\\./gs, " ");
  return ["**", "`"].find((delimiter) => plain.split(delimiter).length % 2 === 0);
}

function cellQuotes(quote: string): readonly string[] {
  const parts = [""];
  for (const [, slashes, pipe, other] of quote.matchAll(/(\\*)(\|)|(\\+|[^\\|]+)/g)) {
    if (pipe === undefined) parts[parts.length - 1] += other;
    else if (slashes.length % 2 === 1) parts[parts.length - 1] += `${slashes.slice(1)}|`;
    else {
      parts[parts.length - 1] += slashes;
      parts.push("");
    }
  }
  if (parts.length === 1) return [];
  const quotes = parts.map(trimmed);
  if (quotes[0] === "") quotes.shift();
  if (quotes.at(-1) === "") quotes.pop();
  return quotes;
}

function textInACell(run: Run, markdown: string): string {
  const cell = markdown.replaceAll("|", "\\|").replace(/\r\n?|\n/g, " ");
  const [reading] = run.text.readPieces([
    { markdown: `| ${cell} |\n| - |`, place: "opening", source: "sent" },
  ]);
  const [table] = reading.blocks;
  return table?.type.name === "table" ? textOf([table]) : markdown;
}

function cellsQuoted(run: Run, quote: string): readonly string[] {
  const parts = cellQuotes(quote);
  if (parts.length < 2) return [];
  const wanted = parts.map((part) =>
    [part, textInACell(run, part)].map(spacedAlike).filter((words) => words !== "")
  );
  let cells: readonly string[] = [];
  run.doc.descendants((node) => {
    if (cells.length > 0 || node.isTextblock) return false;
    if (!ROWS.has(node.type.name)) return true;
    const texts = node.children.map((cell) => textOf([cell]));
    const start = texts.findIndex(
      (_, at) =>
        at + parts.length <= texts.length &&
        parts.every((part, index) => {
          const text = spacedAlike(texts[at + index]);
          return part === "" ? text === "" : wanted[index].some((words) => text.includes(words));
        })
    );
    if (start !== -1) cells = texts.slice(start, start + parts.length);
    return false;
  });
  return cells;
}

function notFound(run: Run, { field, quote }: Asked, matches: number): Error {
  if (!run.whole) return new Lacking({ is: "document" });
  const nearest = nearestBlocks(run, quote);
  const delimiter = opensAMarkItNeverCloses(quote);
  if (delimiter !== undefined) {
    return invalidOp(
      field,
      `inline marks in ${field} must be balanced: ${quoted(delimiter)} opens a span the quote never closes, so it cannot match the text as rendered; quote the whole marked span or none of it; nearest blocks: ${nearest.map(quoted).join(" | ")}`
    );
  }
  const cells = matches === 0 ? cellsQuoted(run, quote) : [];
  return new EditRefused(
    cells.length > 0
      ? { kind: "quote not found", quote, nearest: [], matches, cells, field }
      : { kind: "quote not found", quote, nearest, matches, cells, field: "" }
  );
}

function ambiguous(run: Run, { quote }: Asked, found: readonly QuoteMatch[]): Error {
  const flat = flatTextOf(run.doc);
  const { text } = flat;
  const contexts = found.map(({ from, to, length }) => {
    const unit = flat.unitAt(from);
    const start = Math.max(0, unit - CONTEXT);
    const end = Math.min(text.length, unit + length + CONTEXT);
    const given = run.givenThrough(
      unit < CONTEXT ? -1 : flat.positionOf(start),
      unit + length + CONTEXT > text.length
        ? run.doc.content.size + 1
        : flat.positionOf(end - 1) + 1
    );
    if (!given) throw new Lacking({ is: "document" });
    const splits = (at: number) => /[\uDC00-\uDFFF]/.test(text.charAt(at));
    const context = text.slice(splits(start) ? start - 1 : start, splits(end) ? end + 1 : end);
    return { ...run.spanOf(from, to), context };
  });
  return new EditRefused({
    kind: "anchor ambiguous",
    names: "quote",
    target: quote,
    candidates: contexts,
  });
}

function cellAt(doc: ProseMirrorNode, position: number): ProseMirrorNode | undefined {
  const $position = doc.resolve(position);
  if (!$position.parent.isTextblock || $position.depth < 2) return undefined;
  return CELLS.has($position.node(-1).type.name) ? $position.parent : undefined;
}

function spansBlocks({ doc }: Run, { field, quote }: Asked, { from, to }: Range): Error {
  const first = cellAt(doc, from);
  const last = cellAt(doc, to);
  const cells =
    first === undefined || last === undefined || first === last
      ? []
      : [textOf([first]), textOf([last])];
  return new EditRefused({ kind: "quote spans blocks", quote, cells, field });
}

function chosen(run: Run, { found, across }: Matches, asked: Asked): QuoteMatch | undefined {
  const { occurrence } = asked;
  if (found.length === 0) return undefined;
  if (across) throw spansBlocks(run, asked, found[0]);
  if (occurrence !== undefined) {
    if (found[occurrence] === undefined) throw notFound(run, asked, found.length);
    return found[occurrence];
  }
  if (found.length > 1) throw ambiguous(run, asked, found);
  return found[0];
}

function placedIn(run: Run, match: QuoteMatch, byMarker: boolean): FoundQuote {
  const $from = run.doc.resolve(match.from);
  const { from, to, spelled } = match;
  return { from, to, spelled, block: $from.parent, start: $from.start(), byMarker };
}

export function findQuote(run: Run, field: string, quote: string, occurrence?: number): FoundQuote {
  const asked = { field, quote, ...(occurrence !== undefined && { occurrence }) };
  requireWords(run, readingsOf(run, quote));
  const item = listItemQuote(quote);
  if (item !== undefined) {
    const written = chosen(run, cascade(run, literally(quote)), asked);
    if (written !== undefined) return placedIn(run, written, false);
    const selected = chosen(run, itemsNamed(run, item), asked);
    if (selected !== undefined) return placedIn(run, selected, true);
  }
  const match = chosen(run, matchesOf(run, quote), asked);
  if (match === undefined) throw notFound(run, asked, 0);
  return placedIn(run, match, false);
}

export function occurrenceOf(
  run: Run,
  quote: string,
  { from, to }: Range,
  byMarker: boolean
): { readonly occurrence: number; readonly matches: number } | undefined {
  requireWords(run, readingsOf(run, quote));
  const item = byMarker ? listItemQuote(quote) : undefined;
  if (byMarker && item === undefined) return undefined;
  const { found } = item === undefined ? matchesOf(run, quote) : itemsNamed(run, item);
  const occurrence = found.findIndex((match) => match.from === from && match.to === to);
  return occurrence === -1 ? undefined : { occurrence, matches: found.length };
}

export function blockIdAround({ doc }: Run, { from, to }: Range): string | undefined {
  const $from = doc.resolve(from);
  for (let depth = $from.depth; depth > 0; depth--) {
    const id = to <= $from.after(depth) ? blockIdOf($from.node(depth)) : null;
    if (id !== null) return id;
  }
  return undefined;
}

function blockHoldingText(run: Run, quote: string | undefined): string | undefined {
  if (!quote) return undefined;
  requireWords(run, readingsOf(run, quote));
  const held = new Set(matchesOf(run, quote).found.map((match) => blockIdAround(run, match)));
  return held.size === 1 ? [...held][0] : undefined;
}

export function blockNotFound(
  run: Run,
  { op, find }: AgentChange,
  field: string,
  block: string
): EditRefused {
  const current = blockHoldingText(run, find);
  const named = current === undefined ? { quote: "", current: "" } : { quote: find ?? "", current };
  return new EditRefused({ kind: "block not found", block, op, field, ...named });
}

export function findBlocks(run: Run, changes: readonly Change[]): readonly (string | null)[] {
  return changes.map((change) =>
    "find" in change ? (blockHoldingText(run, change.find) ?? null) : null
  );
}
