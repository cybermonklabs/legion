/**
 * A markdown text as Dispatch reads it in top-level blocks, and the doc-edit ops applied to those
 * blocks (docs/edits.go applyOperation): what the replay stand-in's answered writes hold of a
 * document (replay-writes.ts), the one fence rule every reader of this directory uses
 * (`fenceOpener`, `closesFence`), the typed blocks a text holds at any depth (`typedBlocks`), and
 * the refusals of a write's text Dispatch makes on its block schema (`textRefusal`). Each reader
 * here reads a typed block's opening line with @legion/envoy-client's typedOpenerAt, that
 * package's one copy of Dispatch's reader of the line (`typedOpenerOn`), ends a typed block where
 * Dispatch ends it (`closesContainer`), and ends a list where goldmark does (`listEnd`).
 */
import { randomUUID } from "node:crypto";
import { typedBlockIdAttribute } from "@legion/contracts";
import { type TypedOpener, typedOpenerAt } from "@legion/envoy-client/typed-block-opener";
import type { SchemaRefusal } from "./scored-runs-contracts";

type Json = Record<string, unknown>;

/** The fence that opens a fenced code block, as CommonMark reads one: at most 3 spaces of
 *  indentation, then 3 or more backticks or tildes. A line indented 4 spaces or more is indented
 *  code, and opens no fence. */
const OPENING_FENCE = /^ {0,3}(`{3,}|~{3,})/;

/** The run of backticks or tildes that opens a fenced code block on `line` (OPENING_FENCE), or
 *  undefined for a line that opens none. */
export function fenceOpener(line: string): string | undefined {
  return OPENING_FENCE.exec(line)?.[1];
}

/** Whether `line` closes the fenced code block that `opener` opened, as CommonMark reads a closing
 *  fence: at most 3 spaces of indentation, at least as many of the opener's character, and
 *  nothing after them but white space. */
export function closesFence(line: string, opener: string): boolean {
  const fence = OPENING_FENCE.exec(line);
  const run = fence?.[1];
  return (
    fence !== null &&
    run !== undefined &&
    run[0] === opener[0] &&
    run.length >= opener.length &&
    line.slice(fence[0].length).trim() === ""
  );
}

/** A `:::` container's opening line, as the frame of the blocks inside it reads it: at most 3
 *  spaces of indentation, 3 colons or more, and a letter. */
const CONTAINER = /^ {0,3}(:{3,})[A-Za-z]/;

/** Whether `line` closes a typed block whose opening line has `colons` colons, as Dispatch reads
 *  it (pmdoc/directive.go typedDirectiveParser.Continue, fenceColons): at most 3 spaces of
 *  indentation, then colons alone, at least as many, and spaces or tabs. Such a line closes the
 *  block whatever block inside it would otherwise take the line, a fenced code block or a typed
 *  block nested inside, so the first such line closes it. */
function closesContainer(line: string, colons: number): boolean {
  const run = /^ {0,3}(:{3,})[ \t]*$/.exec(line)?.[1];
  return run !== undefined && run.length >= colons;
}

/** The typed block `line` opens, as Dispatch reads the line (pmdoc/directive.go
 *  typedDirectiveParser.Open, ParseTypedDirectiveOpen): at most 3 spaces of indentation, then a
 *  line typedOpenerAt reads; undefined for every other line. */
function typedOpenerOn(line: string): TypedOpener | undefined {
  return typedOpenerAt(line.replace(/^ {0,3}/, ""), 0);
}

/** The columns the spaces and tabs at index `from` of `line` span, a tab running to the next
 *  multiple of 4 columns (goldmark's util.IndentWidth). Each character before `from` takes one
 *  column. */
function indentWidth(line: string, from = 0): number {
  let column = from;
  for (let at = from; at < line.length; at++) {
    if (line[at] === " ") column++;
    else if (line[at] === "\t") column += 4 - (column % 4);
    else break;
  }
  return column - from;
}

/** A list item's marker as goldmark reads it (parser/list.go parseListItem): at most 3 spaces, a
 *  bullet, or 1 to 9 digits and `.` or `)`, then a space, a tab or the line's end. */
const LIST_MARKER = /^ {0,3}(?:([-*+])|(\d{1,9})([.)]))(?=[ \t]|$)/;
/** A thematic break, which goldmark reads before a list item. */
const THEMATIC_BREAK = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
/** An ATX heading, which is one line. */
const ATX_HEADING = /^ {0,3}#{1,6}(?:[ \t]|$)/;
/** A line of a block quote. */
const QUOTE = /^ {0,3}>/;

/** A list item as goldmark reads its line (parser/list.go parseListItem, calcListOffset): the
 *  column its text starts at (past the marker and 1 to 4 columns of white space, or 1 column past
 *  the marker where more stand there or no text follows), whether no text follows the marker, its
 *  marker (the bullet, or the `.` or `)` after an ordered item's number), which a list continues
 *  with alone (ast.List.CanContinue), and the number an ordered item starts at. */
type ListItem = {
  readonly text: number;
  readonly empty: boolean;
  readonly marker: string;
  readonly start?: number;
};

/** The list item `line` opens, as goldmark reads it (ListItem), or undefined. */
function listItem(line: string): ListItem | undefined {
  if (THEMATIC_BREAK.test(line)) return undefined;
  const found = LIST_MARKER.exec(line);
  if (found === null) return undefined;
  const end = found[0].length;
  const empty = line.slice(end).trim() === "";
  const gap = indentWidth(line, end);
  const text = end + (empty || gap > 4 ? 1 : gap);
  const bullet = found[1];
  return bullet === undefined
    ? { text, empty, marker: found[3] ?? "", start: Number(found[2]) }
    : { text, empty, marker: bullet };
}

/** Whether `item` opens a list on a line that would otherwise continue a paragraph: it holds text
 *  and, ordered, starts at 1 (goldmark's listParser.Open, pmdoc's emptyItemGuard). */
function interruptsParagraph(item: ListItem): boolean {
  return !item.empty && (item.start ?? 1) === 1;
}

/**
 * The index past the last line of a block of text that starts at line `start` (a paragraph, a
 * heading, a block quote, a table), or of a list that starts there: the next blank line, or the
 * line before it on which Dispatch opens a block at the top level. A typed block or a fenced code
 * block can interrupt a paragraph (pmdoc/directive.go typedDirectiveParser.CanInterruptParagraph,
 * and goldmark's fenced code parser, which pmdoc/parse.go blockParsers reads with), as a list item
 * that interruptsParagraph does, and a heading is one line, so a line that opens one opens it at
 * the top level wherever no open block takes the line. A list (listEnd) is a block of its own.
 */
function textEnd(lines: readonly string[], start: number): number {
  const first = lines[start] ?? "";
  const item = listItem(first);
  if (item !== undefined) return listEnd(lines, start, item);
  // Whether a paragraph is open, which a line of text continues.
  let paragraph = !ATX_HEADING.test(first) && !THEMATIC_BREAK.test(first) && indentWidth(first) < 4;
  for (let at = start + 1; at < lines.length; at++) {
    const line = lines[at] ?? "";
    if (line.trim() === "") return at;
    const marker = listItem(line);
    if (marker !== undefined && (!paragraph || interruptsParagraph(marker))) return at;
    if (typedOpenerOn(line) !== undefined || fenceOpener(line) !== undefined) return at;
    if (ATX_HEADING.test(line) || THEMATIC_BREAK.test(line) || QUOTE.test(line)) {
      paragraph = QUOTE.test(line);
    } else if (!paragraph) {
      paragraph = indentWidth(line) < 4;
    }
  }
  return lines.length;
}

/**
 * The index past the last line of the list whose first item `first` opens at line `start`, as
 * goldmark ends it (parser/list.go listParser.Continue and list_item.go listItemParser.Continue,
 * which pmdoc/parse.go blockParsers reads with). The list takes each line indented as far as its
 * last item's text, and a fenced code block that opens there takes its lines to its closing
 * fence; an item of its marker (ast.List.CanContinue) opens its next item; and a blank line ends
 * none of it, so a list whose items stand apart, a loose list, is one block. A line of text below
 * that column continues the paragraph open in the last item, where one is open and no blank line
 * stands before it. Any other line ends the list: after blank lines, the list ends at the first
 * of them, and so it does where its last item holds nothing (goldmark's
 * emptyListItemWithBlankLines) for every line but its next item.
 */
function listEnd(lines: readonly string[], start: number, first: ListItem): number {
  let item = first;
  // Whether the last item holds anything yet; a fenced code block open in it; whether a paragraph
  // is open in it, which a line of text continues; and the first of the blank lines just read.
  let held = !item.empty;
  let fence: string | undefined;
  let paragraph = held;
  let blank: number | undefined;
  for (let at = start + 1; at < lines.length; at++) {
    const line = lines[at] ?? "";
    if (line.trim() === "") {
      blank ??= at;
      if (fence === undefined) paragraph = false;
      continue;
    }
    const indent = indentWidth(line);
    if ((blank === undefined || held) && indent >= item.text) {
      const inner = indent - item.text < 4 ? line.replace(/^[ \t]+/, "") : undefined;
      if (fence !== undefined) {
        if (inner !== undefined && closesFence(inner, fence)) fence = undefined;
        paragraph = false;
      } else {
        fence = inner === undefined ? undefined : fenceOpener(inner);
        paragraph = fence === undefined;
      }
      held = true;
      blank = undefined;
      continue;
    }
    fence = undefined;
    const marker = listItem(line);
    if (marker !== undefined && marker.marker === item.marker) {
      item = marker;
      held = !marker.empty;
      paragraph = held;
      blank = undefined;
      continue;
    }
    if (blank !== undefined) return blank;
    // A line on which no block opens continues the paragraph open in the last item (goldmark's
    // lazy continuation); a list item opens on it only where it interruptsParagraph.
    const opens =
      marker === undefined
        ? ATX_HEADING.test(line) ||
          QUOTE.test(line) ||
          THEMATIC_BREAK.test(line) ||
          typedOpenerOn(line) !== undefined ||
          fenceOpener(line) !== undefined
        : interruptsParagraph(marker);
    if (!paragraph || opens) return at;
  }
  return blank ?? lines.length;
}

/** The index past the last line of the top-level block that starts at line `start`: a fenced code
 *  block through its closing fence, a `:::` container through the first line that closes it
 *  (closesContainer), any other block through its text (textEnd). */
function blockEnd(lines: readonly string[], start: number): number {
  const line = lines[start] ?? "";
  const opener = fenceOpener(line);
  if (opener !== undefined) {
    for (let at = start + 1; at < lines.length; at++) {
      if (closesFence(lines[at] ?? "", opener)) return at + 1;
    }
    return lines.length;
  }
  const colons = CONTAINER.exec(line)?.[1]?.length;
  if (colons !== undefined) {
    for (let at = start + 1; at < lines.length; at++) {
      if (closesContainer(lines[at] ?? "", colons)) return at + 1;
    }
    return lines.length;
  }
  return textEnd(lines, start);
}

/** The index past the front matter `lines` open with, a `---` line through the next one, or 0 for
 *  a text that opens none. */
function frontMatterEnd(lines: readonly string[]): number {
  return lines[0] === "---" ? lines.indexOf("---", 1) + 1 : 0;
}

/** The top-level blocks of a text's `lines` past its front matter, each by the index of its first
 *  line and the index past its last (blockEnd). */
function topLevelBlocks(lines: readonly string[]): { start: number; end: number }[] {
  const blocks: { start: number; end: number }[] = [];
  let at = frontMatterEnd(lines);
  while (at < lines.length) {
    if ((lines[at] ?? "").trim() === "") {
      at++;
      continue;
    }
    const end = blockEnd(lines, at);
    blocks.push({ start: at, end });
    at = end;
  }
  return blocks;
}

/** A text's top-level blocks, each its markdown as written. */
export function splitBlocks(markdown: string): string[] {
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  const front = frontMatterEnd(lines);
  return [
    ...(front > 0 ? [lines.slice(0, front).join("\n")] : []),
    ...topLevelBlocks(lines).map(({ start, end }) => lines.slice(start, end).join("\n")),
  ];
}

/**
 * The opener of each typed block in `markdown`, in document order and at any depth, its line read
 * as Dispatch reads it (typedOpenerOn). The text is read line by line, since a typed block opens
 * on any line of its own, a paragraph's next line too (pmdoc/directive.go, typedDirectiveParser's
 * CanInterruptParagraph), as a fenced code block does, and a heading is one line: a line that opens
 * neither a `:::` container (CONTAINER) nor a fence is passed alone; a fenced code block is passed
 * whole (blockEnd), and holds none; a container runs through the first line that closes it
 * (closesContainer), and the lines between its opening line and that line are read by the same
 * rule. A container line Dispatch reads no typed block on holds none, and still frames the lines
 * inside it. The front matter holds none.
 */
export function typedBlocks(markdown: string): TypedOpener[] {
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  const found: TypedOpener[] = [];
  const read = (start: number, end: number): void => {
    let at = start;
    while (at < end) {
      const line = lines[at] ?? "";
      const colons = CONTAINER.exec(line)?.[1]?.length;
      if (colons === undefined && fenceOpener(line) === undefined) {
        at++;
        continue;
      }
      const next = Math.min(blockEnd(lines, at), end);
      if (colons !== undefined) {
        const opener = typedOpenerOn(line);
        if (opener !== undefined) found.push(opener);
        const closed = next - 1 > at && closesContainer(lines[next - 1] ?? "", colons);
        read(at + 1, closed ? next - 1 : next);
      }
      at = next;
    }
  };
  read(frontMatterEnd(lines), lines.length);
  return found;
}

/** pmdoc.ErrSchema's words, which begin each refusal its parse and its tree operations make. */
const OUTSIDE_SCHEMA = "outside Proof schema: ";

/** The words Dispatch puts before the reason it refuses a write's text for (docs/tree.go
 *  uploadedInput names pmdoc's ErrSchema refusal ErrInvalidMarkdown): an upload's and a filing's
 *  400 INVALID_MARKDOWN answer says them, and so does an edit's 400 INVALID_OP answer of an
 *  operation whose markdown the parse refuses (docs/edits.go invalidMarkdownOp). */
export const NOT_A_PROOF_DOCUMENT = `markdown is not a Proof document: ${OUTSIDE_SCHEMA}`;

/** pmdoc/directive.go malformedDirectiveReason. */
const MALFORMED_DIRECTIVE =
  "typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported";

/** A refusal of a write's text that the stand-in makes as Dispatch does (textRefusal): its kind,
 *  and pmdoc's words for it, which Dispatch's answer says after NOT_A_PROOF_DOCUMENT. */
export type TextRefusal = { readonly kind: SchemaRefusal; readonly reason: string };

/** pmdoc/block_ids.go RepeatedBlockID's words for a block id `id` a write would give two blocks. */
export function repeatedBlockId(id: string): string {
  return `block id ${JSON.stringify(id)} would name two blocks; give one of them another id, or omit {${typedBlockIdAttribute(id)}} to have one minted`;
}

/** A block quote's marker, and the space after it, which goldmark's blockquote parser takes. */
const QUOTE_MARKER = /^ {0,3}> ?/;

/** The text a block opens on in `line`, as pmdoc's parsers read the line past its containers'
 *  prefixes (typedDirectiveParser.Open, unsupportedDirectiveParser.Open): past each block quote's
 *  `>`, with `items` each list item's marker too, and at most 3 spaces; undefined where 4 or more
 *  columns stand before it, which indented code or a paragraph's line holds. */
function blockText(line: string, items = false): string | undefined {
  let rest = line;
  for (;;) {
    const quote = QUOTE_MARKER.exec(rest);
    if (quote !== null) {
      rest = rest.slice(quote[0].length);
      continue;
    }
    const item = items ? LIST_MARKER.exec(rest) : null;
    if (item === null) break;
    rest = rest.slice(item[0].length);
    rest = indentWidth(rest) <= 4 ? rest.replace(/^[ \t]+/, "") : rest.slice(1);
  }
  const text = rest.replace(/^ {0,3}/, "");
  return /^[ \t]/.test(text) ? undefined : text;
}

/**
 * The first refusal Dispatch's parse of a write's text makes, of the four the stand-in makes, or
 * undefined: `markdown` read as pmdoc.ParseForWrite reads it (pmdoc/parse.go parseForWriteHolding),
 * against `declared`, the typed blocks the case's block schema declares (block-schema.ts `names`),
 * and `held`, how many blocks of each id the document the text replaces holds (blockIdCounts; none
 * for a new document or a fragment an edit writes). Its block refusals come first, in document
 * order (pmdoc/refusals.go refuseBlocks), each a pmdoc.ErrSchema:
 * - `malformed-directive`: a line that opens with `:::` where a block can open (blockText), outside
 *   code, that is neither a typed block's opening line Dispatch reads (typedOpenerOn) nor `:::`
 *   alone, nor the line that closes the typed block around it (pmdoc/directive.go
 *   unsupportedDirectiveParser, unsupportedDirectiveReason, malformedDirectiveReason);
 * - `unclosed-typed-block`: a typed block at the top level that no line closes
 *   (pmdoc/refusals.go typedDirectiveRefusal);
 * - `undeclared-block-type`: a typed block of a type `declared` does not name (typedDirectiveRefusal,
 *   which names the types the schema declares, sorted, pmdoc/schema.go typedBlockNames).
 * Then `repeated-block-id`: the first id its typed blocks name, in document order, on more blocks
 * than one and than `held` (pmdoc/block_ids.go RepeatedBlockID). The text is read by this module's
 * rules: its top-level blocks (topLevelBlocks), the lines of a typed block read by the same rule
 * through the line that closes it (closesContainer), and a fenced code block's lines passed over. A
 * line holding its text 4 or more columns in is passed over, so such a line that continues a
 * paragraph, which Dispatch refuses too, is not refused, nor is a list item's own line that opens
 * with `:::` past its marker; every line refused here is one Dispatch refuses.
 */
export function textRefusal(
  markdown: string,
  declared: readonly string[],
  held: ReadonlyMap<string, number> = new Map()
): TextRefusal | undefined {
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  const malformed: TextRefusal = { kind: "malformed-directive", reason: MALFORMED_DIRECTIVE };
  const undeclared = (name: string): TextRefusal => ({
    kind: "undeclared-block-type",
    reason: `unknown typed block ${JSON.stringify(name)} (known types: ${declared.join(", ")})`,
  });
  let refusal: TextRefusal | undefined;
  // Reads lines `start` to `end`; the line at `start` stands at the top level where `top` says so.
  const read = (start: number, end: number, top: boolean): void => {
    let at = start;
    while (at < end && refusal === undefined) {
      const line = lines[at] ?? "";
      const colons = CONTAINER.exec(line)?.[1]?.length;
      if (colons !== undefined) {
        const opener = typedOpenerOn(line);
        const next = Math.min(blockEnd(lines, at), end);
        const closed = next - 1 > at && closesContainer(lines[next - 1] ?? "", colons);
        if (opener === undefined) refusal = malformed;
        else if (top && at === start && !closed)
          refusal = {
            kind: "unclosed-typed-block",
            reason: `typed block ${JSON.stringify(opener.name)} is unclosed at document level`,
          };
        else if (!declared.includes(opener.name)) refusal = undeclared(opener.name);
        else read(at + 1, closed ? next - 1 : next, false);
        at = next;
        continue;
      }
      const fence = fenceOpener(blockText(line, true) ?? "");
      if (fence !== undefined) {
        do at++;
        while (at < end && !closesFence(blockText(lines[at] ?? "", true) ?? "", fence));
        at++;
        continue;
      }
      const text = blockText(line);
      if (text?.startsWith(":::")) {
        const opener = typedOpenerAt(text, 0);
        if (opener !== undefined && !declared.includes(opener.name))
          refusal = undeclared(opener.name);
        else if (opener === undefined && text !== ":::") refusal = malformed;
      }
      at++;
    }
  };
  for (const { start, end } of topLevelBlocks(lines)) {
    read(start, end, true);
    if (refusal !== undefined) return refusal;
  }
  const ids = typedBlocks(markdown).flatMap(({ id }) =>
    id === undefined || id === "" ? [] : [id]
  );
  const written = new Map<string, number>();
  for (const id of ids) written.set(id, (written.get(id) ?? 0) + 1);
  const repeated = ids.find((id) => (written.get(id) ?? 0) > Math.max(1, held.get(id) ?? 0));
  return repeated === undefined
    ? undefined
    : { kind: "repeated-block-id", reason: repeatedBlockId(repeated) };
}

/** One top-level block of a document: its id and its markdown. */
export type HeldBlock = { readonly id: string; readonly markdown: string };

/** The id a typed block's opening line names (`#id`, or `id="…"` decoded), read as Dispatch reads
 *  the line (typedOpenerOn), if any. */
export function openerId(markdown: string): string | undefined {
  return typedOpenerOn(markdown.split("\n", 1)[0] ?? "")?.id;
}

/** How many of `blocks`, a document's top-level blocks, and of the typed blocks inside them name
 *  each block id, as pmdoc/block_ids.go blockIDCounts counts a tree's: each top-level block's id,
 *  and the id of each typed block a block's text holds below its own opening line (typedBlocks). */
export function blockIdCounts(blocks: readonly HeldBlock[]): Map<string, number> {
  const counts = new Map<string, number>();
  const count = (id: string) => counts.set(id, (counts.get(id) ?? 0) + 1);
  for (const block of blocks) {
    count(block.id);
    const openers = typedBlocks(block.markdown);
    for (const { id } of openerId(block.markdown) === undefined ? openers : openers.slice(1)) {
      if (id !== undefined && id !== "") count(id);
    }
  }
  return counts;
}

/** A block's type as Dispatch's block read names it: a typed block's name, its opening line read
 *  as Dispatch reads it (typedOpenerOn), else the kind of block its first line opens. */
export function blockType(markdown: string): string {
  const typed = typedOpenerOn(markdown.split("\n", 1)[0] ?? "")?.name;
  if (typed !== undefined) return typed;
  if (fenceOpener(markdown) !== undefined) return "code_block";
  if (/^ {0,3}#{1,6}(\s|$)/.test(markdown)) return "heading";
  if (/^ {0,3}\|/.test(markdown)) return "table";
  if (/^ {0,3}>/.test(markdown)) return "blockquote";
  if (/^ {0,3}\d+[.)]\s/.test(markdown)) return "ordered_list";
  if (/^ {0,3}[-*+]\s/.test(markdown)) return "bullet_list";
  return "paragraph";
}

/** Blocks of `markdown`, each named by its opener's id, else a new id. */
export function newBlocks(markdown: string): HeldBlock[] {
  return splitBlocks(markdown).map((block) => ({
    id: openerId(block) ?? randomUUID(),
    markdown: block,
  }));
}

/** The text `blocks` make, a blank line between two. */
export function joinBlocks(blocks: readonly HeldBlock[]): string {
  return blocks.length === 0 ? "" : `${blocks.map((block) => block.markdown).join("\n\n")}\n`;
}

/** Dispatch's refusal of an edit batch, which writes nothing: the status and the body it answers
 *  the edit with, and the kind of a refusal of the edit's text (TextRefusal) where it is one. */
export class EditRefused extends Error {
  readonly answer: {
    readonly status: number;
    readonly body: Json;
    readonly schemaRefusal?: SchemaRefusal;
  };
  constructor(
    status: number,
    code: string,
    error: string,
    extra: Json = {},
    schemaRefusal?: SchemaRefusal
  ) {
    super(`Dispatch refuses the edit: ${status}`);
    this.answer = {
      status,
      body: { code, error, ...extra },
      ...(schemaRefusal === undefined ? {} : { schemaRefusal }),
    };
  }
}

/** An op Dispatch applies and this engine does not: a table edit. */
export class EditNotApplied extends Error {}

/** A doc-edit op as the route takes it (EditOp, packages/contracts dispatch-api.generated.ts). */
type EditOp = {
  readonly op?: unknown;
  readonly find?: unknown;
  readonly with?: unknown;
  readonly markdown?: unknown;
  readonly block?: unknown;
  readonly after?: unknown;
  readonly before?: unknown;
  readonly occurrence?: unknown;
  readonly type?: unknown;
  readonly attributes?: unknown;
};

function stringOf(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function invalidOp(index: number, reason: string): EditRefused {
  return new EditRefused(400, "INVALID_OP", `operation ${index}: ${reason}`);
}

/** Where `quote` stands among `blocks` (pmdoc's QuoteFinder.Find, read on each block's markdown):
 *  the one match, the `occurrence`-th from 0, else Dispatch's refusal of a quote it cannot place. */
function locate(
  blocks: readonly HeldBlock[],
  quote: string,
  occurrence: number | undefined
): { readonly index: number; readonly at: number; readonly block: HeldBlock } {
  const matches: { index: number; at: number; block: HeldBlock }[] = [];
  blocks.forEach((block, index) => {
    for (
      let at = block.markdown.indexOf(quote);
      at !== -1;
      at = block.markdown.indexOf(quote, at + 1)
    ) {
      matches.push({ index, at, block });
    }
  });
  if (occurrence === undefined && matches.length > 1) {
    throw new EditRefused(
      409,
      "TARGET_AMBIGUOUS",
      `${JSON.stringify(quote)} matches ${matches.length} places; pass a zero-based occurrence, or quote more of the surrounding text`,
      {
        candidates: matches.map(({ at, block }) => ({
          from: at,
          to: at + quote.length,
          context: block.markdown.slice(Math.max(0, at - 20), at + quote.length + 20),
        })),
      }
    );
  }
  const match = matches[occurrence ?? 0];
  if (match === undefined) {
    throw new EditRefused(404, "TARGET_NOT_FOUND", "target not found; nearest blocks: none");
  }
  return match;
}

/** The position among `blocks` an insert's or a move's anchor names: before or after the block
 *  that `block:<id>` or a quote of its text names, or the document's `start` or `end`. */
function anchorAt(blocks: readonly HeldBlock[], op: EditOp, index: number): number {
  const after = stringOf(op.after);
  const before = stringOf(op.before);
  const anchor = after ?? before;
  if (!anchor || (after !== undefined && before !== undefined)) {
    throw invalidOp(index, "after or before is required, not both");
  }
  if (anchor === "start") return 0;
  if (anchor === "end") return blocks.length;
  const id = anchor.startsWith("block:") ? anchor.slice("block:".length) : undefined;
  const target =
    id === undefined
      ? locate(blocks, anchor, typeof op.occurrence === "number" ? op.occurrence : undefined).index
      : blocks.findIndex((block) => block.id === id);
  if (target === -1) throw new EditRefused(404, "TARGET_NOT_FOUND", `block ${id} not found`);
  return after === undefined ? target : target + 1;
}

/** The opener of a typed block of `type` with `attributes`, its id first, written as Dispatch's
 *  render writes it (pmdoc/schema.go renderTypedAttributes, TypedBlockIDAttribute). */
function typedOpener(type: string, id: string, attributes: Json): string {
  const written = Object.entries(attributes)
    .filter(([name]) => name !== "id")
    .map(
      ([name, value]) =>
        `${name}=${JSON.stringify(typeof value === "string" ? value : JSON.stringify(value))}`
    );
  return `:::${type}{${[typedBlockIdAttribute(id), ...written].join(" ")}}`;
}

/**
 * `ops` applied in order to `blocks` (docs/edits.go applyOperation, on the document's top-level
 * blocks): `replace` (find, with), `insert` (markdown before or after start, end, `block:<id>` or
 * a quote), `delete` (block or find), `move` (block before or after an anchor) and `retype` (block
 * to type with attributes). A refusal (`EditRefused`) refuses the batch, which writes nothing; a
 * table edit (`delete_row`, `delete_column`) is not applied (`EditNotApplied`). The text an op
 * writes is judged as Dispatch judges it under `declared`, the typed blocks the case's block schema
 * declares (block-schema.ts `names`), each refusal 400 INVALID_OP naming the op's field
 * (ErrInvalidOp) and the kind of refusal (TextRefusal): an insert's markdown and a replace's `with`
 * outside code are refused where Dispatch's parse refuses them (textRefusal; applyOperation's
 * parseFragmentInput and applyReplace's ParseFragmentHolding, named by invalidMarkdownOp), then
 * where a block id they name stands on two blocks of the document they leave and on more than it
 * stood on before (pmdoc.RepeatedBlockID after the insert's splice, and refuseWrittenBlocks after
 * the replace); a retype to a type `declared` does not name is refused before its block is looked
 * up (pmdoc/retype.go RetypeBlock, ErrUnknownBlockType, which applyOperation names the field
 * `type`).
 */
export function applyOps(
  start: readonly HeldBlock[],
  ops: readonly EditOp[],
  declared: readonly string[]
): { readonly blocks: HeldBlock[]; readonly unchanged: number[]; readonly written: string[] } {
  let blocks = [...start];
  const unchanged: number[] = [];
  const written: string[] = [];
  const refused = (index: number, field: string, kind: SchemaRefusal, reason: string) =>
    new EditRefused(
      400,
      "INVALID_OP",
      `operation ${index}: invalid document operation field ${JSON.stringify(field)}: ${reason}`,
      {},
      kind
    );
  // The refusal of `text`, which op `index` writes in `field`, by Dispatch's parse.
  const parsed = (index: number, field: string, text: string) => {
    const refusal = textRefusal(text, declared);
    if (refusal !== undefined)
      throw refused(index, field, refusal.kind, `${NOT_A_PROOF_DOCUMENT}${refusal.reason}`);
  };
  // The refusal of a block id `text` names on two of `next`, the blocks the op leaves, and on
  // more of them than of `blocks`.
  const repeated = (index: number, field: string, text: string, next: readonly HeldBlock[]) => {
    const named = typedBlocks(text).flatMap(({ id }) =>
      id === undefined || id === "" ? [] : [id]
    );
    if (named.length === 0) return;
    const live = blockIdCounts(blocks);
    const left = blockIdCounts(next);
    const id = named.find((each) => (left.get(each) ?? 0) > Math.max(1, live.get(each) ?? 0));
    if (id !== undefined) throw refused(index, field, "repeated-block-id", repeatedBlockId(id));
  };
  ops.forEach((op, index) => {
    const before = joinBlocks(blocks);
    const occurrence = typeof op.occurrence === "number" ? op.occurrence : undefined;
    switch (op.op) {
      case "replace": {
        const find = stringOf(op.find);
        if (!find) throw invalidOp(index, "replace takes find");
        const replacement = stringOf(op.with);
        if (replacement === undefined) throw invalidOp(index, "replace takes with");
        const { index: at, at: offset, block } = locate(blocks, find, occurrence);
        // A match in code is replaced by the text as code, which no parse reads (codeReplacement).
        const code = blockType(block.markdown) === "code_block";
        if (!code) parsed(index, "with", replacement);
        const changed = `${block.markdown.slice(0, offset)}${replacement}${block.markdown.slice(offset + find.length)}`;
        const [first, ...rest] = splitBlocks(changed);
        const replaced =
          first === undefined
            ? []
            : [
                { id: block.id, markdown: first },
                ...rest.map((markdown) => ({ id: openerId(markdown) ?? randomUUID(), markdown })),
              ];
        const next = [...blocks.slice(0, at), ...replaced, ...blocks.slice(at + 1)];
        if (!code) repeated(index, "with", replacement, next);
        blocks = next;
        written.push(...replaced.map((entry) => entry.markdown));
        break;
      }
      case "insert": {
        const markdown = stringOf(op.markdown);
        if (!markdown) throw invalidOp(index, "insert takes markdown");
        const position = anchorAt(blocks, op, index);
        parsed(index, "markdown", markdown);
        const inserted = newBlocks(markdown);
        const next = [...blocks.slice(0, position), ...inserted, ...blocks.slice(position)];
        repeated(index, "markdown", markdown, next);
        blocks = next;
        written.push(...inserted.map((entry) => entry.markdown));
        break;
      }
      case "delete": {
        const id = stringOf(op.block);
        const find = stringOf(op.find);
        if ((id === undefined) === (find === undefined)) {
          throw invalidOp(index, "delete takes find or block, not both");
        }
        if (find !== undefined) {
          const { index: at, at: offset, block } = locate(blocks, find, occurrence);
          const left = `${block.markdown.slice(0, offset)}${block.markdown.slice(offset + find.length)}`;
          const emptied = left.trim() === "";
          blocks = emptied
            ? blocks.filter((_, position) => position !== at)
            : blocks.map((entry, position) =>
                position === at ? { id: entry.id, markdown: left } : entry
              );
          written.push(emptied ? `removed block ${block.id}` : left);
          break;
        }
        const at = blocks.findIndex((block) => block.id === id);
        if (at === -1) throw new EditRefused(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        blocks = blocks.filter((_, position) => position !== at);
        written.push(`removed block ${id}`);
        break;
      }
      case "move": {
        const id = stringOf(op.block);
        if (!id) throw invalidOp(index, "move takes block");
        const moved = blocks.find((block) => block.id === id);
        if (moved === undefined) {
          throw new EditRefused(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        }
        const rest = blocks.filter((block) => block.id !== id);
        const position = anchorAt(rest, op, index);
        blocks = [...rest.slice(0, position), moved, ...rest.slice(position)];
        written.push(moved.markdown);
        break;
      }
      case "retype": {
        const id = stringOf(op.block);
        const type = stringOf(op.type);
        if (!id) throw invalidOp(index, "retype takes block");
        if (!type) throw invalidOp(index, "retype takes type");
        if (!declared.includes(type))
          throw refused(
            index,
            "type",
            "undeclared-block-type",
            `${OUTSIDE_SCHEMA}unknown typed block ${JSON.stringify(type)}`
          );
        const block = blocks.find((entry) => entry.id === id);
        if (block === undefined) {
          throw new EditRefused(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        }
        const attributes =
          typeof op.attributes === "object" &&
          op.attributes !== null &&
          !Array.isArray(op.attributes)
            ? (op.attributes as Json)
            : {};
        const lines = block.markdown.split("\n");
        const container = CONTAINER.exec(lines[0] ?? "");
        const markdown =
          container?.[1] === undefined
            ? `${typedOpener(type, id, attributes)}\n${block.markdown}\n:::`
            : [
                `${container[1]}${typedOpener(type, id, attributes).slice(3)}`,
                ...lines.slice(1),
              ].join("\n");
        blocks = blocks.map((entry) => (entry.id === id ? { id, markdown } : entry));
        written.push(markdown);
        break;
      }
      case "delete_row":
      case "delete_column":
        throw new EditNotApplied(
          `doc-edit's ${op.op} is a table edit, which the stand-in does not apply`
        );
      default:
        throw invalidOp(index, "op");
    }
    if (joinBlocks(blocks) === before) unchanged.push(index);
  });
  return { blocks, unchanged, written };
}
