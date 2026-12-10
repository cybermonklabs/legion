/**
 * Go's readings of a paragraph's later lines: each line after its first, and in a task item's
 * first paragraph the line under a checkbox that ends its line (./task-continuation-line), since
 * Go reads that paragraph's first line from the checkbox. The document service reads a later line
 * three ways, in the order below, and refuses it at the first reading that refuses it; the strict
 * reader judges a later line by these three readings alone.
 *
 * Its block parser (pmdoc `unsupportedDirectiveParser`) is offered the line past the prefixes of
 * the containers that match it, in order: a quote's marker and optional spacing, a list item's
 * content indentation, a footnote definition's four columns, and up to a typed block's opening
 * indentation. A missing prefix stops the stripping for a lazy continuation. Only spaces and tabs
 * count as indentation; four columns make indented code, which that parser leaves alone. Under
 * four, it judges the rest of the line up to its LF, trailing whitespace included.
 *
 * Its paragraph reading (pmdoc `paragraphDirectiveReason`) refuses a typed block's opening that
 * continues the paragraph, at any indentation: the line's text past its containers' prefixes and
 * its indentation, up to the line's end in the paragraph, so that only the paragraph's last line
 * is read without its trailing whitespace, as goldmark trims it.
 *
 * Its browser reading (pmdoc `browserLineReason`, which `paragraphDirectiveReason` asks) reads the
 * line as the browser's parser does: from its start, its containers' prefixes included, past the
 * whitespace it opens with (`trimStart`), so a quote's marker opening the line keeps it text. It
 * reads up to the line's LF, but on the paragraph's last line four or more columns past its
 * containers' prefixes it stops before the spaces and tabs that end the line, as goldmark trims
 * them. Under four columns it reads the whole line, as the block parser has read it.
 *
 * The judge reads the source's LF view (./line-feeds), as the server's write path reads the text,
 * so an LF alone ends a line. The tree's offsets count into the source remark parsed: the
 * containers are built from the ancestors' offsets converted with the view's `at`, and the line
 * offsets the judge takes count into the view's text. It reads the judged lines and the enclosing
 * containers' opening lines, not a document prefix.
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

/** The cursor after the spaces and tabs at `from`, stopping before the line ending. */
function pastIndent(text: string, from: Cursor, end: number): Cursor {
  let { offset, column } = from;
  while (offset < end && (text[offset] === " " || text[offset] === "\t")) {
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

/** Strip matching containers in order. A missing prefix ends the stripping: the rest of a lazy
 *  continuation is offered to block parsers at that container's parent, not its innermost child. */
function pastContainers(
  text: string,
  line: number,
  end: number,
  containers: readonly Container[]
): Cursor {
  let cursor: Cursor = { offset: line, column: 0 };
  for (const container of containers) {
    const indent = pastIndent(text, cursor, end);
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

/** A list item's content starts after its marker and one to four columns of spacing. A marker
 *  ending its line, or followed by five or more columns, contributes only one spacing column.
 *  mdast's listItem starts at the marker, so its preceding indentation belongs to the width too. */
function listContent(text: string, marker: Cursor, end: number): Cursor {
  let offset = marker.offset + 1;
  if (/[0-9]/.test(text[marker.offset])) {
    while (offset < end && /[0-9]/.test(text[offset])) offset++;
    offset++; // The ordered marker's `.` or `)`.
  }
  const afterMarker = { offset, column: marker.column + offset - marker.offset };
  const indent = pastIndent(text, afterMarker, end);
  const width = indent.column - afterMarker.column;
  const blank = indent.offset === end;
  if (blank || width > 4) {
    return takeIndent(text, afterMarker, 1);
  }
  return indent;
}

/** The containers `ancestors` open around a paragraph, outermost first, each with the prefix Go's
 *  block parser strips from a line inside it. The ancestors' positions are the tree's own offsets. */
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
          childOffset !== undefined && childOffset < lineEnd(text, offset)
            ? atOffset(text, { offset: line, column: 0 }, childOffset)
            : undefined;
        containers.push({ type: "indent", line, width: 4, content });
        break;
      }
      case "listItem":
      case "containerDirective": {
        const line = lineStart(text, offset);
        const end = lineEnd(text, offset);
        const parent = pastContainers(text, line, end, containers);
        const marker = atOffset(text, parent, offset);
        if (node.type === "listItem") {
          const content = listContent(text, marker, end);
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
 *  `from` to `end` in `text`, the line past its containers' prefixes and its indentation. */
function typedOpeningReason(text: string, from: number, end: number): string | undefined {
  // The pattern opens with three colons, so a line that does not can match it nowhere.
  if (!text.startsWith(":::", from)) return undefined;
  const written = text.slice(from, end);
  if (!TYPED_OPENING.test(written)) return undefined;
  return `${JSON.stringify(written)} continues a paragraph, so it is the paragraph's text rather than a typed block: a typed block opens on a line of its own, indented less than four columns past the lines around it; put it in code to write it as text`;
}

/** Go's judge of a paragraph's later lines inside the containers `ancestors` name, built once for
 *  the paragraph, which ends at `paragraphEnd` in `source.text`. It takes a later line's start
 *  offset in `source.text` and gives the reason Go refuses that line, or undefined where Go reads
 *  it as the paragraph's text. `judge` is the refusal of a line's text past the whitespace it
 *  opens with. The three readings come in Go's order: the block parser's first, since a line it
 *  refuses is a block of its own in Go, then the paragraph's typed opening, then the browser's. */
export function laterLineJudge(
  source: LineFeedText,
  ancestors: readonly MarkdownContainer[],
  paragraphEnd: number,
  judge: (line: string) => string | undefined
): (line: number) => string | undefined {
  const { text } = source;
  const containers = containersOf(source, ancestors);
  return (line) => {
    const lineFeed = lineEnd(text, line);
    const cursor = pastContainers(text, line, lineFeed, containers);
    const indent = pastIndent(text, cursor, lineFeed);
    const indented = indent.column - cursor.column >= 4;
    if (!indented) {
      const reason = judge(text.slice(indent.offset, lineFeed));
      if (reason !== undefined) return reason;
    }
    // mdast's paragraph ends past its last line's trailing whitespace; goldmark trims the spaces
    // and tabs that end the paragraph's last line, and those of no other line.
    let end = lineFeed;
    if (paragraphEnd <= lineFeed) {
      end = paragraphEnd;
      while (end > indent.offset && (text[end - 1] === " " || text[end - 1] === "\t")) end--;
    }
    const typed = typedOpeningReason(text, indent.offset, end);
    if (typed !== undefined) return typed;
    // Four or more columns in, which the block parser leaves alone, the browser reading ends where
    // Go's paragraph line does; under four, it reads to the LF, as the block parser read the line.
    return judge(text.slice(line, indented ? end : lineFeed).trimStart());
  };
}
