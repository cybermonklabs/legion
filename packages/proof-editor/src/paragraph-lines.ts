/**
 * Go's readings of a paragraph's lines. The document service reads a paragraph line up to three
 * ways, in the order below, and refuses it at the first reading that refuses it; the strict
 * reader judges a paragraph line by these readings alone. The reader `paragraphLineReader` makes
 * for a document judges a paragraph's lines in document order and gives the first that Go
 * refuses. It judges a paragraph's first line by `firstLineReason`, and its later lines by
 * `laterLineJudge`: each line after its first, and in a task item's first paragraph the line
 * under a checkbox that ends its line, since Go reads that paragraph's first line from the
 * checkbox.
 *
 * Its block parser (pmdoc `unsupportedDirectiveParser`) is offered each line where a block can
 * open, a paragraph's first line included, past the prefixes of the containers that match it, in
 * order: a quote's marker and optional spacing, a list item's content indentation, a footnote
 * definition's four columns, and up to a typed block's opening indentation. A missing prefix stops
 * the stripping for a lazy continuation. Only spaces and tabs count as indentation; four columns
 * make indented code, which that parser leaves alone. Under four, it judges the rest of the line
 * up to its LF, trailing whitespace included, so it refuses `:::` then spaces on any line. A typed
 * block's opening that spaces or tabs end is that opening to this reader, as it is to the
 * browser's tokenizer (./directive-container), so inside `maxDirectiveNesting` typed blocks it
 * refuses that opening as it refuses the opening that nothing follows; Go's block parser reads
 * such a line as no opening and refuses it as a malformed directive (`ParseTypedDirectiveOpen`),
 * which this reader does not mirror. A paragraph's first line starts in the tree where its text
 * does, past its containers' prefixes and its indentation, so the parser reads that line from
 * there.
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
 * so an LF alone ends a line. The tree's offsets count into the source remark parsed: the reader
 * converts the paragraph's offsets with the view's `at`, the containers are built from the
 * ancestors' offsets converted the same way, and the line offsets the judges take, and the offset
 * the reader gives, count into the view's text. They read the judged lines, and the enclosing
 * containers' prefixes on their opening lines, with all of a list marker's spacing, once per
 * document, not a document prefix and not the rest of an opening line.
 *
 * `firstRefusedParagraphLine` walks a tree remark parsed and asks that reader of each of its
 * paragraphs. It is the strict reader's paragraph-line pass (`rejectUnsupportedDirectiveSyntax` in
 * ./block-schema.ts) and its search for a typed block's opening past the typed nesting bound
 * (`typedNestingBoundRefusal` in ./strict-typed-refusals.ts).
 */

import { type LineFeedText, lineFeedText, lineNumber } from "./line-feeds.js";

/** A node of the tree remark parsed, as this module reads it. Its positions are the tree's own
 *  offsets, which count into the source remark parsed. */
interface MarkdownNode {
  readonly type: string;
  readonly children?: readonly MarkdownNode[];
  /** A list item's task state: a boolean where it holds a checkbox
   *  (mdast-util-gfm-task-list-item). */
  readonly checked?: boolean | null;
  readonly position?: {
    readonly start?: { readonly line?: number; readonly offset?: number };
    readonly end?: { readonly offset?: number };
  };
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
 *  parent, not its innermost child. It reads the containers' prefixes and the spaces and tabs
 *  around them, and stops before the line's text and its LF. */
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
 *  mdast's listItem starts at the marker, so its preceding indentation belongs to the width too. */
function listContent(text: string, marker: Cursor): Cursor {
  let offset = marker.offset + 1;
  if (/[0-9]/.test(text[marker.offset])) {
    while (offset < text.length && /[0-9]/.test(text[offset])) offset++;
    offset++; // The ordered marker's `.` or `)`.
  }
  const afterMarker = { offset, column: marker.column + offset - marker.offset };
  const indent = pastIndent(text, afterMarker);
  const width = indent.column - afterMarker.column;
  const blank = indent.offset === text.length || text[indent.offset] === "\n";
  if (blank || width > 4) {
    return takeIndent(text, afterMarker, 1);
  }
  return indent;
}

/** The container `node` opens inside the containers `outer`, with the prefix Go's block parser
 *  strips from a line inside it, or null where the node opens none. The node's positions are the
 *  tree's own offsets. */
function containerOf(
  source: LineFeedText,
  node: MarkdownNode,
  outer: readonly Container[]
): Container | null {
  const nodeStart = node.position?.start;
  if (nodeStart?.offset === undefined) return null;
  const { text } = source;
  const offset = source.at(nodeStart.offset);
  switch (node.type) {
    case "blockquote":
      return { type: "quote" };
    case "footnoteDefinition": {
      // The definition's opener consumes its label and all spaces or tabs before its first
      // child (pmdoc footnoteDefinitionParser), where that child starts on the definition's
      // line. Continuations consume four columns instead.
      const line = lineStart(text, offset);
      const childStart = node.children?.[0]?.position?.start;
      const content =
        childStart?.offset !== undefined &&
        childStart.line !== undefined &&
        childStart.line === nodeStart.line
          ? atOffset(text, { offset: line, column: 0 }, source.at(childStart.offset))
          : undefined;
      return { type: "indent", line, width: 4, content };
    }
    case "listItem":
    case "containerDirective": {
      const line = lineStart(text, offset);
      const parent = pastContainers(text, line, outer);
      const marker = atOffset(text, parent, offset);
      if (node.type === "containerDirective") {
        return { type: "cappedIndent", width: marker.column - parent.column };
      }
      const content = listContent(text, marker);
      return { type: "indent", line, width: content.column - parent.column, content };
    }
    default:
      return null;
  }
}

/** The containers `ancestors` open around a paragraph, outermost first. `built` holds the
 *  container of each node a paragraph met before, or null for a node that opens none. A node's
 *  container depends only on the text and the containers outside it, so it is the same for every
 *  paragraph under the node: a node met for the first time is built from the containers of the
 *  nodes outside it, which `built` holds already. Each container is built once per document, so
 *  a long opening line costs nothing for each paragraph inside the container. */
function containersOf(
  source: LineFeedText,
  built: Map<MarkdownNode, Container | null>,
  ancestors: readonly MarkdownNode[]
): Container[] {
  const containers: Container[] = [];
  for (const node of ancestors) {
    let container = built.get(node);
    if (container === undefined) {
      container = containerOf(source, node, containers);
      built.set(node, container);
    }
    if (container !== null) containers.push(container);
  }
  return containers;
}

/** A typed block's opening line, which Go's reader refuses on a paragraph's later line however far
 *  in it stands (`paragraphTypedOpening` in packages/envoy/internal/dispatch/pmdoc/directive.go). */
export const TYPED_OPENING = /^:::[A-Za-z0-9_-]+\{[^\u2028\u2029]*\}$/;

/** A typed block's opening line (`TYPED_OPENING`) that spaces or tabs end, the opening in its first
 *  group. The browser's directive tokenizer reads the opening alone (./directive-container), and
 *  so do this reader's block-parser and paragraph readings (`typedOpeningReason`); its browser
 *  reading does not. Go reads such a line as no opening (`ParseTypedDirectiveOpen` in
 *  packages/envoy/internal/dispatch/pmdoc/directive.go), so the two readers answer otherwise for
 *  it, and pmdoc's typed-block parity table gives Go's own answer of each such row. */
const TYPED_OPENING_THEN_BLANKS = new RegExp(`^(${TYPED_OPENING.source.slice(1, -1)})[ \\t]+$`);

/** A typed block's opening line as the browser's directive tokenizer reads one: a run of three or
 *  more colons, a name, then braces that end the line but for spaces or tabs after them. Go's block
 *  parser (`ParseTypedDirectiveOpen` in packages/envoy/internal/dispatch/pmdoc/directive.go) reads
 *  such a line with nothing after its braces, and makes a typed block of no other line: a bare
 *  `:::name` is a malformed directive to it. Unlike `TYPED_OPENING`, the run may be longer than
 *  three colons, as it is for a typed block that holds typed blocks. */
export const TYPED_BLOCK_OPENING = /^:{3,}[A-Za-z0-9_-]+\{[^\n\r]*\}[ \t]*$/;

/** The paragraph reading of a later line: the refusal of a typed block's opening written from
 *  `from` to `end` in `text`, the line past its containers' prefixes and its indentation, up to
 *  its end in the paragraph, judged and quoted without the spaces and tabs that end it. Go keeps
 *  those of every line of a paragraph but its last (`paragraphLineEnd`); this reader reads them as
 *  ending the opening as nothing at all, as the browser's directive tokenizer does, where Go reads
 *  a line they end as no opening. */
function typedOpeningReason(text: string, from: number, end: number): string | undefined {
  // Both patterns open with three colons, so a line that does not can match them nowhere.
  if (!text.startsWith(":::", from)) return undefined;
  const written = text.slice(from, end).replace(TYPED_OPENING_THEN_BLANKS, "$1");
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

/** Go's judge of a paragraph's later lines inside `containers`, built once for the paragraph,
 *  which ends at `paragraphEnd` in `text`, the LF view's text. It takes a later line's start
 *  offset in `text` and gives the reason Go refuses that line, or undefined where Go reads it as
 *  the paragraph's text. The three readings come in Go's order. The block parser's
 *  (`unsupportedDirectiveParser`, `judges.blockParser`) comes first, since a line it refuses is a
 *  block of its own in Go: the line past its containers' prefixes and its indentation, to its LF.
 *  Then the paragraph's typed opening (`paragraphDirectiveReason`), from the same start, and then
 *  the browser's (`browserLineReason`, `judges.browser`), from the line's start; both read to the
 *  line's end in the paragraph. */
function laterLineJudge(
  text: string,
  containers: readonly Container[],
  paragraphEnd: number,
  judges: LineJudges
): (line: number) => string | undefined {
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

/** A paragraph of the tree, as the reader of `paragraphLineReader` judges it. */
interface ParagraphLines {
  /** The paragraph's start offset in the tree, which counts into the source remark parsed. */
  readonly start: number;
  /** The paragraph's end offset in the tree. */
  readonly end: number;
  /** The nodes around the paragraph, outermost first. */
  readonly ancestors: readonly MarkdownNode[];
  /** Whether the paragraph opens with a checkbox: whether it is a task item's first paragraph. */
  readonly opensWithCheckbox: boolean;
  /** How many typed blocks stand around the paragraph. */
  readonly directives: number;
}

/** A paragraph line Go refuses: where it starts in the LF view's text, and Go's reason. */
interface LineRefusal {
  readonly offset: number;
  readonly reason: string;
}

/** The reader of the paragraphs of one document, whose LF view is `source`: it gives the first
 *  line of a paragraph, in document order, that Go refuses for a reason `counts` takes, or
 *  undefined where Go reads each of its lines as the paragraph's text or refuses it for a reason
 *  `counts` does not take. A line's reason is that of the first of its readings that refuses it, in
 *  Go's order; the reader goes on past a line whose reason `counts` does not take, and asks that
 *  line none of its later readings. `lineReason` is the refusal of a line's text past the
 *  whitespace it opens with, inside a count of typed blocks, or undefined where the line is text
 *  (block-schema's `unsupportedDirectiveReason`). The block parser's reading asks it at the
 *  paragraph's count of typed blocks, and the browser's at none, since the browser's parser reads
 *  a typed block's opening as text at any nesting. The reader builds the container a node opens
 *  the first time it judges a later line of a paragraph under that node, and keeps it for every
 *  later paragraph under it, so it serves the paragraphs of the one tree remark parsed from
 *  `source`. */
function paragraphLineReader(
  source: LineFeedText,
  lineReason: (line: string, directives: number) => string | undefined,
  counts: (reason: string) => boolean
): (paragraph: ParagraphLines) => LineRefusal | undefined {
  const { text } = source;
  const built = new Map<MarkdownNode, Container | null>();
  return (paragraph) => {
    const { ancestors, opensWithCheckbox, directives } = paragraph;
    const start = source.at(paragraph.start);
    const paragraphEnd = source.at(paragraph.end);
    const judges: LineJudges = {
      // `TYPED_OPENING_THEN_BLANKS` opens with three colons, so a line that does not can match it
      // nowhere.
      blockParser: (line) =>
        lineReason(
          line.startsWith(":::") ? line.replace(TYPED_OPENING_THEN_BLANKS, "$1") : line,
          directives
        ),
      browser: (line) => lineReason(line, 0),
    };
    // A task item's first paragraph starts on the line under its checkbox exactly when an LF
    // stands right before its start. The task-list extension (mdast-util-gfm-task-list-item)
    // moves the paragraph's start past one source character of its first text, so a start just
    // after an LF is on the next line, and the view's `at` maps an offset at a CRLF's dropped LF
    // to the next line's start. That first line is then a later line in Go's reading. Otherwise
    // the paragraph's first line is the checkbox's, the start resting on that line's text or,
    // where the extension leaves it, at the checkbox itself; Go reads that line from the
    // checkbox, so it is skipped.
    const underCheckbox = opensWithCheckbox && text[start - 1] === "\n";
    let laterLine: ((line: number) => string | undefined) | undefined;
    let lineOffset = start;
    for (const [index, line] of text.slice(start, paragraphEnd).split("\n").entries()) {
      const offset = lineOffset;
      lineOffset += line.length + 1;
      let reason: string | undefined;
      if (index > 0 || underCheckbox) {
        laterLine ??= laterLineJudge(
          text,
          containersOf(source, built, ancestors),
          paragraphEnd,
          judges
        );
        reason = laterLine(offset);
      } else if (!opensWithCheckbox) {
        reason = firstLineReason(text, offset, paragraphEnd, judges);
      }
      if (reason !== undefined && counts(reason)) return { offset, reason };
    }
    return undefined;
  };
}

/**
 * The first paragraph line of `tree`, in document order, that Go refuses for a reason `counts`
 * takes, as the strict reader names it: `line <n>: ` then the reason, or undefined where Go reads
 * each paragraph line of `tree` as text or refuses it for a reason `counts` does not take. Left
 * out, `counts` takes every reason, so the first refused line is named. `tree` is the tree remark
 * parsed from `markdown`, and `lineReason` is the refusal of a line's text that
 * `paragraphLineReader` takes.
 *
 * It builds the LF view of `markdown` and the reader of its paragraphs once, and asks that reader
 * once of each paragraph of `tree`, with the paragraph's start and end offsets, the nodes around it
 * from the root down, the count of container directives around it, and whether it is a task item's
 * first paragraph, the one that opens with a checkbox. n is the line of the view that holds the
 * refused line's start (`lineNumber` of ./line-feeds.ts), counted from that offset for the named
 * line alone, so it does not depend on the task-list extension's line numbers and costs one scan
 * of a document prefix at most.
 */
export function firstRefusedParagraphLine(
  tree: MarkdownNode,
  markdown: string,
  lineReason: (line: string, directives: number) => string | undefined,
  counts: (reason: string) => boolean = () => true
): string | undefined {
  const source = lineFeedText(markdown);
  const refusalOf = paragraphLineReader(source, lineReason, counts);
  const ancestors: MarkdownNode[] = [];
  const visit = (
    node: MarkdownNode,
    directives: number,
    opensWithCheckbox: boolean
  ): string | undefined => {
    const start = node.position?.start?.offset;
    const end = node.position?.end?.offset;
    if (node.type === "paragraph" && start !== undefined && end !== undefined) {
      const refusal = refusalOf({ start, end, ancestors, opensWithCheckbox, directives });
      if (refusal !== undefined) {
        return `line ${lineNumber(source.text, refusal.offset)}: ${refusal.reason}`;
      }
    }
    const inner = node.type === "containerDirective" ? directives + 1 : directives;
    // A task item's first paragraph holds its checkbox (mdast-util-gfm-task-list-item).
    const checkboxParagraph =
      typeof node.checked === "boolean"
        ? node.children?.find((child) => child.type === "paragraph")
        : undefined;
    ancestors.push(node);
    for (const child of node.children ?? []) {
      const refusal = visit(child, inner, child === checkboxParagraph);
      // Once a line is refused nothing pops `ancestors`, which nothing reads again.
      if (refusal !== undefined) return refusal;
    }
    ancestors.pop();
    return undefined;
  };
  return visit(tree, 0, false);
}
