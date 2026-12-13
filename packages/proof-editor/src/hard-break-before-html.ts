/**
 * Writes a hard break as the Go renderer writes it, so that both readers read the break back:
 * right before inline HTML a backslash, a line ending, then the HTML, and after a backslash, where
 * the break ends its line, two spaces and a line ending.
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
 * Inline HTML holding a line feed on the line a hard break node opens, whatever text or marks
 * stand before it there, has each later line judged after the line above it as written, as the Go
 * renderer judges it (`writeInlineHTML` in render_html_line.go): without its leading whitespace, it
 * stays where it changes nothing, and goes four columns past the paragraph's content, four in all,
 * where it would change the paragraph. micromark keeps one of those spaces inside the HTML value,
 * which the next write counts toward the four, so repeated saves keep the bytes. A line no text
 * keeps in the paragraph is written as the value holds it. Which HTML stands on such a line is read
 * from the tree's nodes as the writing starts (`rootHandler`). Any other inline HTML is written as
 * the default handler writes it.
 *
 * Text that ends in a backslash right before a break is written with that backslash escaped
 * (`x\\`), and the default's break after it makes `x\\\` and a line ending: the browser's reader
 * reads that back with the break, but Go's reader reads it as text and no break. So after a
 * backslash, where the default writes the break with a line ending, the break writes two spaces in
 * place of its backslash, before plain text as before inline HTML. Both spellings are those of the
 * `hardbreak` case of the Go renderer
 * (packages/envoy/internal/dispatch/pmdoc/render_inline.go).
 *
 * A paragraph's final run of hard breaks, every break after its last other inline node, is written
 * as nothing, as the Go renderer writes it (`childrenAsWritten` in
 * packages/envoy/internal/dispatch/pmdoc/render.go): CommonMark has no spelling of a hard break at
 * the end of a block, where both readers read the default's backslash as text, and Milkdown's
 * commonmark preset drops only the paragraph's last break. A paragraph of hard breaks alone is so
 * written as the empty paragraph, and the node before a final run as at the paragraph's end: a
 * trailing space or backslash escaped, inline HTML judged as the paragraph's last node.
 *
 * The `root` handler takes that run off every paragraph and heading before any block is written
 * (`htmlOnBreakLines`), finding it once per textblock. Every handler is then handed the textblock
 * without that run: remark's defaults and the escape of directive-like lines that wraps them,
 * whose `heading` and `paragraph` handlers ./directive-like-lines.ts installs as extensions of
 * the writer. A `heading` handler here, given as a writer option,
 * would replace that one, since an option's handler wins over an extension's. With a run left in
 * a heading, remark writes one of level 1 or 2 setext, its final break a backslash after the
 * heading's text, which both readers read as text of a paragraph, and one of level 3 to 6 with a
 * space at its end for the break. A heading of hard breaks alone is so written as the empty
 * heading. A heading of level 1 or 2 that holds a break before another inline node is written
 * setext, its lines as a paragraph's, so the rules above for a break before inline HTML hold in it
 * as in a paragraph. In a heading of level 3 to 6 and in a table cell, both handlers write a break
 * before inline HTML, and the HTML, as the defaults do: the rules above for inline HTML hold only
 * on the lines `htmlOnBreakLines` finds, a set the Go renderer defines the same way. Where a line
 * ending cannot stand (a table cell, an ATX heading), the default writes a space for the break,
 * and no two spaces replace it.
 *
 * Writer only: a parse runs no handler.
 * `./markdown-writer-options` hands both of the Proof editor's writers `hardBreakHandlers`, which
 * holds both and the `root` handler, which writes as the default does after its walk of the tree.
 * The `root` handler also installs the judgement of `./html-first-line` over the writer's
 * `paragraph` and `heading` handlers (`firstLineHtml`), which keeps inline HTML that opens a
 * textblock's first line from opening a block of HTML.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { firstLineJudge } from "./html-first-line.js";
import { TYPED_OPENING } from "./paragraph-lines.js";
import { applyParseRemarkPlugins } from "./remark-plugins.js";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
type Parent = NonNullable<Parameters<Handle>[1]>;
type Phrasing = Parent["children"][number];
type Break = Parameters<typeof defaultHandlers.break>[0];
type Html = Parameters<typeof defaultHandlers.html>[0];
type Root = Parameters<typeof defaultHandlers.root>[0];

/** CommonMark opens no block on a line indented four columns past its container's content, and
 *  the indented code such a line would be cannot interrupt a paragraph. */
const PAST_ANY_BLOCK = "    ";

// Where a block of HTML opens at the start of the line inline HTML opens after a hard break:
// micromark's start conditions of types 1 to 6, as its html-flow reads them with its name lists,
// and the conditions on which goldmark's block parser (parser/html_block.go of
// github.com/yuin/goldmark v1.8.6), which Go's reader keeps, opens one beyond them. The Go
// renderer asks its reader instead, of the line as it writes it (`indentHTMLLine` in
// packages/envoy/internal/dispatch/pmdoc/render_html_line.go), so a condition missing here writes
// bytes other than Go's, which the tests hold the two to.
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

// goldmark's openings on a line no paragraph continues, which a textblock's first line is, beyond
// those a later line meets (`opensGoldmarkOnlyBlock`): the two regular expressions its block parser
// reads a tag line with (parser/html_block.go:94,96 of v1.8.6), and how it reads their matches
// (html_block.go:128-147). micromark opens none of the blocks they add: it reads a closing tag only
// with its name right after the slash and ended by spaces and `>`.
/** goldmark's allowedBlockTags (html_block.go:13-77), the names its type 6 opens on: micromark's
 *  block-level names and `meta`. */
const GOLDMARK_BLOCK_NAMES = new Set([...htmlBlockNames, "meta"]);
/** A tag's name as goldmark's two regular expressions read it. */
const GOLDMARK_TAG_NAME = "[a-zA-Z]+[a-zA-Z0-9-]*";
/** goldmark's type 6 (htmlBlockType6Regexp) on a closing tag whose slash spaces follow: its name
 *  (group 1), ended by a space, `>` or `/>` and anything after them, or by the line's end. goldmark
 *  opens a block where the name is one of GOLDMARK_BLOCK_NAMES, whatever follows the tag. Go's `.`
 *  takes every character but a line feed. */
const GOLDMARK_SPACED_CLOSING_TAG = new RegExp(
  `^[ ]{0,3}</[ ]+(${GOLDMARK_TAG_NAME})(?:[ ][^\\n]*|>[^\\n]*|/>[^\\n]*|)(?:\\r\\n|\\n)?$`
);
/** goldmark's type 7 (htmlBlockType7Regexp): a line of one tag and nothing but spaces after it, its
 *  slash and the spaces after that (group 1), its name (group 2) and its attributes (group 3). */
const GOLDMARK_COMPLETE_TAG_LINE = new RegExp(
  `^[ ]{0,3}<(/[ ]*)?(${GOLDMARK_TAG_NAME})(${GOLDMARK_ATTRIBUTE}*)[ ]*(?:>|/>)[ ]*(?:\\r\\n|\\n)?$`
);

/** Whether goldmark's block parser alone opens a block of HTML on `html` at the start of a
 *  paragraph's later line, where micromark opens none: a `meta` tag or a self-closing raw tag.
 *  `alone` is whether nothing follows its first line on that line, which only goldmark's type 7
 *  asks. */
function opensGoldmarkOnlyBlock(html: string, alone: boolean): boolean {
  return (
    SELF_CLOSING_RAW_TAG.test(html) ||
    META_BLOCK_START.test(html) ||
    (alone && META_COMPLETE_TAG.test(html.split("\n", 1)[0] ?? ""))
  );
}

/** Whether goldmark's block parser alone opens a block of HTML on `line`, a textblock's first line
 *  from its first node to its end as written, where micromark opens none: where it opens one on a
 *  later line (`opensGoldmarkOnlyBlock`, the line alone), on a closing tag of one of its
 *  block-level names whose slash spaces follow (type 6), and on a line of one complete tag
 *  (type 7). On the type-7 line a block-level name opens type 6; any other name opens type 7 but
 *  `script`, `style` and `pre`, and but a closing tag whose slash no space follows that holds an
 *  attribute. Type 7 cannot interrupt a paragraph (`!ast.IsParagraph(last)`), so no later line
 *  is judged by it. */
function opensGoldmarkOnlyFirstLine(line: string): boolean {
  if (opensGoldmarkOnlyBlock(line, true)) return true;
  const [, closingName] = GOLDMARK_SPACED_CLOSING_TAG.exec(line) ?? [];
  if (closingName !== undefined && GOLDMARK_BLOCK_NAMES.has(closingName.toLowerCase())) return true;
  const [, slash, tagName, attributes] = GOLDMARK_COMPLETE_TAG_LINE.exec(line) ?? [];
  if (tagName === undefined) return false;
  const name = tagName.toLowerCase();
  if (GOLDMARK_BLOCK_NAMES.has(name)) return true;
  const raw = name === "script" || name === "style" || name === "pre";
  return !raw && !(slash === "/" && attributes !== "");
}

/** Whether `html`, at the start of a paragraph's later line, opens a block of HTML of types 1 to 6
 *  in either reader, which ends the paragraph. */
function interruptsParagraph(html: string, alone: boolean): boolean {
  return (
    UNNAMED_BLOCK_START.test(html) ||
    RAW_BLOCK_START.test(html) ||
    NAMED_BLOCK_START.test(html) ||
    opensGoldmarkOnlyBlock(html, alone)
  );
}

/** The index of `node` among `parent`'s children: the top of `state.indexStack`, where
 *  `containerPhrasing` keeps the index of the child it writes, or the index after it, the child
 *  `containerPhrasing` peeks while that top still names the child before, else found by search. */
export function indexIn(
  parent: { readonly children?: readonly unknown[] },
  node: unknown,
  state: State
): number {
  const children = parent.children ?? [];
  const index = state.indexStack[state.indexStack.length - 1] ?? -1;
  return children[index] === node
    ? index
    : children[index + 1] === node
      ? index + 1
      : children.indexOf(node);
}

/**
 * Whether `parent`'s child at `index` is a hard break that the default handler writes with a line
 * ending (a backslash and a line ending), and the child after it is inline HTML on the line a hard
 * break opens in a paragraph outside a table cell or in a heading of level 1 or 2
 * (`breakLineHtml`). Such a break writes its backslash, or its two spaces after a backslash,
 * without the line ending, and the HTML after it opens with the line ending. Both handlers ask it,
 * at one point of the writing (the stack and the unsafe patterns the default reads are the same
 * for two siblings), so they cannot disagree.
 */
function breaksLineBeforeHtml(parent: Parent, index: number, state: State, info: Info): boolean {
  const child = parent.children[index];
  const next = parent.children[index + 1];
  return (
    child?.type === "break" &&
    next?.type === "html" &&
    breakLineHtml.get(state)?.has(next) === true &&
    defaultHandlers.break(child, parent, state, info).endsWith("\n")
  );
}

/** remark-stringify `break` handler: the default, with two spaces for its backslash after a
 *  backslash, and before inline HTML (`breaksLineBeforeHtml`) without the line ending of either
 *  spelling, which it leaves to the HTML. Before any other inline HTML, in a heading of level 3
 *  to 6 or a table cell, it writes the default. */
function breakBeforeHtmlHandler(
  node: Break,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const written = defaultHandlers.break(node, parent, state, info);
  const spelled = written.endsWith("\n") && info.before === "\\" ? "  \n" : written;
  if (parent === undefined) return spelled;
  const index = indexIn(parent, node, state);
  if (parent.children[index + 1]?.type !== "html") return spelled;
  return breaksLineBeforeHtml(parent, index, state, info) ? spelled.slice(0, -1) : written;
}
// A peek reads the first character alone, from which the node before decides its escapes at its
// end. The default's is the one this handler writes, except after a backslash, where this handler
// writes a space: there the peek's backslash is what makes the text before escape its own trailing
// backslash (`x\\`), which is the Go renderer's spelling.
breakBeforeHtmlHandler.peek = defaultHandlers.break;

/** An mdast node, as `htmlOnBreakLines` reads it: a heading's `depth` is its level. The walk sets
 *  each paragraph's and heading's `children`, taking its final run of hard breaks off. */
interface TreeNode {
  readonly type: string;
  readonly depth?: number;
  readonly value?: unknown;
  children?: TreeNode[];
}

/** Each html node of `root` that stands on the line a hard break node opens in a paragraph outside
 *  a table cell or in a heading of level 1 or 2, with no other line ending between the two in the
 *  tree: no line feed in a text (Milkdown writes a soft break as one), in code or in HTML, whatever
 *  remark writes for it. remark writes a heading of level 1 or 2 that holds a break setext, its
 *  lines as a paragraph's, and a heading of level 3 to 6 ATX, on one line
 *  (`formatHeadingAsSetext` in mdast-util-to-markdown), so neither such a heading nor a table cell
 *  holds any. Before it reads a paragraph or heading, the walk takes its final run of breaks off,
 *  setting its `children` to `childrenAsWritten` where Milkdown gave it any, so every handler is
 *  handed the textblock as it is written. No HTML stands after that run, so a heading remark then
 *  writes ATX holds none either. The Go renderer's `htmlOnBreakLines`
 *  (packages/envoy/internal/dispatch/pmdoc/render_html_line.go) is the same definition over Go's
 *  tree; this one reads the editor's tree, where a mark is a parent of what it holds, in one walk.
 */
function htmlOnBreakLines(root: TreeNode): ReadonlySet<TreeNode> {
  const found = new Set<TreeNode>();
  let open = false;
  const phrasing = (node: TreeNode): void => {
    if (node.type === "break") open = true;
    else if (typeof node.value === "string") {
      if (node.type === "html" && open) found.add(node);
      if (/[\n\r]/.test(node.value)) open = false;
    }
    for (const child of node.children ?? []) phrasing(child);
  };
  const flow = (node: TreeNode, inTableCell = false): void => {
    if (node.type !== "paragraph" && node.type !== "heading") {
      for (const child of node.children ?? []) {
        flow(child, inTableCell || node.type === "tableCell");
      }
      return;
    }
    if (node.children !== undefined) node.children = childrenAsWritten(node.children);
    if (inTableCell || (node.type === "heading" && (node.depth ?? 0) >= 3)) return;
    open = false;
    for (const child of node.children ?? []) phrasing(child);
  };
  flow(root);
  return found;
}

/** The html nodes of the tree each writer state writes that stand on the line a hard break node
 *  opens in a paragraph outside a table cell or in a heading of level 1 or 2
 *  (`htmlOnBreakLines`): none where the writing starts below the tree's root. */
const breakLineHtml = new WeakMap<State, ReadonlySet<TreeNode>>();

/** remark-stringify `root` handler: the default, after one walk of the tree (`htmlOnBreakLines`)
 *  that takes each paragraph's and heading's final run of hard breaks off it before any block is
 *  written, and reads which html nodes stand on the line a hard break opens (`breakLineHtml`). It
 *  also installs the judgement of the html nodes that open a textblock's first line over the
 *  writer's `paragraph` and `heading` handlers (`firstLineHtml`). The walk changes the tree it is
 *  handed, which no other reader holds: the live writer hands remark the tree Milkdown's
 *  serializer builds from the document for that one writing, and the headless writer a copy of
 *  such a tree (./without-empty-texts.ts). */
function rootHandler(node: Root, parent: Parent | undefined, state: State, info: Info): string {
  breakLineHtml.set(state, htmlOnBreakLines(node));
  firstLineHtml.install(node, state);
  return defaultHandlers.root(node, parent, state, info);
}

/** Whether nothing follows the first line of the inline HTML at `index` among `parent`'s children,
 *  whose value is `value`, on that line: the value holds a line ending, which ends that line, or
 *  the HTML is the last child of its paragraph or heading, whose final run of breaks the `root`
 *  handler took off (`htmlOnBreakLines`), or the text after it opens with a line ending.
 *  Only HTML on the line a hard break opens is asked about (`breaksLineBeforeHtml`), where a
 *  heading is one of level 1 or 2, written setext, whose underline stands on the next line. The
 *  handler is handed the HTML's own phrasing parent, and the last child of an emphasis, strong,
 *  delete or link has that mark's closing (`*`, `**`, `~~`, `](…)`) after it on its line.
 *  Milkdown's commonmark preset writes a soft line break (`hardbreak` with `isInline`) as the text
 *  "\n", so a soft break after the HTML is such a text, as is a text whose own value opens with a
 *  line feed. Anything else is written on the HTML's line: a hard break after it, for one, writes
 *  its backslash there, in a heading too. */
function firstLineEnds(value: string, parent: Parent, index: number): boolean {
  const next = parent.children[index + 1];
  return (
    value.includes("\n") ||
    (next === undefined
      ? parent.type === "paragraph" || parent.type === "heading"
      : next.type === "text" && next.value.startsWith("\n"))
  );
}

/** Whether `node`, a child of `parent`, writes a line ending: a hard break the default writes with
 *  one, a line feed in a text, in code or in HTML, or a mark holding any of them. */
function writesLineEnding(node: Phrasing, parent: Parent, state: State, info: Info): boolean {
  if (node.type === "break") return defaultHandlers.break(node, parent, state, info).endsWith("\n");
  if ("value" in node && typeof node.value === "string") return /[\n\r]/.test(node.value);
  return (
    "children" in node &&
    (node.children as readonly Phrasing[]).some((child) =>
      writesLineEnding(child, node as Parent, state, info)
    )
  );
}

/** Each html node's writing, by the writer's state, which a writing of its siblings again reads. */
const htmlWritten = new WeakMap<State, WeakMap<Html, string>>();

/**
 * The markdown written before `parent`'s child at `index`, inline HTML on the line a hard break
 * opens whose writing opens with `after`, on that line, as written, or undefined where the line
 * opens before `parent`, as before HTML that a mark around it holds after other text on its line,
 * which the handler is not shown. The siblings from the last one that writes a line ending, whose
 * last is the hard break's, to the HTML are written again, as `containerPhrasing` writes them,
 * from their own start, so that each escape is the one written there; the line is what follows
 * their last line ending. Each sibling is written again for one value at most: a value holding a
 * line feed ends its line.
 */
function lineBefore(
  parent: Parent,
  index: number,
  state: State,
  info: Info,
  after: string
): string | undefined {
  for (let start = index - 1; start >= 0; start--) {
    const child = parent.children[start];
    if (child !== undefined && writesLineEnding(child, parent, state, info)) {
      const siblings = { ...parent, children: parent.children.slice(start, index) } as Parent;
      const written = state.containerPhrasing(siblings, { ...info, before: "\n", after });
      return written.slice(Math.max(written.lastIndexOf("\n"), written.lastIndexOf("\r")) + 1);
    }
  }
  return undefined;
}

/** Whether Go's reader refuses `line`, a later line of a paragraph without its leading spaces and
 *  tabs, as a directive, reading it from the line's start as the browser's reader does
 *  (`paragraphDirectiveReason` in pmdoc's directive.go): a line opening with three colons but `:::`
 *  alone or a typed block's opening, a leaf directive and a text directive. Where no quote's marker
 *  opens the line, that start is the line's own at every indentation; where one does, Go's reader
 *  refuses the line only written unindented, where it could open a block. */
function goReadsAsDirective(line: string): boolean {
  const read = line.trimStart();
  if (read.startsWith(":::")) return read !== ":::" && !TYPED_OPENING.test(read);
  return /^::[A-Za-z0-9_-]/.test(read) || (/^:[A-Za-z0-9_-]/.test(read) && read.includes("{"));
}

/** The engine's own reader: the parse list's syntax extensions (`./remark-plugins`), whose
 *  transforms `parse` runs none of. */
const engineReader = applyParseRemarkPlugins(unified().use(remarkParse), {
  rawHtml: "refuse",
  softBreaks: "space",
  typedBlocks: { mode: "none" },
});

/** The judgement of inline HTML that opens a textblock's first line (`./html-first-line`), over the
 *  engine's own reader and goldmark's first-line rule (`opensGoldmarkOnlyFirstLine`). */
export const firstLineHtml = firstLineJudge(engineReader, opensGoldmarkOnlyFirstLine);

/** Whether the engine reads `line` right after `above` as one more line of the paragraph `above`
 *  continues, neither ending it nor making a heading or a table of the lines above. The two stand
 *  after a lone `|`, a paragraph line no table heads, and the paragraph must hold all three. */
function engineKeepsLine(above: string, line: string): boolean {
  const [paragraph, ...rest] = engineReader.parse(`|\n${above}\n${line}`).children;
  return rest.length === 0 && paragraph?.type === "paragraph" && paragraph.position?.end.line === 3;
}

/** Whether `line`, a later line of an HTML value without its leading whitespace, behind its
 *  containers' prefix with no indentation, changes the paragraph after the line above it as
 *  written (`above`): either reader ends the paragraph there or makes a heading or a table of the
 *  lines above, or Go's reader refuses it there. The engine's own reader is asked
 *  (`engineKeepsLine`); by hand stand only Go's own readings, where goldmark opens a block of HTML
 *  and micromark does not (`opensGoldmarkOnlyBlock`), and where a quote's marker opens the line, a
 *  directive Go's reader refuses written unindented (`goReadsAsDirective`). `above` is undefined
 *  where the handler is not shown all of that line (`lineBefore`): a line the engine reads as a
 *  table's delimiter row under a head row of its own cells, which a delimiter row matches, then
 *  changes the paragraph, whatever stands above it. */
function changesParagraph(line: string, above: string | undefined, quoted: boolean): boolean {
  return (
    opensGoldmarkOnlyBlock(line, true) ||
    (quoted && goReadsAsDirective(line)) ||
    !engineKeepsLine(above ?? "|", line) ||
    (above === undefined &&
      engineReader.parse(`|\n${line}\n${line}`).children.some((block) => block.type === "table"))
  );
}

/** remark-stringify `html` handler. After a hard break that left its line ending to it
 *  (`breaksLineBeforeHtml`), it writes the line ending first, and four spaces before a value that
 *  would open a block of HTML there, a choice that can turn on what follows its first line
 *  (`firstLineEnds`). A value holding a line feed on the line a hard break opens (`breakLineHtml`)
 *  has each later line judged after the line above it as written: the line the HTML starts on
 *  (`lineBefore`), then each later line. A line of whitespace alone, a line Go's reader refuses at
 *  every indentation (a typed block's opening, and where no quote's marker opens the line, a
 *  directive: `goReadsAsDirective`) and every line after either are written as the value holds
 *  them: no text keeps such a value in the paragraph. Any other line loses its leading whitespace,
 *  and goes four columns past the paragraph's content where it would change the paragraph
 *  (`changesParagraph`): four in all, so the one space the browser's reader keeps of them, which
 *  takes at most three off, writes back as the same four. Each container puts its prefix before
 *  the line, as before any line it holds. Every other value is written as the default writes it. */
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
    afterBreak && interruptsParagraph(value, firstLineEnds(value, parent, index))
      ? PAST_ANY_BLOCK
      : "";
  const [first = "", ...later] = value.split("\n");
  let html = value;
  if (later.length > 0 && breakLineHtml.get(state)?.has(node) === true) {
    const quoted = state.stack.includes("blockquote");
    const lines = [first];
    const before = afterBreak ? indent : lineBefore(parent, index, state, info, value.charAt(0));
    let above = before === undefined ? undefined : before + first;
    let held = false;
    for (const line of later) {
      const bare = line.replace(/^[\t ]+/, "");
      held ||= bare === "" || TYPED_OPENING.test(bare) || (!quoted && goReadsAsDirective(bare));
      const written = held
        ? line
        : changesParagraph(bare, above, quoted)
          ? PAST_ANY_BLOCK + bare
          : bare;
      lines.push(written);
      above = written;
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

/** A paragraph's or heading's children as the writer writes them: every child before its final
 *  run of hard breaks, which the `root` handler takes off once before any block is written
 *  (`htmlOnBreakLines`). */
function childrenAsWritten<T extends { readonly type: string }>(children: T[]): T[] {
  let end = children.length;
  while (end > 0 && children[end - 1]?.type === "break") end--;
  return end === children.length ? children : children.slice(0, end);
}

/** The `break` and `html` handlers of a markdown writer, which work only together: before inline
 *  HTML the break leaves its line ending for the HTML to write. The `root` handler finds the HTML
 *  on the lines hard breaks open, takes each paragraph's and heading's final run off first, and
 *  installs the judgement of the HTML that opens a textblock's first line (`firstLineHtml`). */
export const hardBreakHandlers = {
  root: rootHandler,
  break: breakBeforeHtmlHandler,
  html: htmlAfterBreakHandler,
};
