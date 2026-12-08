/**
 * Go's block-parser reading of the first line under a task checkbox that ends its line.
 * The task-list extension moves the paragraph's offset past one character after `]`, or leaves it
 * at the checkbox's `[` where no text follows the checkbox on its line (trailing spaces there read
 * as a hard break), so the paragraph's source keeps the next line's container prefixes. Unlike the
 * ordinary paragraph reading, the block parser consumes those prefixes, then accepts only spaces
 * and tabs as indentation. This helper reads that line, the rest of the checkbox's line and the
 * enclosing containers' opening lines, not a document prefix.
 */

interface MarkdownContainer {
  readonly type: string;
  readonly children?: readonly MarkdownContainer[];
  readonly position?: { readonly start?: { readonly offset?: number } };
}

/** A source position in a line, with a zero-based, tab-expanded column. A partially consumed tab
 *  stays at its source offset until the cursor has consumed all its columns. */
interface Cursor {
  readonly offset: number;
  readonly column: number;
}

interface Container {
  readonly type: "blockquote" | "listItem" | "footnoteDefinition" | "containerDirective";
  readonly line: number;
  readonly width: number;
  readonly content?: Cursor;
}

function nextColumn(char: string, column: number): number {
  return char === "\t" ? column + 4 - (column % 4) : column + 1;
}

/** The cursor after the spaces and tabs at `from`, stopping before the line ending. */
function pastIndent(source: string, from: Cursor, end: number): Cursor {
  let { offset, column } = from;
  while (offset < end && (source[offset] === " " || source[offset] === "\t")) {
    column = nextColumn(source[offset], column);
    offset++;
  }
  return { offset, column };
}

/** Consume `width` columns of known indentation, retaining any unconsumed columns of a tab. */
function takeIndent(source: string, from: Cursor, width: number): Cursor {
  let { offset, column } = from;
  const target = column + width;
  while (column < target) {
    const next = nextColumn(source[offset], column);
    if (next > target) return { offset, column: target };
    column = next;
    offset++;
  }
  return { offset, column };
}

/** Advance to a source offset on this line, expanding tabs from the current column. */
function atOffset(source: string, from: Cursor, target: number): Cursor {
  let { offset, column } = from;
  while (offset < target) {
    column = nextColumn(source[offset], column);
    offset++;
  }
  return { offset, column };
}

/** Strip matching containers in order. A missing prefix ends the stripping: the rest of a lazy
 *  continuation is offered to block parsers at that container's parent, not its innermost child. */
function pastContainers(
  source: string,
  line: number,
  end: number,
  containers: readonly Container[]
): Cursor {
  let cursor: Cursor = { offset: line, column: 0 };
  for (const container of containers) {
    if (container.line === line && container.content) {
      cursor = container.content;
      continue;
    }
    const indent = pastIndent(source, cursor, end);
    const width = indent.column - cursor.column;
    if (container.type === "blockquote") {
      if (width > 3 || source[indent.offset] !== ">") break;
      cursor = { offset: indent.offset + 1, column: indent.column + 1 };
      if (source[cursor.offset] === " " || source[cursor.offset] === "\t") {
        cursor = takeIndent(source, cursor, 1);
      }
    } else if (container.type === "containerDirective") {
      // A typed block strips up to its opener's own indentation from each content line.
      cursor = takeIndent(source, cursor, Math.min(width, container.width));
    } else {
      if (width < container.width) break;
      cursor = takeIndent(source, cursor, container.width);
    }
  }
  return cursor;
}

function lineEnd(source: string, offset: number): number {
  const end = source.indexOf("\n", offset);
  return end === -1 ? source.length : end;
}

/** Where the line under the checkbox starts, or undefined where the rest of the checkbox's line
 *  holds the paragraph's text. A paragraph starting past an LF starts that line. One starting on
 *  the checkbox's line, at its `[` or past the CR of CRLF, moves to the next line only where the
 *  rest of its line is blank: past the checkbox, if the paragraph starts at it, only spaces and
 *  tabs, and a CR before the LF. */
function lineUnderCheckbox(source: string, paragraphStart: number): number | undefined {
  if (source[paragraphStart - 1] === "\n") return paragraphStart;
  let offset = paragraphStart;
  if (source[offset] === "[" && source[offset + 2] === "]") offset += 3;
  while (source[offset] === " " || source[offset] === "\t") offset++;
  // The extension skips just one source character of CRLF. Goldmark splits lines at LF, so a
  // lone CR opens no new block-parser line; an LF left after a CR still ends the checkbox's line.
  if (source[offset] === "\r") offset++;
  return source[offset] === "\n" ? offset + 1 : undefined;
}

/** A list item's content starts after its marker and one to four columns of spacing. A marker
 *  ending its line, or followed by five or more columns, contributes only one spacing column.
 *  mdast's listItem starts at the marker, so its preceding indentation belongs to the width too. */
function listContent(source: string, marker: Cursor, end: number): Cursor {
  let offset = marker.offset + 1;
  if (/[0-9]/.test(source[marker.offset])) {
    while (offset < end && /[0-9]/.test(source[offset])) offset++;
    offset++; // The ordered marker's `.` or `)`.
  }
  const afterMarker = { offset, column: marker.column + offset - marker.offset };
  const indent = pastIndent(source, afterMarker, end);
  const width = indent.column - afterMarker.column;
  const blank = indent.offset === end || source[indent.offset] === "\r";
  if (blank || width > 4) {
    return takeIndent(source, afterMarker, 1);
  }
  return indent;
}

/** The line under the checkbox, past containers and fewer than four columns of indentation, if
 *  it starts with `:`. Other lines keep the strict reader's existing trimStart reading. */
export function taskContinuationDirectiveLine(
  source: string,
  paragraphStart: number,
  ancestors: readonly MarkdownContainer[]
): string | undefined {
  const start = lineUnderCheckbox(source, paragraphStart);
  if (start === undefined) return undefined;
  const end = lineEnd(source, start);
  const containers: Container[] = [];
  for (const node of ancestors) {
    const offset = node.position?.start?.offset;
    if (
      offset === undefined ||
      (node.type !== "blockquote" &&
        node.type !== "listItem" &&
        node.type !== "footnoteDefinition" &&
        node.type !== "containerDirective")
    ) {
      continue;
    }
    const line = offset === 0 ? 0 : source.lastIndexOf("\n", offset - 1) + 1;
    if (node.type === "blockquote") {
      containers.push({ type: node.type, line, width: 0 });
    } else if (node.type === "footnoteDefinition") {
      // The definition's opener consumes its label and all spaces or tabs before its first
      // child (pmdoc footnoteDefinitionParser). Continuation lines consume four columns instead.
      const childOffset = node.children?.[0]?.position?.start?.offset;
      const content =
        childOffset !== undefined && childOffset < lineEnd(source, offset)
          ? atOffset(source, { offset: line, column: 0 }, childOffset)
          : undefined;
      containers.push({ type: node.type, line, width: 4, content });
    } else {
      const end = lineEnd(source, offset);
      const parent = pastContainers(source, line, end, containers);
      const marker = atOffset(source, parent, offset);
      const content = node.type === "listItem" ? listContent(source, marker, end) : undefined;
      containers.push({
        type: node.type,
        line,
        width: (content ?? marker).column - parent.column,
        content,
      });
    }
  }
  const cursor = pastContainers(source, start, end, containers);
  const indent = pastIndent(source, cursor, end);
  if (indent.column - cursor.column >= 4 || source[indent.offset] !== ":") return undefined;
  return source.slice(indent.offset, end).replace(/\r$/, "");
}
