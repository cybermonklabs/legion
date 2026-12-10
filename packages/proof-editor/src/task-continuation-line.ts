/**
 * Go's block-parser reading of the first line under a task checkbox that ends its line.
 * The task-list extension can leave the paragraph's source holding that line's container
 * prefixes. The block parser consumes matching prefixes in order: a quote's marker and optional
 * spacing, a list item's content indentation, a footnote definition's four columns, and up to a
 * typed block's opening indentation. A missing prefix stops the stripping for a lazy continuation.
 * Only spaces and tabs count as indentation; four columns make indented code.
 *
 * The helper reads the source's LF view (./line-feeds), as the server's write path reads the
 * text, so an LF alone ends a line. The tree's offsets count into the source remark parsed:
 * `taskContinuationLine` converts each one it reads with the view's `at`, and every offset after
 * that, its result's among them, counts into the view's text. This helper reads the line under
 * the checkbox, the rest of the checkbox's line and the enclosing containers' opening lines, not
 * a document prefix.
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

/** The line under the checkbox starts here, or the paragraph's first line is the checkbox's.
 *  The task-list extension moves the start past one source character of its first text when
 *  content remains. A start just after `] ` or `]\t` is on the checkbox's line. One just after an
 *  LF is on the next line.
 *  One trailing space or a tab before an LF is a line suffix, so the start moves past that LF.
 *  Before a hard break (two or more trailing spaces), or where no text remains (as before `**b**`),
 *  the start stays at `[`. Only a blank rest of that checkbox's line then leads to the line under it. */
function lineUnderCheckbox(text: string, paragraphStart: number): number | undefined {
  const before = text[paragraphStart - 1];
  if (text[paragraphStart - 2] === "]" && (before === " " || before === "\t")) {
    return undefined;
  }
  if (before === "\n") return paragraphStart;
  let offset = paragraphStart;
  if (text[offset] === "[" && text[offset + 2] === "]") offset += 3;
  while (text[offset] === " " || text[offset] === "\t") offset++;
  return text[offset] === "\n" ? offset + 1 : undefined;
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

/** The first line under a checkbox as Go's block parser reads it, with its offset in
 *  `source.text`. `paragraphStart` and the ancestors' positions are the tree's own offsets.
 *  An undefined result means the paragraph's first line is the checkbox's, which Go reads from
 *  the checkbox rather than its text. An undefined `line` means the next line is indented code.
 *  Other lines keep the strict reader's existing trimStart reading. */
export function taskContinuationLine(
  source: LineFeedText,
  paragraphStart: number,
  ancestors: readonly MarkdownContainer[]
): { readonly offset: number; readonly line: string | undefined } | undefined {
  const { text } = source;
  const start = lineUnderCheckbox(text, source.at(paragraphStart));
  if (start === undefined) return undefined;
  const end = lineEnd(text, start);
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
  const cursor = pastContainers(text, start, end, containers);
  const indent = pastIndent(text, cursor, end);
  return {
    offset: start,
    line: indent.column - cursor.column >= 4 ? undefined : text.slice(indent.offset, end),
  };
}
