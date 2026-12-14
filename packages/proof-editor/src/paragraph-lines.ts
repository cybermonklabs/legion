/**
 * The strict reader's checks of a paragraph's source lines, in refusal order. A directive-like
 * line can be text in the syntax tree while still violating the document service's write rules.
 * `paragraphLineReader` checks a paragraph's first line with `firstLineReason` and its later
 * lines with `laterLineJudge`. In a task item's first paragraph, a line under a checkbox that
 * ends its line is also a later line.
 *
 * The first check strips the prefixes of enclosing containers and indentation, then asks
 * `lineReason` at the paragraph's directive depth. A missing prefix stops the stripping on a
 * lazy continuation. Only spaces and tabs count as indentation. Four columns skip this check.
 * Below four, it reads to the LF, including trailing whitespace, so `:::` followed by spaces
 * remains a refused closing line. Trailing spaces or tabs after a typed opener are removed
 * before the check, as the directive tokenizer removes them (./directive-container).
 *
 * On later lines, `typedOpeningReason` next refuses a typed opener that continues a paragraph,
 * at any indentation. Finally, the depth-zero `lineReason` check reads from the line's start,
 * without stripping container prefixes, past its leading whitespace (`trimStart`, including a
 * no-break space). A quote marker therefore keeps that line from matching an opener.
 * The first line has no continuation check: a valid opening there is the typed block itself. An
 * opening the directive tokenizer tried there and could not open, its attributes or the text
 * after them malformed, is refused as a malformed directive (`MALFORMED_OPENING`), as Go's block
 * parser refused it; the caller names those openings by where the tokenizer tried them.
 *
 * The continuation and depth-zero checks omit trailing spaces and tabs on the paragraph's last
 * line (`paragraphLineEnd`). Earlier lines keep them. The first check reads to the LF instead.
 *
 * The checks use the source's LF view (./line-feeds), as the server's write path does. Tree
 * positions count into remark's source, so the reader converts them with the view's `at`.
 * It reads each judged line and each enclosing container's opening prefix once per document,
 * rather than reading a document prefix for every paragraph.
 *
 * `firstRefusedParagraphLine` serves the strict reader's paragraph-line pass
 * (`rejectUnsupportedDirectiveSyntax` in ./block-schema.ts) and its search for an opening past
 * the typed nesting bound (`typedNestingBoundRefusal` in ./strict-typed-refusals.ts).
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

/** The continuation and depth-zero checks ignore trailing spaces and tabs on a paragraph's last
 *  line, but keep them on earlier lines. Never trim before the checked text's start, `from`. */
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
 *  group. Go's block parser reads the opening alone (`ParseTypedDirectiveOpen` in
 *  packages/envoy/internal/dispatch/pmdoc/directive.go), as the browser's directive tokenizer
 *  does (./directive-container), and so does its paragraph reading (`typedOpeningReason`); its
 *  browser reading does not. */
const TYPED_OPENING_THEN_BLANKS = new RegExp(`^(${TYPED_OPENING.source.slice(1, -1)})[ \\t]+$`);

/** A typed block's opening line as Go's block parser reads one (`ParseTypedDirectiveOpen` in
 *  packages/envoy/internal/dispatch/pmdoc/directive.go): a run of three or more colons, a name,
 *  then braces that end the line but for spaces or tabs after them. Go makes a typed block of no
 *  other line: a bare `:::name` is a malformed directive to it. Unlike `TYPED_OPENING`, the run
 *  may be longer than three colons, as it is for a typed block that holds typed blocks. */
export const TYPED_BLOCK_OPENING = /^:{3,}[A-Za-z0-9_-]+\{[^\n\r]*\}[ \t]*$/;

/** The document service's refusal of a typed block's opening it cannot read: a malformed
 *  directive (pmdoc's `unsupportedDirectiveReason`). */
export const MALFORMED_OPENING =
  "typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported";

/** Go's paragraph reading of a later line: the refusal of a typed block's opening written from
 *  `from` to `end` in `text`, the line past its containers' prefixes and its indentation, up to
 *  its end in the paragraph, judged and quoted without the spaces and tabs that end it. Go keeps
 *  those of every line of a paragraph but its last (`paragraphLineEnd`), and they end an opening
 *  as nothing at all, so a line with them is refused as the same line without them is. */
function typedOpeningReason(text: string, from: number, end: number): string | undefined {
  // Both patterns open with three colons, so a line that does not can match them nowhere.
  if (!text.startsWith(":::", from)) return undefined;
  const written = text.slice(from, end).replace(TYPED_OPENING_THEN_BLANKS, "$1");
  if (!TYPED_OPENING.test(written)) return undefined;
  return `${JSON.stringify(written)} continues a paragraph, so it is the paragraph's text rather than a typed block: a typed block opens on a line of its own, indented less than four columns past the lines around it; put it in code to write it as text`;
}

/** The block parser's refusal of a line's text (`unsupportedDirectiveParser`), asked at the
 *  paragraph's count of typed blocks, `directives`: it refuses a typed block's opening inside
 *  `maxDirectiveNesting` of them. `TYPED_OPENING_THEN_BLANKS` opens with three colons, so a line
 *  that does not can match it nowhere. */
function blockParserReason(
  line: string,
  lineReason: (line: string, directives: number) => string | undefined,
  directives: number
): string | undefined {
  return lineReason(
    line.startsWith(":::") ? line.replace(TYPED_OPENING_THEN_BLANKS, "$1") : line,
    directives
  );
}

/** Go's judge of a paragraph's first line, which starts at `offset` in `text`, the LF view's text,
 *  where the paragraph's text starts: past its containers' prefixes and its indentation. The
 *  paragraph ends at `paragraphEnd`. It gives the reason Go refuses the line, or undefined where Go
 *  reads it as the paragraph's text. Go reads a first line two ways, in this order. Its block
 *  parser (`blockParserReason`) reads the line to its LF, trailing whitespace included, since a
 *  line it refuses opens a block of its own before a paragraph can; a first line stands less than
 *  four columns in, or it would be indented code, so that parser always reads it. Then the browser
 *  reading (`browserLineReason`, `lineReason` at no typed block, since the browser's parser reads a
 *  typed block's opening as text at any nesting) reads the line past the whitespace it opens with,
 *  to its end in the paragraph. The paragraph's typed opening is not read: a first line of its
 *  shape the tokenizer tried and could not open is the reader's (`paragraphLineReader`). */
function firstLineReason(
  text: string,
  offset: number,
  paragraphEnd: number,
  lineReason: (line: string, directives: number) => string | undefined,
  directives: number
): string | undefined {
  const lineFeed = lineEnd(text, offset);
  return (
    blockParserReason(text.slice(offset, lineFeed), lineReason, directives) ??
    lineReason(
      text.slice(offset, paragraphLineEnd(text, offset, lineFeed, paragraphEnd)).trimStart(),
      0
    )
  );
}

/** Go's judge of a paragraph's later lines inside `containers`, built once for the paragraph,
 *  which ends at `paragraphEnd` in `text`, the LF view's text. It takes a later line's start
 *  offset in `text` and gives the reason Go refuses that line, or undefined where Go reads it as
 *  the paragraph's text. The three readings come in Go's order. The block parser's
 *  (`blockParserReason`) comes first, since a line it refuses is a block of its own in Go: the
 *  line past its containers' prefixes and its indentation, to its LF. Then the paragraph's typed
 *  opening (`paragraphDirectiveReason`), from the same start, and then the browser's
 *  (`browserLineReason`, `lineReason` at no typed block), from the line's start; both read to the
 *  line's end in the paragraph. */
function laterLineJudge(
  text: string,
  containers: readonly Container[],
  paragraphEnd: number,
  lineReason: (line: string, directives: number) => string | undefined,
  directives: number
): (line: number) => string | undefined {
  return (line) => {
    const lineFeed = lineEnd(text, line);
    const cursor = pastContainers(text, line, containers);
    const indent = pastIndent(text, cursor);
    // Four or more columns in, the line is indented code to the block parser, which leaves it.
    if (indent.column - cursor.column < 4) {
      const reason = blockParserReason(text.slice(indent.offset, lineFeed), lineReason, directives);
      if (reason !== undefined) return reason;
    }
    const end = paragraphLineEnd(text, indent.offset, lineFeed, paragraphEnd);
    return (
      typedOpeningReason(text, indent.offset, end) ??
      lineReason(text.slice(line, end).trimStart(), 0)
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
 *  a typed block's opening as text at any nesting. A paragraph whose start is in `unopened`, where
 *  the directive tokenizer tried a typed block's opening and its attributes, or the text after
 *  them, kept it from opening, has its first line refused as a malformed directive, as Go's block
 *  parser refused it. The reader builds the container a node opens the first time it judges a
 *  later line of a paragraph under that node, and keeps it for every later paragraph under it, so
 *  it serves the paragraphs of the one tree remark parsed from `source`. */
function paragraphLineReader(
  source: LineFeedText,
  lineReason: (line: string, directives: number) => string | undefined,
  counts: (reason: string) => boolean,
  unopened: ReadonlySet<number>
): (paragraph: ParagraphLines) => LineRefusal | undefined {
  const { text } = source;
  const built = new Map<MarkdownNode, Container | null>();
  return (paragraph) => {
    const { ancestors, opensWithCheckbox, directives } = paragraph;
    const start = source.at(paragraph.start);
    const paragraphEnd = source.at(paragraph.end);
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
    // A paragraph can end before its physical line's LF, so keep iteration inside its source span.
    const paragraphText = text.slice(start, paragraphEnd);
    let lineOffset = 0;
    for (let index = 0; ; index++) {
      const offset = start + lineOffset;
      let reason: string | undefined;
      if (index > 0 || underCheckbox) {
        laterLine ??= laterLineJudge(
          text,
          containersOf(source, built, ancestors),
          paragraphEnd,
          lineReason,
          directives
        );
        reason = laterLine(offset);
      } else if (!opensWithCheckbox) {
        reason =
          firstLineReason(text, offset, paragraphEnd, lineReason, directives) ??
          (unopened.has(paragraph.start) ? MALFORMED_OPENING : undefined);
      }
      if (reason !== undefined && counts(reason)) return { offset, reason };
      const nextLine = paragraphText.indexOf("\n", lineOffset);
      if (nextLine === -1) return undefined;
      lineOffset = nextLine + 1;
    }
  };
}

/**
 * The first paragraph line of `tree`, in document order, that Go refuses for a reason `counts`
 * takes, as the strict reader names it: `line <n>: ` then the reason, or undefined where Go reads
 * each paragraph line of `tree` as text or refuses it for a reason `counts` does not take. Left
 * out, `counts` takes every reason, so the first refused line is named. `tree` is the tree remark
 * parsed from `markdown`, and `lineReason` is the refusal of a line's text that
 * `paragraphLineReader` takes, as are `unopened`, the tree offsets of the typed openings the
 * directive tokenizer tried and could not open (`unopenedOpenings` of ./directive-container.ts).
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
  counts: (reason: string) => boolean = () => true,
  unopened: ReadonlySet<number> = new Set()
): string | undefined {
  const source = lineFeedText(markdown);
  const refusalOf = paragraphLineReader(source, lineReason, counts, unopened);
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
