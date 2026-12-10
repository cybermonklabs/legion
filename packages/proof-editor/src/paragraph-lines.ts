/**
 * Go's readings of a paragraph's lines. The document service reads a paragraph line up to three
 * ways, in the order below, and refuses it at the first reading that refuses it; the strict
 * reader judges a paragraph line by these readings alone. `paragraphLineRefusal` judges a
 * paragraph's lines in document order and gives the first that Go refuses. It judges a
 * paragraph's first line by `firstLineReason`, and its later lines by `laterLineJudge`: each line
 * after its first, and in a task item's first paragraph the line under a checkbox that ends its
 * line, since Go reads that paragraph's first line from the checkbox.
 *
 * Its block parser (pmdoc `unsupportedDirectiveParser`) is offered each line where a block can
 * open, a paragraph's first line included, past the prefixes of the containers that match it, in
 * order: a quote's marker and optional spacing, a list item's content indentation, a footnote
 * definition's four columns, and up to a typed block's opening indentation. A missing prefix stops
 * the stripping for a lazy continuation. Only spaces and tabs count as indentation; four columns
 * make indented code, which that parser leaves alone. Under four, it judges the rest of the line
 * up to its LF, trailing whitespace included, so it refuses `:::` then spaces on any line. A
 * paragraph's first line starts in the tree where its text does, past its containers' prefixes
 * and its indentation, so the parser reads that line from there.
 *
 * Its paragraph reading (pmdoc `paragraphDirectiveReason`) refuses a typed block's opening that
 * continues the paragraph, at any indentation: a later line's text past its containers' prefixes
 * and its indentation, up to the line's end in the paragraph. On a paragraph's first line such an
 * opening is the typed block itself, so this reading leaves that line alone.
 *
 * Its browser reading (pmdoc `browserLineReason`, which `paragraphDirectiveReason` asks) reads the
 * line as the browser's parser does, past the whitespace it opens with (`trimStart`, which takes a
 * no-break space too): a later line from its start, its containers' prefixes included, so a
 * quote's marker opening the line keeps it text, and the first line from where the paragraph's
 * text starts. It reads up to the line's end in the paragraph. It reads a typed block's opening
 * as text however many typed blocks stand around the line, where the block parser refuses one
 * that opens inside `maxDirectiveNesting` typed blocks (./directive-container).
 *
 * A line's end in the paragraph is its LF, but on the paragraph's last line, at any indentation,
 * it stands before the spaces and tabs that end the line: goldmark trims those of the paragraph's
 * last line and of no other, while mdast's paragraph ends past them. The paragraph and browser
 * readings read to that end (`paragraphLineEnd`); the block parser reads to the LF.
 *
 * The judges read the source's LF view (./line-feeds), as the server's write path reads the text,
 * so an LF alone ends a line. The tree's offsets count into the source remark parsed:
 * `paragraphLineRefusal` converts the paragraph's offsets with the view's `at`, the containers are
 * built from the ancestors' offsets converted the same way, and the line offsets the judges take,
 * and the offset `paragraphLineRefusal` gives, count into the view's text. They read the judged
 * lines and the enclosing containers' prefixes on their opening lines, not a document prefix and
 * not the rest of an opening line.
 */

import type { LineFeedText } from "./line-feeds.js";

interface MarkdownContainer {
  readonly type: string;
  readonly children?: readonly MarkdownContainer[];
  readonly position?: { readonly start?: { readonly offset?: number } };
}

/** A position in a line of the text, with a zero-based, tab-expanded column. A partially
 *  consumed tab stays at its offset until the cursor has consumed all its columns. */
interface Cursor {
  readonly offset: number;
  readonly column: number;
}

type Container =
  | { readonly type: "quote" }
  | {
      readonly type: "indent";
      readonly line: number;
      readonly width: number;
      readonly content: Cursor | undefined;
    }
  | { readonly type: "cappedIndent"; readonly width: number };

function nextColumn(char: string, column: number): number {
  return char === "\t" ? column + 4 - (column % 4) : column + 1;
}

/** The cursor after the spaces and tabs at `from`. An LF is neither, so the scan stops before the
 *  line ending and reads only the indentation. */
function pastIndent(text: string, from: Cursor): Cursor {
  let { offset, column } = from;
  while (offset < text.length && (text[offset] === " " || text[offset] === "\t")) {
    column = nextColumn(text[offset], column);
    offset++;
  }
  return { offset, column };
}

/** Consume `width` columns of known indentation, retaining any unconsumed columns of a tab. */
function takeIndent(text: string, from: Cursor, width: number): Cursor {
  let { offset, column } = from;
  const target = column + width;
  while (column < target) {
    const next = nextColumn(text[offset], column);
    if (next > target) return { offset, column: target };
    column = next;
    offset++;
  }
  return { offset, column };
}

/** Advance to an offset on this line, expanding tabs from the current column. */
function atOffset(text: string, from: Cursor, target: number): Cursor {
  let { offset, column } = from;
  while (offset < target) {
    column = nextColumn(text[offset], column);
    offset++;
  }
  return { offset, column };
}

/** Strip matching containers in order from the line that starts at `line`. A missing prefix ends
 *  the stripping: the rest of a lazy continuation is offered to block parsers at that container's
 *  parent, not its innermost child. It reads only the containers' prefixes and the spaces and tabs
 *  before them, so it stops before the line's text and its LF. */
function pastContainers(text: string, line: number, containers: readonly Container[]): Cursor {
  let cursor: Cursor = { offset: line, column: 0 };
  for (const container of containers) {
    const indent = pastIndent(text, cursor);
    const width = indent.column - cursor.column;
    switch (container.type) {
      case "quote":
        if (width > 3 || text[indent.offset] !== ">") return cursor;
        cursor = { offset: indent.offset + 1, column: indent.column + 1 };
        if (text[cursor.offset] === " " || text[cursor.offset] === "\t") {
          cursor = takeIndent(text, cursor, 1);
        }
        break;
      case "indent":
        if (container.line === line && container.content) {
          cursor = container.content;
        } else {
          if (width < container.width) return cursor;
          cursor = takeIndent(text, cursor, container.width);
        }
        break;
      case "cappedIndent":
        cursor = takeIndent(text, cursor, Math.min(width, container.width));
        break;
    }
  }
  return cursor;
}

function lineStart(text: string, offset: number): number {
  while (offset > 0 && text[offset - 1] !== "\n") offset--;
  return offset;
}

function lineEnd(text: string, offset: number): number {
  while (offset < text.length && text[offset] !== "\n") offset++;
  return offset;
}

/** Where a paragraph line whose text runs from `from` to its LF at `lineFeed` ends in Go's
 *  paragraph, which ends at `paragraphEnd`: at the LF, but on the paragraph's last line before the
 *  spaces and tabs that end it, at any indentation and never before `from`. goldmark trims those
 *  of the paragraph's last line and of no other, while mdast's paragraph ends past them. Go's
 *  paragraph reading (`paragraphDirectiveReason`) and its browser reading (`browserLineReason`)
 *  both read a line to this end. */
function paragraphLineEnd(
  text: string,
  from: number,
  lineFeed: number,
  paragraphEnd: number
): number {
  if (paragraphEnd > lineFeed) return lineFeed;
  let end = paragraphEnd;
  while (end > from && (text[end - 1] === " " || text[end - 1] === "\t")) end--;
  return end;
}

/** A list item's content starts after its marker and one to four columns of spacing. A marker
 *  ending its line, or followed by five or more columns, contributes only one spacing column.
 *  mdast's listItem starts at the marker, so its preceding indentation belongs to the width too.
 *  It reads the marker and the spaces and tabs after it, which an LF ends, and none of the
 *  content. */
function listContent(text: string, marker: Cursor): Cursor {
  let offset = marker.offset + 1;
  if (/[0-9]/.test(text[marker.offset])) {
    while (offset < text.length && /[0-9]/.test(text[offset])) offset++;
    offset++; // The ordered marker's `.` or `)`.
  }
  const afterMarker = { offset, column: marker.column + offset - marker.offset };
  const indent = pastIndent(text, afterMarker);
  const width = indent.column - afterMarker.column;
  // The marker ends its line when the spaces and tabs after it reach the text's end or an LF.
  const blank = indent.offset === text.length || text[indent.offset] === "\n";
  if (blank || width > 4) {
    return takeIndent(text, afterMarker, 1);
  }
  return indent;
}

/** Whether no LF stands in `text` from `from` through `target`: whether `target` is on the line
 *  that holds `from`, before its LF. The scan reads from `from` to `target`, or to the LF where
 *  one comes first, never the rest of the line. */
function onLine(text: string, from: number, target: number): boolean {
  let offset = from;
  while (offset <= target && offset < text.length && text[offset] !== "\n") offset++;
  return offset > target;
}

/** The containers `ancestors` open around a paragraph, outermost first, each with the prefix Go's
 *  block parser strips from a line inside it. The ancestors' positions are the tree's own offsets.
 *  Each scan reads only a container's prefix on its opening line: back to the line's start, past
 *  the outer containers' prefixes and the indentation to a list item's or typed block's marker,
 *  past a list item's marker and spacing, and through a footnote definition's label and spacing.
 *  The scans stop before the opening line's text, so a long opening line costs nothing for each
 *  paragraph inside the container. */
function containersOf(source: LineFeedText, ancestors: readonly MarkdownContainer[]): Container[] {
  const { text } = source;
  const containers: Container[] = [];
  for (const node of ancestors) {
    const nodeStart = node.position?.start?.offset;
    if (nodeStart === undefined) continue;
    const offset = source.at(nodeStart);
    switch (node.type) {
      case "blockquote":
        containers.push({ type: "quote" });
        break;
      case "footnoteDefinition": {
        // The definition's opener consumes its label and all spaces or tabs before its first
        // child (pmdoc footnoteDefinitionParser). Continuations consume four columns instead.
        const line = lineStart(text, offset);
        const childStart = node.children?.[0]?.position?.start?.offset;
        const childOffset = childStart === undefined ? undefined : source.at(childStart);
        const content =
          childOffset !== undefined && onLine(text, offset, childOffset)
            ? atOffset(text, { offset: line, column: 0 }, childOffset)
            : undefined;
        containers.push({ type: "indent", line, width: 4, content });
        break;
      }
      case "listItem":
      case "containerDirective": {
        const line = lineStart(text, offset);
        const parent = pastContainers(text, line, containers);
        const marker = atOffset(text, parent, offset);
        if (node.type === "listItem") {
          const content = listContent(text, marker);
          containers.push({
            type: "indent",
            line,
            width: content.column - parent.column,
            content,
          });
        } else {
          containers.push({ type: "cappedIndent", width: marker.column - parent.column });
        }
        break;
      }
      default:
        break;
    }
  }
  return containers;
}

/** A typed block's opening line, which Go's reader refuses on a paragraph's later line however far
 *  in it stands (`paragraphTypedOpening` in packages/envoy/internal/dispatch/pmdoc/directive.go). */
export const TYPED_OPENING = /^:::[A-Za-z0-9_-]+\{[^\u2028\u2029]*\}$/;

/** Go's paragraph reading of a later line: the refusal of a typed block's opening written from
 *  `from` to `end` in `text`, the line past its containers' prefixes and its indentation, up to
 *  its end in the paragraph. */
function typedOpeningReason(text: string, from: number, end: number): string | undefined {
  // The pattern opens with three colons, so a line that does not can match it nowhere.
  if (!text.startsWith(":::", from)) return undefined;
  const written = text.slice(from, end);
  if (!TYPED_OPENING.test(written)) return undefined;
  return `${JSON.stringify(written)} continues a paragraph, so it is the paragraph's text rather than a typed block: a typed block opens on a line of its own, indented less than four columns past the lines around it; put it in code to write it as text`;
}

/** Go's refusals of a line's text past the whitespace it opens with, one for each reading that
 *  judges a line's text alone, each giving undefined where Go reads the text as the paragraph's. */
interface LineJudges {
  /** The block parser's (`unsupportedDirectiveParser`), asked at the paragraph's count of typed
   *  blocks: it refuses a typed block's opening inside `maxDirectiveNesting` of them. */
  readonly blockParser: (line: string) => string | undefined;
  /** The browser's (`browserLineReason`), which reads a typed block's opening as text at any
   *  nesting. */
  readonly browser: (line: string) => string | undefined;
}

/** Go's judge of a paragraph's first line, which starts at `offset` in `text`, the LF view's text,
 *  where the paragraph's text starts: past its containers' prefixes and its indentation. The
 *  paragraph ends at `paragraphEnd`. It gives the reason Go refuses the line, or undefined where Go
 *  reads it as the paragraph's text. Go reads a first line two ways, in this order. Its block
 *  parser (`unsupportedDirectiveParser`, `judges.blockParser`) reads the line to its LF, trailing
 *  whitespace included, since a line it refuses opens a block of its own before a paragraph can; a
 *  first line stands less than four columns in, or it would be indented code, so that parser
 *  always reads it. Then the browser reading (`browserLineReason`, `judges.browser`) reads the
 *  line past the whitespace it opens with, to its end in the paragraph. The paragraph's typed
 *  opening is not read: on a first line, such an opening is the typed block itself. */
function firstLineReason(
  text: string,
  offset: number,
  paragraphEnd: number,
  judges: LineJudges
): string | undefined {
  const lineFeed = lineEnd(text, offset);
  return (
    judges.blockParser(text.slice(offset, lineFeed)) ??
    judges.browser(
      text.slice(offset, paragraphLineEnd(text, offset, lineFeed, paragraphEnd)).trimStart()
    )
  );
}

/** Go's judge of a paragraph's later lines inside the containers `ancestors` name, built once for
 *  the paragraph, which ends at `paragraphEnd` in `source.text`. It takes a later line's start
 *  offset in `source.text` and gives the reason Go refuses that line, or undefined where Go reads
 *  it as the paragraph's text. The three readings come in Go's order. The block parser's
 *  (`unsupportedDirectiveParser`, `judges.blockParser`) comes first, since a line it refuses is a
 *  block of its own in Go: the line past its containers' prefixes and its indentation, to its LF.
 *  Then the paragraph's typed opening (`paragraphDirectiveReason`), from the same start, and then
 *  the browser's (`browserLineReason`, `judges.browser`), from the line's start; both read to the
 *  line's end in the paragraph. */
function laterLineJudge(
  source: LineFeedText,
  ancestors: readonly MarkdownContainer[],
  paragraphEnd: number,
  judges: LineJudges
): (line: number) => string | undefined {
  const { text } = source;
  const containers = containersOf(source, ancestors);
  return (line) => {
    const lineFeed = lineEnd(text, line);
    const cursor = pastContainers(text, line, containers);
    const indent = pastIndent(text, cursor);
    // Four or more columns in, the line is indented code to the block parser, which leaves it.
    if (indent.column - cursor.column < 4) {
      const reason = judges.blockParser(text.slice(indent.offset, lineFeed));
      if (reason !== undefined) return reason;
    }
    const end = paragraphLineEnd(text, indent.offset, lineFeed, paragraphEnd);
    return (
      typedOpeningReason(text, indent.offset, end) ??
      judges.browser(text.slice(line, end).trimStart())
    );
  };
}

/** A paragraph of the tree, as `paragraphLineRefusal` judges it. */
interface ParagraphLines {
  /** The document's LF view. */
  readonly source: LineFeedText;
  /** The paragraph's start offset in the tree, which counts into the source remark parsed. */
  readonly start: number;
  /** The paragraph's end offset in the tree. */
  readonly end: number;
  /** The nodes around the paragraph, outermost first. */
  readonly ancestors: readonly MarkdownContainer[];
  /** Whether the paragraph opens with a checkbox: whether it is a task item's first paragraph. */
  readonly opensWithCheckbox: boolean;
  /** How many typed blocks stand around the paragraph. */
  readonly directives: number;
  /** The refusal of a line's text past the whitespace it opens with, inside `directives` typed
   *  blocks, or undefined where the line is text (block-schema's `unsupportedDirectiveReason`). */
  readonly lineReason: (line: string, directives: number) => string | undefined;
}

/** A paragraph line Go refuses: where it starts in the LF view's text, and Go's reason. */
interface LineRefusal {
  readonly offset: number;
  readonly reason: string;
}

/** The first line of `paragraph`, in document order, that Go refuses, or undefined where Go reads
 *  each of its lines as the paragraph's text. The block parser's reading asks `lineReason` at the
 *  paragraph's count of typed blocks, and the browser's at none, since the browser's parser reads
 *  a typed block's opening as text at any nesting. */
export function paragraphLineRefusal(paragraph: ParagraphLines): LineRefusal | undefined {
  const { source, ancestors, opensWithCheckbox, directives, lineReason } = paragraph;
  const { text } = source;
  const start = source.at(paragraph.start);
  const paragraphEnd = source.at(paragraph.end);
  const judges: LineJudges = {
    blockParser: (line) => lineReason(line, directives),
    browser: (line) => lineReason(line, 0),
  };
  // A task item's first paragraph starts on the line under its checkbox exactly when an LF stands
  // right before its start. The task-list extension (mdast-util-gfm-task-list-item) moves the
  // paragraph's start past one source character of its first text, so a start just after an LF
  // is on the next line, and the view's `at` maps an offset at a CRLF's dropped LF to the next
  // line's start. That first line is then a later line in Go's reading. Otherwise the paragraph's
  // first line is the checkbox's, the start resting on that line's text or, where the extension
  // leaves it, at the checkbox itself; Go reads that line from the checkbox, so it is skipped.
  const underCheckbox = opensWithCheckbox && text[start - 1] === "\n";
  let laterLine: ((line: number) => string | undefined) | undefined;
  let lineOffset = start;
  for (const [index, line] of text.slice(start, paragraphEnd).split("\n").entries()) {
    const offset = lineOffset;
    lineOffset += line.length + 1;
    let reason: string | undefined;
    if (index > 0 || underCheckbox) {
      laterLine ??= laterLineJudge(source, ancestors, paragraphEnd, judges);
      reason = laterLine(offset);
    } else if (!opensWithCheckbox) {
      reason = firstLineReason(text, offset, paragraphEnd, judges);
    }
    if (reason !== undefined) return { offset, reason };
  }
  return undefined;
}
