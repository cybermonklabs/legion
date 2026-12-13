/**
 * Writes inline code as mdast-util-to-markdown's `inlineCode` handler does, except that a line
 * ending before inline HTML that opens no block of HTML stays a line ending. The upstream handler
 * writes a line ending in code as a space wherever the next line would start with something that
 * could open a block, `<` and a letter among them, so code holding such a line reads back with a
 * space in place of its line ending. A tag that opens a block of HTML of types 1 to 6 ends the
 * paragraph and so the code, and its line ending still becomes a space; any other tag, alone on
 * its line or before more text, continues the paragraph, and every container writes its prefix on
 * the line, so the line ending reads back as the code's. In a table cell each `|` is escaped, as
 * mdast-util-gfm-table's own handler for inline code does, since this handler replaces it. A `|`
 * after an odd run of backslashes has no spelling in a cell's code (./table-code-pipes.ts), so the
 * code ends before it and the `|` is written as text, still under the code's other marks.
 */
import type { Handle, State } from "mdast-util-to-markdown";
import { interruptsParagraph } from "./hard-break-before-html.js";
import { codePipeOffsets } from "./table-code-pipes.js";

const PREFERRED_FENCE = Symbol("preferred inline-code fence");
type FencedState = State & { [PREFERRED_FENCE]?: number };

export function setInlineCodeFenceWidth(state: State, width: number | undefined): void {
  const scoped: FencedState = state;
  scoped[PREFERRED_FENCE] = width;
}

/** The code's value with each line ending that would let its next line open a block written as a
 *  space, as upstream writes it, but before a tag that opens none. */
function codeLines(value: string, state: State): string {
  let written = value;
  for (const pattern of state.unsafe) {
    // Only `atBreak` patterns look at a line's start; each starts its match at the line ending.
    if (!pattern.atBreak) continue;
    const expression = state.compilePattern(pattern);
    for (let match = expression.exec(written); match !== null; match = expression.exec(written)) {
      const lineStart = match.index + 1;
      if (pattern.character === "<") {
        const end = written.indexOf("\n", lineStart);
        const line = written.slice(lineStart, end < 0 ? undefined : end).replace(/^[\t ]+/, "");
        if (!interruptsParagraph(line)) continue;
      }
      // A CR LF is one line ending, which the patterns find by either character.
      const position =
        written.charCodeAt(match.index) === 10 && written.charCodeAt(match.index - 1) === 13
          ? match.index - 1
          : match.index;
      written = `${written.slice(0, position)} ${written.slice(match.index + 1)}`;
    }
  }
  return written;
}

/** A source-preserving write can keep any fence that does not close inside its value. Other
 *  writes use the shortest such run, as mdast-util-to-markdown does, but measuring each run once
 *  avoids rescanning the whole value for every candidate width. */
export function fenceOf(value: string, preferredWidth?: number): string {
  const lengths = new Set<number>();
  for (const run of value.matchAll(/`+/g)) lengths.add(run[0].length);
  if (
    preferredWidth !== undefined &&
    Number.isSafeInteger(preferredWidth) &&
    preferredWidth > 0 &&
    !lengths.has(preferredWidth)
  ) {
    return "`".repeat(preferredWidth);
  }
  let length = 1;
  while (lengths.has(length)) length += 1;
  return "`".repeat(length);
}

function writtenCode(code: string, state: State): string {
  let value = code;
  const scoped: FencedState = state;
  const sequence = fenceOf(value, scoped[PREFERRED_FENCE]);
  // Code that is not only spaces and line endings, opening and ending with one or opening or
  // ending with a backtick, is padded with a space on each side, which the reader strips.
  if (
    /[^ \r\n]/.test(value) &&
    ((/^[ \r\n]/.test(value) && /[ \r\n]$/.test(value)) || /^`|`$/.test(value))
  ) {
    value = ` ${value} `;
  }
  return sequence + codeLines(value, state) + sequence;
}

const inlineCode: Handle = (node, _parent, state) => {
  const value: string = node.value || "";
  if (!state.stack.includes("tableCell")) return writtenCode(value, state);
  const cellCode = (code: string) => writtenCode(code, state).replace(/\|/g, "\\$&");
  const pipes = codePipeOffsets(value);
  if (pipes === undefined) return cellCode(value);
  let written = "";
  let from = 0;
  for (const pipe of pipes) {
    if (pipe > from) written += cellCode(value.slice(from, pipe));
    written += "\\|";
    from = pipe + 1;
  }
  return from < value.length ? written + cellCode(value.slice(from)) : written;
};

export const codeSpanHandlers = { inlineCode };
