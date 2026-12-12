/**
 * The Markdown writer's escape of a line that a reader would refuse as a directive.
 *
 * Both readers of a stored text refuse a paragraph line that, past the whitespace it opens with,
 * reads as a directive other than a typed block's opening: `:`, a character a directive's name
 * can start with (an ASCII letter or digit, `_` or `-`) and a `{` anywhere on the line, a leaf
 * directive (`::name`), or three colons that open no typed block. They are this package's strict
 * parse and Go's (`browserLineReason` and the unsupported-directive block parser in
 * packages/envoy/internal/dispatch/pmdoc/directive.go). The strict parse's refusal of a line,
 * `unsupportedDirectiveReason` in ./block-schema.ts (a copy of the fork's), holds this package's
 * one reading of that grammar, and the writer asks it of each line it wrote, so both read one
 * grammar. Both readers read a paragraph's later line past the markers of the quotes and list
 * items around it and up to three spaces, the strict parse through ./paragraph-lines, and
 * Go's block parser reads a setext heading's lines that way too; the writer's `blockParserRead`
 * serves both.
 *
 * The writer's own rules escape such a colon only in part: mdast-util-directive's escapes a colon
 * before a letter, and one before a colon at a line's start past spaces and tabs,
 * mdast-util-to-markdown's an underscore, and mdast-util-gfm-table's a colon before a `-` at a
 * line's start. None covers a digit, nor a line that opens with whitespace other than a space or
 * a tab, which the writer writes as it is and both readers trim; and the live editor's text
 * writer (Milkdown's `text` handler) writes a text that ends in whitespace, such as one before a
 * bold word, with no escape at all. An unsafe pattern of the writer could not cover them: it reads
 * one text node and the character after it, never a `{` that a later node writes on the line.
 *
 * So the paragraph and heading writers read each line they wrote as the readers read it. Where
 * one would be refused, the block is written again with a backslash before each colon that opens
 * a line of its text, and that line, and only that line, is taken from the second writing: a
 * backslash adds no line, so both writings have the same lines. A block no line of which would be
 * refused is written as it always was, so a text that reads back as written keeps its bytes
 * (`10:30`, `ratio 3:2`, a line `:30 min`). A line whose colon a code span or raw HTML wrote keeps
 * its bytes too: no backslash can stand in either.
 */

import { defaultHandlers, type Handle, type Options, type State } from "mdast-util-to-markdown";
import type { Processor } from "unified";
import { unsupportedDirectiveReason } from "./block-schema.js";

/** Whether the readers refuse a paragraph line whose text, past the whitespace it opens with, is
 *  `read`: the strict parse's refusal of it, as a line that stands inside no container directive,
 *  where a typed block's opening reads as text (the nesting bound, ./typed-directive-nesting, is
 *  no part of this refusal). */
function readsAsDirective(read: string): boolean {
  return unsupportedDirectiveReason(read) !== undefined;
}

/** What Go's block parser reads of a line as the writer wrote it, without the markers of the
 *  blocks around it: the line past up to three spaces. */
function blockParserRead(line: string): string {
  return line.replace(/^ {0,3}/, "");
}

/** The block a paragraph or a heading stands in, as far as a task item's checkbox is read off it:
 *  mdast-util-gfm-task-list-item writes the checkbox before an item's first child where it is a
 *  paragraph and the item's `checked` is a boolean. */
interface BlockParent {
  readonly type: string;
  readonly checked?: boolean | null;
  readonly children: readonly unknown[];
}

/** Which lines of `paragraph`, written as `lines`, a reader refuses. The first line, and every
 *  line outside a quote, both readers read past all of the whitespace it opens with
 *  (`trimStart`); a later line inside a quote, whose marker keeps it text read from its start,
 *  both read past that marker and up to three spaces (`blockParserRead`). Both read a task item's
 *  first line from its checkbox, where it opens no directive. */
function refusedParagraphLines(
  lines: readonly string[],
  state: State,
  paragraph: unknown,
  parent: BlockParent | undefined
): boolean[] {
  const quoted = state.stack.includes("blockquote");
  const opensWithCheckbox =
    parent?.type === "listItem" &&
    typeof parent.checked === "boolean" &&
    parent.children[0] === paragraph;
  return lines.map(
    (line, index) =>
      !(index === 0 && opensWithCheckbox) &&
      readsAsDirective(index > 0 && quoted ? blockParserRead(line) : line.trimStart())
  );
}

/** Which lines of a heading, written as `lines`, a reader refuses: only Go's block parser reads a
 *  heading's lines, which open a setext heading's lines and an ATX heading's `#`. */
function refusedHeadingLines(lines: readonly string[]): boolean[] {
  return lines.map((line) => readsAsDirective(blockParserRead(line)));
}

/** A colon past the whitespace that opens its line: `[^\S\n]` is the whitespace `trimStart`
 *  takes, other than the line feed the readers split lines at. The second writing escapes each
 *  such colon, and only a line the readers refuse is taken from it, so which colons open a
 *  directive is decided once, by `readsAsDirective`. */
const LINE_OPENING_COLON = /(^|\n)([^\S\n]*):/g;

/** `written`, what the text writer wrote for a text right after `before`, with a backslash before
 *  each colon that opens one of its lines. Its first character opens a line where `before` ends
 *  one. */
function escapeLineOpeningColons(written: string, before: string): string {
  const opensLine = before.endsWith("\n");
  return written.replace(LINE_OPENING_COLON, (match, lineEnd: string, space: string) =>
    lineEnd === "" && !opensLine ? match : `${lineEnd}${space}\\:`
  );
}

/** `handle`, mdast-util-to-markdown's own handler of a block of text, with each line a reader
 *  would refuse (`refused`) taken from a second writing that escapes the colon opening each line
 *  of the block's text. The text handler it wraps for that writing is the one in force, Milkdown's
 *  in the live editor. A block holding no colon has no line to refuse, and is not split. */
function escapingRefusedLines(
  handle: Handle,
  refused: (
    lines: readonly string[],
    state: State,
    node: unknown,
    parent: BlockParent | undefined
  ) => boolean[]
): Handle {
  return (node, parent, state, info) => {
    const written = handle(node, parent, state, info);
    if (!written.includes(":")) return written;
    const lines = written.split("\n");
    const refusals = refused(lines, state, node, parent);
    if (!refusals.includes(true)) return written;
    const text = state.handlers.text;
    state.handlers.text = (child, childParent, childState, childInfo) =>
      escapeLineOpeningColons(text(child, childParent, childState, childInfo), childInfo.before);
    let escaped: string[];
    try {
      escaped = handle(node, parent, state, info).split("\n");
    } finally {
      state.handlers.text = text;
    }
    return lines.map((line, index) => (refusals[index] ? escaped[index] : line)).join("\n");
  };
}

const toMarkdownExtension: Options = {
  handlers: {
    heading: escapingRefusedLines(defaultHandlers.heading, refusedHeadingLines),
    paragraph: escapingRefusedLines(defaultHandlers.paragraph, refusedParagraphLines),
  },
};

/** unified plugin: the escape, as an extension of the processor's Markdown writer. It reads
 *  nothing. */
export function remarkEscapeDirectiveLikeLines(this: Processor): void {
  const data = this.data();
  if (!data.toMarkdownExtensions) data.toMarkdownExtensions = [];
  data.toMarkdownExtensions.push(toMarkdownExtension);
}
