/**
 * Writes a hard break as the Go renderer writes it, so that both readers read the break back:
 * right before inline HTML a backslash, a line ending, then the HTML, and after a backslash two
 * spaces and a line ending.
 *
 * remark-stringify's own break handler writes a backslash and a line ending. Before an `html`
 * node, `containerPhrasing` in mdast-util-to-markdown then replaces that line ending with a space,
 * lest the HTML at the start of its line open a block of HTML. Here the break writes itself
 * without its line ending (`breakBeforeHtmlHandler`) and the HTML opens with the line ending
 * (`htmlAfterBreakHandler`), so `containerPhrasing` finds no line ending to replace.
 *
 * The danger it guards against is real for some HTML: a block of HTML of types 1 to 6 interrupts a
 * paragraph, and Go's reader refuses a block of HTML that either reader opens. The browser's reader
 * (micromark) opens one on a raw tag such as `<script>`, on `<!--`, `<?`, `<!` and a letter,
 * `<![CDATA[`, and on a tag of a block-level name such as `<div>`. Go's reader keeps goldmark's
 * block parser, which opens one in two places more: on `meta`, a block-level name to goldmark
 * alone (on a `meta` tag whose name a tab ends, only where an attribute follows the tab, only
 * spaces stand before its `>`, and only spaces after it on its line, as before a soft line break),
 * and on a self-closing raw tag such as `<script/>`, which micromark reads as a complete tag
 * (type 7). Where either reader opens a block, the HTML goes four spaces past the paragraph's
 * content, where no block opens, so the line stays the paragraph's and the spaces are not its
 * text. HTML on which neither reader opens one, such as `<i>`, stands at the start of its line. A
 * list item or a quote puts its own prefix before the line, as before any line it holds.
 *
 * Each later line of an HTML value is judged after the line above it as written, as the Go
 * renderer judges it (`writeInlineHTML` in render_inline.go): without its leading whitespace, it
 * stays where it changes nothing, and goes four columns past the paragraph's content, four in all,
 * where it would end the paragraph or make a heading or a table of the lines above. micromark keeps
 * one of those spaces inside the HTML value, which the next write counts toward the four, so
 * repeated saves keep the bytes. A line no text keeps in the paragraph is written as the value
 * holds it.
 *
 * Text that ends in a backslash right before a break is written with that backslash escaped
 * (`x\\`), and the default's break after it makes `x\\\` and a line ending: the browser's reader
 * reads that back with the break, but Go's reader reads it as text and no break. So after a
 * backslash the break writes two spaces and a line ending instead, before plain text as before
 * inline HTML. Both spellings are those of the `hardbreak` case of the Go renderer
 * (packages/envoy/internal/dispatch/pmdoc/render_inline.go).
 *
 * Where a line ending cannot stand (a table cell, an ATX heading), the default writes a space for
 * the break, and both handlers write as the defaults do. Writer only: a parse runs no handler.
 * `./lib` and `./lib-headless` spread `hardBreakHandlers`, which holds both, in their markdown
 * writer's `handlers`.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
type Parent = NonNullable<Parameters<Handle>[1]>;
type Break = Parameters<typeof defaultHandlers.break>[0];
type Html = Parameters<typeof defaultHandlers.html>[0];

/** CommonMark opens no block on a line indented four columns past its container's content, and
 *  the indented code such a line would be cannot interrupt a paragraph. */
const PAST_ANY_BLOCK = "    ";

// Where a block of HTML opens at the start of a paragraph's later line: micromark's start
// conditions of types 1 to 6, as its html-flow reads them with its name lists, and the conditions
// on which goldmark's block parser (parser/html_block.go of github.com/yuin/goldmark v1.8.6), which
// Go's reader keeps, opens one beyond them. The Go renderer asks its reader instead, of the line as
// it writes it (`indentHTMLLine` in packages/envoy/internal/dispatch/pmdoc/render_inline.go), so a
// condition missing here writes bytes other than Go's, which the tests hold the two to.
/** Types 2 to 5: a comment, a processing instruction, a declaration, a CDATA section. */
const UNNAMED_BLOCK_START = /^<(?:!--|\?|![A-Za-z]|!\[CDATA\[)/;
/** Type 1: an opening tag of a raw name, ended by a space, a tab, a line ending, `>` or the end. */
const RAW_BLOCK_START = new RegExp(`^<(?:${htmlRawNames.join("|")})(?:[\\t\\n\\r >]|$)`, "i");
/** Type 6: an opening or closing tag of micromark's block-level names, ended so or by `/>`. */
const NAMED_BLOCK_START = new RegExp(
  `^</?(?:${htmlBlockNames.join("|")})(?:[\\t\\n\\r >]|/>|$)`,
  "i"
);
/** goldmark's type 1 on a raw name ended by `/>` (htmlBlockType1OpenRegexp), which micromark
 *  reads as a complete tag. goldmark's raw names are micromark's. */
const SELF_CLOSING_RAW_TAG = new RegExp(`^<(?:${htmlRawNames.join("|")})/>`, "i");
/** goldmark's type 6 on `meta`, which its list of block-level names holds and micromark's does not
 *  (htmlBlockType6Regexp): an opening or closing tag, the name ended by a space, `>`, `/>`, a line
 *  ending or the end. */
const META_BLOCK_START = /^<\/?meta(?:[\n\r >]|\/>|$)/i;
/** goldmark's attributePattern (parser/raw_html.go). */
const GOLDMARK_ATTRIBUTE = `(?:[\\r\\n \\t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[\\r\\n \\t]*=[\\r\\n \\t]*(?:[^"'=<>\`\\x00-\\x20]+|'[^']*'|"[^"]*"))?)`;
/** goldmark's type 7 on an opening `meta` tag, which becomes type 6 there because the name is on
 *  goldmark's list (htmlBlockType7Regexp): its attributes, then ` *` and `>` or `/>`, then nothing
 *  but spaces to the line's end. It decides only where a tab ends the name, which type 6 does not
 *  take; then the tab opens the first attribute, so the tag holds one at least. */
const META_COMPLETE_TAG = new RegExp(`^<meta(?=\\t)${GOLDMARK_ATTRIBUTE}+ *\\/?> *$`, "i");

/** Whether `html`, at the start of a paragraph's later line, opens a block of HTML of types 1 to 6
 *  in either reader, which ends the paragraph. `alone` is whether nothing follows its first line on
 *  that line, which only goldmark's type 7 asks. */
function interruptsParagraph(html: string, alone: boolean): boolean {
  return (
    UNNAMED_BLOCK_START.test(html) ||
    RAW_BLOCK_START.test(html) ||
    NAMED_BLOCK_START.test(html) ||
    SELF_CLOSING_RAW_TAG.test(html) ||
    META_BLOCK_START.test(html) ||
    (alone && META_COMPLETE_TAG.test(html.split("\n", 1)[0] ?? ""))
  );
}

/** The index of `node` among `parent`'s children: the top of `state.indexStack`, where
 *  `containerPhrasing` keeps the index of the child it writes, else found by search. */
function indexIn(parent: Parent, node: Break | Html, state: State): number {
  const index = state.indexStack[state.indexStack.length - 1] ?? -1;
  return parent.children[index] === node
    ? index
    : (parent.children as readonly unknown[]).indexOf(node);
}

/**
 * Whether `parent`'s child at `index` is a hard break that the default handler writes with a line
 * ending (a backslash and a line ending), and the child after it is inline HTML. Such a break
 * writes its backslash, or its two spaces after a backslash, without the line ending, and the HTML
 * after it opens with the line ending. Both handlers ask it, at one point of the writing (the stack
 * and the unsafe patterns the default reads are the same for two siblings), so they cannot
 * disagree.
 */
function breaksLineBeforeHtml(parent: Parent, index: number, state: State, info: Info): boolean {
  const child = parent.children[index];
  return (
    child?.type === "break" &&
    parent.children[index + 1]?.type === "html" &&
    defaultHandlers.break(child, parent, state, info).endsWith("\n")
  );
}

/** remark-stringify `break` handler: the default, with two spaces for its backslash after a
 *  backslash, and before inline HTML (`breaksLineBeforeHtml`) without the line ending of either
 *  spelling, which it leaves to the HTML. */
function breakBeforeHtmlHandler(
  node: Break,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const written = defaultHandlers.break(node, parent, state, info);
  const spelled = written.endsWith("\n") && info.before === "\\" ? "  \n" : written;
  if (
    parent !== undefined &&
    breaksLineBeforeHtml(parent, indexIn(parent, node, state), state, info)
  ) {
    return spelled.slice(0, -1);
  }
  return spelled;
}
// A peek reads the first character alone. The default's is the one this handler writes, except
// after a backslash, where this handler writes a space: there the peek's backslash is what makes
// the text before escape its own trailing backslash (`x\\`), which is the Go renderer's spelling.
breakBeforeHtmlHandler.peek = defaultHandlers.break;

/** The blocks in which a break writes a line ending and whose last child ends its line.
 *  ATX headings reach neither handler's line-ending branch. */
const BLOCK_PARENTS: Readonly<Record<string, true>> = { paragraph: true, heading: true };

/** Whether nothing follows the first line of inline HTML whose value is `value` on that line,
 *  `parent` being the HTML's parent and `next` the node after it there: the value holds a line
 *  ending, which ends that line, or the HTML is the last child of a block (`BLOCK_PARENTS`), or the
 *  text after it opens with a line ending. The handler is handed the HTML's own phrasing parent,
 *  and the last child of an emphasis, strong, delete or link has that mark's closing (`*`, `**`,
 *  `~~`, `](…)`) after it on its line. Milkdown's commonmark preset writes a soft line break
 *  (`hardbreak` with `isInline`) as the text "\n", so a soft break after the HTML is such a text,
 *  as is a text whose own value opens with a line feed. Anything else is written on the HTML's
 *  line: a hard break after it, for one, writes its backslash there. */
function firstLineEnds(
  value: string,
  parent: Parent,
  next: Parent["children"][number] | undefined
): boolean {
  return (
    value.includes("\n") ||
    (next === undefined
      ? BLOCK_PARENTS[parent.type] === true
      : next.type === "text" && next.value.startsWith("\n"))
  );
}

/** A typed block's opening line, which Go's reader refuses on a paragraph's later line however far
 *  in it stands (`paragraphTypedOpening` in packages/envoy/internal/dispatch/pmdoc/directive.go). */
const TYPED_OPENING = /^:::[A-Za-z0-9_-]+\{[^\u2028\u2029]*\}$/;

/** Whether Go's reader refuses `line`, a later line of a paragraph without its leading spaces and
 *  tabs, at every indentation (`paragraphDirectiveReason` in pmdoc's directive.go): a typed block's
 *  opening, and, where no quote's marker opens the line (`quoted`), as the browser's reader reads
 *  it from the line's start, a line opening with three colons but `:::` alone or such an opening,
 *  a leaf directive and a text directive. */
function refusedAtEveryIndentation(line: string, quoted: boolean): boolean {
  if (TYPED_OPENING.test(line)) return true;
  if (quoted) return false;
  const read = line.trimStart();
  if (read.startsWith(":::")) return read !== ":::" && !TYPED_OPENING.test(read);
  return /^::[A-Za-z0-9_-]/.test(read) || (/^:[A-Za-z0-9_-]/.test(read) && read.includes("{"));
}

/** The columns the spaces and tabs opening `line` take, a tab reaching the next multiple of four. */
function indentColumns(line: string): number {
  let columns = 0;
  for (const char of line) {
    if (char === " ") columns++;
    else if (char === "\t") columns += 4 - (columns % 4);
    else break;
  }
  return columns;
}

/** Whether an odd run of backslashes stands right before `line[index]`, which escapes it. */
function escapedAt(line: string, index: number): boolean {
  let backslashes = 0;
  while (line[index - backslashes - 1] === "\\") backslashes++;
  return backslashes % 2 === 1;
}

/** How many cells micromark's GFM table reads in `line` as a table's head row: one opens at the
 *  row's first character but a `|`, and after each `|` no odd run of backslashes escapes where more
 *  than spaces and tabs follow it; none four columns in, where no head row stands (`headerCells` and
 *  `findTableRows` in pmdoc's table.go). */
function headRowCells(line: string): number {
  if (indentColumns(line) > 3) return 0;
  const row = line.replace(/^[\t ]+|[\t ]+$/g, "");
  let cells = 0;
  let open = row.length > 0 && !row.startsWith("|");
  for (let index = 0; index < row.length; index++) {
    const char = row[index];
    if (char === " " || char === "\t") continue;
    if (open) {
      cells++;
      open = false;
    }
    if (char === "|" && !escapedAt(row, index)) open = true;
  }
  return cells;
}

/** How many columns `line` holds read as a table's delimiter row, or 0 where it reads as none:
 *  cells of hyphens with a colon at either end or both and spaces or tabs around them, between
 *  pipes, the first and last optional, and no line of hyphens alone (`tableDelimiterWidth` in
 *  pmdoc's table.go). */
function delimiterRowWidth(line: string): number {
  if (indentColumns(line) > 3 || !/^[\t |:-]*$/.test(line) || /^-*$/.test(line)) return 0;
  const cells = line.split("|");
  if (cells[0]?.trim() === "") cells.shift();
  if (cells.at(-1)?.trim() === "") cells.pop();
  return cells.length > 0 && cells.every((cell) => /^[\t ]*:?-+:?[\t ]*$/.test(cell))
    ? cells.length
    : 0;
}

/** Whether `line`, a later line of an HTML value without its leading whitespace, behind its
 *  containers' prefix with no indentation, ends the paragraph or makes a heading or a table of the
 *  lines above, as micromark-core-commonmark and its GFM table read it after the line above it as
 *  written (`above`): a block quote, an ATX heading (one to six hashes), a nonempty list item (an
 *  ordered one only at 1), a fence (no backtick in a backtick fence's info or meta), a thematic
 *  break, a setext underline, a start of HTML as on the value's first line, and a delimiter row
 *  under a head row of as many cells. `above` gives undefined where the handler is not shown all of
 *  that line (`lineBefore`): a delimiter row then takes the four columns, which keep it in the
 *  paragraph whatever stands above it. */
function changesParagraph(line: string, above: () => string | undefined): boolean {
  if (
    /^(?:>|#{1,6}(?:[\t ]|$)|(?:[-+*]|1[.)])[\t ]+\S)/.test(line) ||
    /^`{3,}[^`]*$/.test(line) ||
    /^~{3,}/.test(line) ||
    /^(?:=+|-+)[\t ]*$/.test(line) ||
    /^(?:(?:\*[\t ]*){3,}|(?:_[\t ]*){3,}|(?:-[\t ]*){3,})$/.test(line) ||
    interruptsParagraph(line, true)
  ) {
    return true;
  }
  const width = delimiterRowWidth(line);
  if (width === 0) return false;
  const head = above();
  return head === undefined || headRowCells(head) === width;
}

/** Each html node's writing, by the writer's state, which a writing of its siblings again reads. */
const htmlWritten = new WeakMap<State, WeakMap<Html, string>>();

/** The markdown written before `parent`'s child at `index` on that child's line, whose writing
 *  opens with `after`, or undefined where the handler is not shown all of it: where the line opens
 *  before `parent`, as before inline HTML that a mark around it holds after other text on its line.
 *  The tracker gives the line's length there, past its containers' prefix (`info.now` and
 *  `info.lineShift`); the children before the child are written again, twice as many each time,
 *  until they write that much, with a line ending right before the child a space, as
 *  `containerPhrasing` writes it before HTML. */
function lineBefore(
  parent: Parent,
  index: number,
  state: State,
  info: Info,
  after: string
): string | undefined {
  const length = info.now.column - 1 - info.lineShift;
  if (length <= 0) return "";
  for (let count = 1; ; count *= 2) {
    const start = Math.max(0, index - count);
    const siblings = { ...parent, children: parent.children.slice(start, index) } as Parent;
    const written = state
      .containerPhrasing(siblings, { ...info, before: "\n", after })
      .replace(/(?:\r?\n|\r)$/, " ");
    if (written.length >= length) return written.slice(-length);
    if (start === 0) return undefined;
  }
}

/** remark-stringify `html` handler. After a hard break that left its line ending to it
 *  (`breaksLineBeforeHtml`), it writes the line ending first, and four spaces before a value that
 *  would open a block of HTML there, a choice that can turn on what follows its first line
 *  (`firstLineEnds`). In phrasing, each later line of the value is judged after the line above it
 *  as written: the line the HTML starts on (`lineBefore`), then each later line. A line of
 *  whitespace alone, a line Go's reader refuses at every indentation
 *  (`refusedAtEveryIndentation`) and every line after either are written as the value holds them:
 *  no text keeps such a value in the paragraph. Any other line loses its leading whitespace, and
 *  goes four columns past the paragraph's content where it would end the paragraph or make a
 *  heading or a table of the lines above (`changesParagraph`): four in all, so the one space the
 *  browser's reader keeps of them, which takes at most three off, writes back as the same four.
 *  Each container puts its prefix before the line, as before any line it holds. */
function htmlAfterBreakHandler(
  node: Html,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const cached = htmlWritten.get(state)?.get(node);
  if (cached !== undefined) return cached;
  const value = defaultHandlers.html(node);
  if (parent === undefined) return value;
  const index = indexIn(parent, node, state);
  const afterBreak = breaksLineBeforeHtml(parent, index - 1, state, info);
  const indent =
    afterBreak &&
    interruptsParagraph(value, firstLineEnds(value, parent, parent.children[index + 1]))
      ? PAST_ANY_BLOCK
      : "";
  const [first = "", ...later] = value.split("\n");
  let html = value;
  if (later.length > 0 && state.stack.includes("phrasing")) {
    const quoted = state.stack.includes("blockquote");
    const lines = [first];
    let above = (): string | undefined => {
      if (afterBreak) return indent + first;
      const before = lineBefore(parent, index, state, info, value.charAt(0));
      return before === undefined ? undefined : before + first;
    };
    let held = false;
    for (const line of later) {
      const bare = line.replace(/^[\t ]+/, "");
      held ||= bare === "" || refusedAtEveryIndentation(bare, quoted);
      const written = held ? line : changesParagraph(bare, above) ? PAST_ANY_BLOCK + bare : bare;
      lines.push(written);
      above = () => written;
    }
    html = lines.join("\n");
  }
  const written = afterBreak ? `\n${indent}${html}` : html;
  let cache = htmlWritten.get(state);
  if (cache === undefined) {
    cache = new WeakMap();
    htmlWritten.set(state, cache);
  }
  cache.set(node, written);
  return written;
}
htmlAfterBreakHandler.peek = defaultHandlers.html.peek;

/** The `break` and `html` handlers of a markdown writer, which work only together: before inline
 *  HTML the break leaves its line ending for the HTML to write. */
export const hardBreakHandlers = { break: breakBeforeHtmlHandler, html: htmlAfterBreakHandler };
