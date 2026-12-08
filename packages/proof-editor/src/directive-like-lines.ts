/**
 * The Markdown writer's escape of a paragraph line that a reader would refuse as a text directive.
 *
 * Both readers of a stored text refuse a paragraph line that, past the whitespace it opens with,
 * starts with `:`, a character a directive's name can start with (an ASCII letter or digit, `_`
 * or `-`), and holds a `{`: this package's strict parse (`rejectUnsupportedDirectiveSyntax` in
 * ./block-schema.ts) and Go's (`paragraphDirectiveReason` and the unsupported-directive block
 * parser in packages/envoy/internal/dispatch/pmdoc/directive.go). Go reads each line past the
 * markers of the quotes and list items around it, so a quote's later line is read so too.
 *
 * The writer's own rules escape such a colon only in part: mdast-util-directive's escapes a colon
 * before a letter, mdast-util-to-markdown's an underscore, and mdast-util-gfm-table's a colon
 * before a `-` that opens a line. None covers a digit, nor a line that opens with whitespace other
 * than a space or a tab, which the writer writes as it is and both readers trim; and the live
 * editor's text writer (Milkdown's `text` handler) writes a text that ends in whitespace, such as
 * one before a bold word, with no escape at all.
 *
 * So the paragraph writer reads each line it wrote as the readers read it. Where one would be
 * refused, it writes the paragraph again with a backslash before each colon that opens a line of
 * its text, and takes that line, and only that line, from the second writing: a backslash adds no
 * line, so both writings have the same lines. A paragraph no line of which would be refused is
 * written as it always was, so a text that reads back as written keeps its bytes (`10:30`,
 * `ratio 3:2`, a line `:30 min`). A line whose colon a code span or raw HTML wrote keeps its bytes
 * too: no backslash can stand in either.
 */

import { defaultHandlers, type Handle, type Options } from "mdast-util-to-markdown";
import type { Processor } from "unified";

/** Whether the readers refuse `line`, past the whitespace it opens with (`trimStart`): `:`, a
 *  character a directive's name can start with, and a `{` anywhere on it. */
function refusedLine(line: string): boolean {
  const read = line.trimStart();
  return /^:[A-Za-z0-9_-]/.test(read) && read.includes("{");
}

/** A colon before a character a directive's name can start with, past the whitespace that opens
 *  its line: `[^\S\n]` is the whitespace `trimStart` takes, other than the line feed the readers
 *  split lines at. */
const LINE_OPENING_COLON = /(^|\n)([^\S\n]*):(?=[A-Za-z0-9_-])/g;

/** `written`, what the text writer wrote for a text right after `before`, with a backslash before
 *  each colon that opens one of its lines. Its first character opens a line where `before` ends
 *  one. */
function escapeLineOpeningColons(written: string, before: string): string {
  const opensLine = before.endsWith("\n");
  return written.replace(
    LINE_OPENING_COLON,
    (match, lineEnd: string, space: string, offset: number) =>
      offset === 0 && lineEnd === "" && !opensLine ? match : `${lineEnd}${space}\\:`
  );
}

/** mdast-util-to-markdown's paragraph handler, with each line the readers would refuse taken from
 *  a second writing that escapes the colon opening each line of the paragraph's text. The text
 *  handler it wraps for that writing is the one in force, Milkdown's in the live editor. A
 *  paragraph holding no `{` has no line to refuse, and is not split. */
const paragraph: Handle = (node, parent, state, info) => {
  const written = defaultHandlers.paragraph(node, parent, state, info);
  if (!written.includes("{")) return written;
  const lines = written.split("\n");
  if (!lines.some(refusedLine)) return written;
  const text = state.handlers.text;
  state.handlers.text = (child, childParent, childState, childInfo) =>
    escapeLineOpeningColons(text(child, childParent, childState, childInfo), childInfo.before);
  let escaped: string[];
  try {
    escaped = defaultHandlers.paragraph(node, parent, state, info).split("\n");
  } finally {
    state.handlers.text = text;
  }
  return lines.map((line, index) => (refusedLine(line) ? escaped[index] : line)).join("\n");
};

const toMarkdownExtension: Options = { handlers: { paragraph } };

/** unified plugin: the escape, as an extension of the processor's Markdown writer. It reads
 *  nothing. */
export function remarkEscapeDirectiveLikeLines(this: Processor): void {
  const data = this.data();
  if (!data.toMarkdownExtensions) data.toMarkdownExtensions = [];
  data.toMarkdownExtensions.push(toMarkdownExtension);
}
