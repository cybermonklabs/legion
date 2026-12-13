/**
 * Writes a hard break right before inline HTML so that the engine reads the break back: a
 * backslash, a line ending, then the HTML.
 *
 * remark-stringify's own break handler writes a backslash and a line ending. Before an `html`
 * node, `containerPhrasing` in mdast-util-to-markdown then replaces that line ending with a space,
 * lest the HTML at the start of its line open a block of HTML. Here the break writes itself
 * without its line ending (`breakBeforeHtmlHandler`) and the HTML opens with the line ending
 * (`htmlAfterBreakHandler`), so `containerPhrasing` finds no line ending to replace.
 *
 * The danger it guards against is real for some HTML: a block of HTML of types 1 to 6 interrupts a
 * paragraph. The engine opens one on a raw tag such as `<script>`, on `<!--`, `<?`, `<!` and a
 * letter, `<![CDATA[`, and on a tag of a block-level name such as `<div>`. There the HTML goes
 * four spaces past the paragraph's content, where no block opens, so the line stays the
 * paragraph's and the spaces are not its text. The server builds before the one engine opened one
 * in two places more, on a `meta` tag and on a self-closing tag of a raw name such as `<script/>`
 * (`olderBuildOpensBlock`), and refused the paragraph: the HTML goes four spaces in there too, so a
 * build of a rollout or a rollback reads what this writer saved. HTML on which no block opens, such
 * as `<i>`, stands at the start of its line. A list item or a quote puts its own prefix before the
 * line, as before any line it holds.
 *
 * Inline HTML holding a line feed on the line a hard break node opens, whatever text or marks
 * stand before it there, has each later line judged after the line above it as written: without
 * its leading whitespace, it stays where it changes nothing. Where it would change the paragraph,
 * a line in a list item or a quote is written lazily, without the containers' prefix, where the
 * engine reads it so as the paragraph's next line, and it reads back as the value holds it. Any
 * other such line goes four columns past the paragraph's content, four in all; the engine keeps
 * one of those spaces inside the HTML value, which the next write counts toward the four, so
 * repeated saves keep the bytes. A line no text keeps in the paragraph is written as the value
 * holds it. Where the HTML's second line is a table's delimiter row whose cells match the line
 * above as written, the `|` of each text on that line is escaped instead, where that leaves the
 * line one the delimiter row matches no longer, so the row stands bare and reads back as the value
 * holds it (`escapeHeadRowPipes`). Which HTML stands on such a line is read from the tree's nodes
 * as the writing starts (`rootHandler`). Any other inline HTML is written as the default handler
 * writes it.
 *
 * A heading of level 1 or 2 that holds a break is written setext, its lines as a paragraph's, so
 * the rules above hold in it as in a paragraph. In a heading of level 3 to 6 and in a table cell,
 * both handlers write a break before inline HTML, and the HTML, as the defaults do: the rules above
 * for inline HTML hold only on the lines `htmlOnBreakLines` finds. Where a line ending cannot stand
 * (a table cell, an ATX heading), the default writes a space for the break.
 * Writer only: a parse runs no handler.
 * `./lib-headless` spreads `hardBreakHandlers(readSyntax)`, which holds both and a `root` handler
 * that writes as the default does, in its markdown writer's `handlers`, given its own engine's
 * syntax read without the typed-block step, which the live editor's writer is as well (`./lib`).
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";
import { unsupportedDirectiveReason } from "./block-schema.js";
import { TYPED_OPENING } from "./paragraph-lines.js";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
export type Parent = NonNullable<Parameters<Handle>[1]>;
export type Phrasing = Parent["children"][number];
type Break = Parameters<typeof defaultHandlers.break>[0];
type Html = Parameters<typeof defaultHandlers.html>[0];
type Root = Parameters<typeof defaultHandlers.root>[0];

/** CommonMark opens no block on a line indented four columns past its container's content, and
 *  the indented code such a line would be cannot interrupt a paragraph. */
const PAST_ANY_BLOCK = "    ";

/** The columns the reader takes off a paragraph's later line before its text. */
const READ_OFF = "   ";

// Where a block of HTML opens at the start of the line inline HTML opens after a hard break:
// micromark's start conditions of types 1 to 6, as its html-flow reads them with its name lists.
/** Types 2 to 5: a comment, a processing instruction, a declaration, a CDATA section. */
const UNNAMED_BLOCK_START = /^<(?:!--|\?|![A-Za-z]|!\[CDATA\[)/;
/** Type 1: an opening tag of a raw name, ended by a space, a tab, a line ending, `>` or the end. */
const RAW_BLOCK_START = new RegExp(`^<(?:${htmlRawNames.join("|")})(?:[\\t\\n\\r >]|$)`, "i");
/** Type 6: an opening or closing tag of micromark's block-level names, ended so or by `/>`. */
const NAMED_BLOCK_START = new RegExp(
  `^</?(?:${htmlBlockNames.join("|")})(?:[\\t\\n\\r >]|/>|$)`,
  "i"
);

/** Whether `html`, at the start of a paragraph's later line, opens a block of HTML of types 1 to 6,
 *  which ends the paragraph. */
export function interruptsParagraph(html: string): boolean {
  return (
    UNNAMED_BLOCK_START.test(html) || RAW_BLOCK_START.test(html) || NAMED_BLOCK_START.test(html)
  );
}

// The server builds before the one engine read stored Markdown with goldmark, whose block parser
// (parser/html_block.go of github.com/yuin/goldmark v1.8.6) opens a block of HTML in two places
// micromark does not. A rollout or a rollback runs such a build on the documents this writer saves,
// which refuses a block of HTML in a paragraph, so the writer keeps HTML off the start of its line
// there too. No reader of this package reads with these conditions.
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

/** Whether a server build before the one engine opens a block of HTML on `html` at the start of a
 *  paragraph's later line where the engine opens none: a `meta` tag or a self-closing raw tag.
 *  `alone` is whether nothing follows its first line on that line, which only goldmark's type 7
 *  asks. */
function olderBuildOpensBlock(html: string, alone: boolean): boolean {
  return (
    SELF_CLOSING_RAW_TAG.test(html) ||
    META_BLOCK_START.test(html) ||
    (alone && META_COMPLETE_TAG.test(html.split("\n", 1)[0] ?? ""))
  );
}

/** Whether nothing follows the first line of `value`, inline HTML that `parent` holds before
 *  `next`, on that line: the value holds a line feed, or it is the last child of a paragraph or a
 *  heading, or a text after it opens with a line feed. Milkdown's commonmark preset writes a soft
 *  line break as the text "\n". The last child of a mark has that mark's closing after it on its
 *  line, and a hard break after it writes its backslash there. */
function firstLineEnds(value: string, parent: Parent, next: Phrasing | undefined): boolean {
  return (
    value.includes("\n") ||
    (next === undefined
      ? parent.type === "paragraph" || parent.type === "heading"
      : next.type === "text" && next.value.startsWith("\n"))
  );
}

/** The index of `node` among `parent`'s children: the top of `state.indexStack`, where
 *  `containerPhrasing` keeps the index of the child it writes, or the one after it, which it writes
 *  first for the character after that child (a handler without a peek, as the text handler is),
 *  else found by search, -1 where `parent` does not hold it. A search for each sibling a peek
 *  writes would cost the square of the number of children. */
export function indexIn(parent: Parent, node: Phrasing, state: State): number {
  const index = state.indexStack[state.indexStack.length - 1] ?? -1;
  if (parent.children[index] === node) return index;
  if (parent.children[index + 1] === node) return index + 1;
  return (parent.children as readonly unknown[]).indexOf(node);
}

/**
 * Whether `parent`'s child at `index` is a hard break that the default handler writes with a line
 * ending (a backslash and a line ending), and the child after it is inline HTML on the line a hard
 * break opens in a paragraph outside a table cell or in a heading of level 1 or 2
 * (`breakLineHtml`). Such a break writes its backslash without the line ending, and the HTML after
 * it opens with the line ending. Both handlers ask it, at one point of the writing (the stack and
 * the unsafe patterns the default reads are the same for two siblings), so they cannot disagree.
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

/** `written`, a text's writing, with a backslash before each `|` that no odd run of backslashes
 *  escapes already. */
function escapePipes(written: string): string {
  return written.replace(/(\\*)\|/g, (match, slashes: string) =>
    slashes.length % 2 === 0 ? `${slashes}\\|` : match
  );
}

/** The text nodes each writer state writes with their `|` escaped (`escapeHeadRowPipes`), and the
 *  hard breaks it has judged so: a writing of the siblings around a break writes it again. */
const escapedPipes = new WeakMap<State, { texts: Set<Phrasing>; judged: Set<Phrasing> }>();

/** Each text node at any depth under `nodes` that holds a `|`. */
function textsWithPipes(nodes: readonly Phrasing[]): Phrasing[] {
  return nodes.flatMap((node) => {
    if (node.type === "text") return node.value.includes("|") ? [node] : [];
    return "children" in node ? textsWithPipes(node.children as readonly Phrasing[]) : [];
  });
}

/**
 * Decides, at the hard break at `index` of `parent`, whether the texts on the line it opens are
 * written with their `|` escaped: where inline HTML after them on that line (`breakLineHtml`)
 * holds a line feed and its second line, without its leading whitespace, would make a table of
 * that line as written (`changesParagraph`), and the line with those pipes escaped holds cells the
 * delimiter row matches no longer. The HTML's handler then reads that line as written escaped and
 * leaves the row bare. A `|` in code or in the HTML takes no escape, so where only such pipes
 * divide the line's cells the texts stay as they are and the row goes four columns in.
 */
function escapeHeadRowPipes(
  readSyntax: ReadSyntax,
  parent: Parent,
  index: number,
  state: State,
  info: Info
): void {
  const escaping = escapedPipes.get(state);
  const node = parent.children[index];
  if (escaping === undefined || node === undefined || escaping.judged.has(node)) return;
  escaping.judged.add(node);
  const lineHtml = breakLineHtml.get(state);
  let end = index + 1;
  for (; end < parent.children.length; end++) {
    const child = parent.children[end];
    if (child === undefined || (child.type === "html" && lineHtml?.has(child) === true)) break;
    if (writesLineEnding(child, parent, state, info)) return;
  }
  const html = parent.children[end];
  if (html?.type !== "html" || end === index + 1) return;
  const [first = "", second] = defaultHandlers.html(html).split("\n");
  const texts = textsWithPipes(parent.children.slice(index + 1, end));
  if (second === undefined || texts.length === 0) return;
  const quoted = state.stack.includes("blockquote");
  // The HTML's handler writes a line as the value holds it, or three columns further in where
  // spaces or tabs lead it, without asking whether it changes the paragraph.
  const bare = second.replace(/^[\t ]+/, "");
  const ownWhitespace = bare !== second;
  const held = bare === "" || TYPED_OPENING.test(bare) || (!quoted && refusedAsDirective(bare));
  if (held || ownWhitespace) return;
  const siblings = { ...parent, children: parent.children.slice(index + 1, end) } as Parent;
  const lineAbove = (): string => {
    const written = state.containerPhrasing(siblings, {
      ...info,
      before: "\n",
      after: first.charAt(0),
    });
    return (
      written.slice(Math.max(written.lastIndexOf("\n"), written.lastIndexOf("\r")) + 1) + first
    );
  };
  if (!changesParagraph(readSyntax, bare, lineAbove(), quoted)) return;
  for (const text of texts) escaping.texts.add(text);
  if (changesParagraph(readSyntax, bare, lineAbove(), quoted)) {
    for (const text of texts) escaping.texts.delete(text);
  }
}

/** remark-stringify `break` handler: the default, and before inline HTML (`breaksLineBeforeHtml`)
 *  without its line ending, which it leaves to the HTML. Before any other inline HTML, in a heading
 *  of level 3 to 6 or a table cell, it writes the default. A break written with its line ending
 *  first decides whether the texts on the line it opens escape their pipes (`escapeHeadRowPipes`).
 */
function breakBeforeHtmlHandler(readSyntax: ReadSyntax) {
  const handler = (node: Break, parent: Parent | undefined, state: State, info: Info): string => {
    const written = defaultHandlers.break(node, parent, state, info);
    if (parent === undefined) return written;
    const index = indexIn(parent, node, state);
    if (written.endsWith("\n")) escapeHeadRowPipes(readSyntax, parent, index, state, info);
    return breaksLineBeforeHtml(parent, index, state, info) ? written.slice(0, -1) : written;
  };
  // A peek reads the first character alone, which is the default's.
  handler.peek = defaultHandlers.break;
  return handler;
}

/** An mdast node, as `htmlOnBreakLines` reads it: a heading's `depth` is its level. The walk sets
 *  each paragraph's and heading's `children`, taking its final run of hard breaks off. */
interface TreeNode {
  readonly type: string;
  readonly depth?: number;
  readonly value?: unknown;
  children?: TreeNode[];
}

/** A paragraph's or heading's children as the writer writes them: every child before its final
 *  run of hard breaks. Such a run ends the block with nothing after it on its lines: remark would
 *  write it as a backslash at the end of the last line, which both readers read as text, or as a
 *  setext heading's underline after an empty line. Milkdown's text writer drops one final break,
 *  and a run of two or more reaches remark. */
function childrenAsWritten<T extends { readonly type: string }>(children: T[]): T[] {
  let end = children.length;
  while (end > 0 && children[end - 1]?.type === "break") end--;
  return end === children.length ? children : children.slice(0, end);
}

/** Each html node of `root` that stands on the line a hard break node opens in a paragraph outside
 *  a table cell or in a heading of level 1 or 2, with no other line ending between the two in the
 *  tree: no line feed in a text (Milkdown writes a soft break as one), in code or in HTML, whatever
 *  remark writes for it. remark writes a heading of level 1 or 2 that holds a break setext, its
 *  lines as a paragraph's, and a heading of level 3 to 6 ATX, on one line
 *  (`formatHeadingAsSetext` in mdast-util-to-markdown), so neither such a heading nor a table cell
 *  holds any. Before it reads a paragraph or heading, the walk takes its final run of breaks off,
 *  setting its `children` to `childrenAsWritten`, so every handler is handed the textblock as it is
 *  written; no HTML stands after that run. It reads the editor's tree, where a mark is a parent of
 *  what it holds, in one walk, and changes only the tree handed to this one writing. */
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

/** remark-stringify `root` handler: the default, after it reads which html nodes of the tree stand
 *  on the line a hard break opens (`breakLineHtml`), with the text handler in force writing the
 *  texts `escapeHeadRowPipes` names with their pipes escaped. */
function rootHandler(node: Root, parent: Parent | undefined, state: State, info: Info): string {
  breakLineHtml.set(state, htmlOnBreakLines(node));
  const escaping = { texts: new Set<Phrasing>(), judged: new Set<Phrasing>() };
  escapedPipes.set(state, escaping);
  const lazy: LazyLines = { root: node, mark: undefined };
  lazyLines.set(state, lazy);
  const text = state.handlers.text;
  state.handlers.text = (child, childParent, childState, childInfo) => {
    const written = text(child, childParent, childState, childInfo);
    return escaping.texts.has(child) ? escapePipes(written) : written;
  };
  try {
    const written = defaultHandlers.root(node, parent, state, info);
    return lazy.mark === undefined
      ? written
      : written.replace(new RegExp(`^[ >]*${lazy.mark}`, "gm"), "");
  } finally {
    state.handlers.text = text;
  }
}

/** The lines of HTML values a writing writes lazily (`htmlAfterBreakHandler`): each such line opens
 *  with `mark`, a character no string of `root` holds, so the root handler takes it off with the
 *  prefix its containers put before it. */
interface LazyLines {
  readonly root: Root;
  mark: string | undefined;
}

const lazyLines = new WeakMap<State, LazyLines>();

/** The mark of a lazy line in this writing (`LazyLines`), chosen at its first lazy line: the first
 *  character of the Private Use Area that no string of the tree holds, so no other line of the
 *  writing opens with it. */
function lazyMark(lazy: LazyLines): string {
  if (lazy.mark !== undefined) return lazy.mark;
  const used = new Set<number>();
  const seen = new Set<object>();
  const visit = (value: unknown): void => {
    if (typeof value === "string") {
      for (let index = 0; index < value.length; index++) {
        const code = value.charCodeAt(index);
        if (code >= 0xe000 && code <= 0xf8ff) used.add(code);
      }
    } else if (Array.isArray(value)) {
      for (const item of value) visit(item);
    } else if (
      typeof value === "object" &&
      value !== null &&
      Object.getPrototypeOf(value) === Object.prototype &&
      !seen.has(value)
    ) {
      seen.add(value);
      for (const item of Object.values(value)) visit(item);
    }
  };
  visit(lazy.root);
  for (let code = 0xe000; code <= 0xf8ff; code++) {
    if (!used.has(code)) {
      lazy.mark = String.fromCharCode(code);
      return lazy.mark;
    }
  }
  throw new Error("the document holds every character of the Private Use Area");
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
      const line = written.slice(
        Math.max(written.lastIndexOf("\n"), written.lastIndexOf("\r")) + 1
      );
      const mark = lazyLines.get(state)?.mark;
      return mark !== undefined && line.startsWith(mark) ? line.slice(mark.length) : line;
    }
  }
  return undefined;
}

/** Whether the strict read refuses `line`, a later line of a paragraph without its leading spaces
 *  and tabs, as a directive (`unsupportedDirectiveReason`, which ./paragraph-lines reads from the
 *  line's start): a line opening with three colons but `:::` alone or a typed block's opening, a
 *  leaf directive and a text directive. Where no quote's marker opens the line, that start is the
 *  line's own at every indentation; where one does, the strict read refuses the line only written
 *  unindented, where it could open a block. */
function refusedAsDirective(line: string): boolean {
  return unsupportedDirectiveReason(line.trimStart(), 0) !== undefined;
}

/** Whether `readSyntax`, the engine's own reader, reads `line` right after `above` as one more
 *  line of the paragraph `above` continues, neither ending it nor making a heading or a table of
 *  the lines above. The two stand after a lone `|`, a paragraph line no table heads, and the
 *  paragraph must hold all three. */
function engineKeepsLine(readSyntax: ReadSyntax, above: string, line: string): boolean {
  const [paragraph, ...rest] = readSyntax(`|\n${above}\n${line}`).children;
  return rest.length === 0 && paragraph?.type === "paragraph" && paragraph.position?.end.line === 3;
}

/** Whether `readSyntax` reads `line` right after `above` as one more line of the paragraph `above`
 *  continues inside a container, each of the two written behind the container's prefix or lazily,
 *  with no prefix (`aboveLazy`, `lineLazy`): a list item stands for any container, since a lazy
 *  line continues a paragraph by the same rule in each, and a line that opens with a quote's
 *  marker, which a quote would read as its own line, opens a quote there and ends the item. A
 *  delimiter row makes no table on a lazy line, and a lazy line underlines no heading. */
function engineKeepsInContainer(
  readSyntax: ReadSyntax,
  above: string,
  aboveLazy: boolean,
  line: string,
  lineLazy: boolean
): boolean {
  const prefix = (lazy: boolean): string => (lazy ? "" : "  ");
  const [list, ...rest] = readSyntax(
    `- |\n${prefix(aboveLazy)}${above}\n${prefix(lineLazy)}${line}`
  ).children;
  if (rest.length > 0 || list?.type !== "list" || list.children.length !== 1) return false;
  const [paragraph, ...others] = list.children[0]?.children ?? [];
  return (
    others.length === 0 && paragraph?.type === "paragraph" && paragraph.position?.end.line === 3
  );
}

/** Whether `line`, a later line of an HTML value without its leading whitespace, behind its
 *  containers' prefix with no indentation, changes the paragraph after the line above it as
 *  written (`above`): the engine ends the paragraph there or makes a heading or a table of the
 *  lines above (`readSyntax`, through `engineKeepsLine`), a server build before the one engine
 *  opens a block of HTML there (`olderBuildOpensBlock`), or, where a quote's marker opens the
 *  line, the strict read refuses it as a directive written unindented (`refusedAsDirective`).
 *  `above` is undefined where the handler is not shown all of that line (`lineBefore`): a line
 *  the engine reads as a table's delimiter row under a head row of its own cells, which a
 *  delimiter row matches, then changes the paragraph, whatever stands above it. */
function changesParagraph(
  readSyntax: ReadSyntax,
  line: string,
  above: string | undefined,
  quoted: boolean
): boolean {
  return (
    olderBuildOpensBlock(line, true) ||
    (quoted && refusedAsDirective(line)) ||
    !engineKeepsLine(readSyntax, above ?? "|", line) ||
    (above === undefined &&
      readSyntax(`|\n${line}\n${line}`).children.some((block) => block.type === "table"))
  );
}

/** An engine's own read of a Markdown source into its syntax tree, the processor of its parse
 *  without the typed-block step (`./lib-headless`), which the `html` handler asks whether a line
 *  would change its paragraph (`changesParagraph`): no typed-block refusal or drawing decides
 *  where a paragraph ends, and a refusal there would stop the writing of the document. */
type ReadSyntax = (markdown: string) => Root;

/** remark-stringify `html` handler, asking `readSyntax`. After a hard break that left its line
 *  ending to it (`breaksLineBeforeHtml`), it writes the line ending first, and four spaces before
 *  a value that would open a block of HTML there in the engine (`interruptsParagraph`) or in a
 *  server build before it (`olderBuildOpensBlock`), a choice that can turn on what follows its
 *  first line (`firstLineEnds`). A value holding a line feed on the line a hard break opens
 *  (`breakLineHtml`) has each later line judged after the line above it as written: the line the
 *  HTML starts on (`lineBefore`), then each later line. A line of whitespace alone, a line the
 *  strict read refuses at every indentation (a typed block's opening, and where no quote's marker
 *  opens the line, a directive: `refusedAsDirective`) and every line after either are written as
 *  the value holds them: no text keeps such a value in the paragraph. A line led by spaces or
 *  tabs is written three spaces further in, which the reader takes off, so its own whitespace
 *  reads back. Any other line loses its leading whitespace and stands behind its containers'
 *  prefix where it changes nothing (`changesParagraph`; after a lazy line, judged behind the
 *  prefix after that line, `engineKeepsInContainer`). Where it would change the paragraph there,
 *  a line in a list item or a quote is written lazily, with no prefix and no indentation, where
 *  the engine reads it so as one more line of the paragraph (`engineKeepsInContainer`) and no
 *  reader opens a block on it, so it reads back as the value holds it; any other such line goes
 *  four columns past the paragraph's content, of which the engine keeps one space in the value.
 *  Every other value is written as the default writes it. */
function htmlAfterBreakHandler(readSyntax: ReadSyntax) {
  const handler = (node: Html, parent: Parent | undefined, state: State, info: Info): string => {
    const cached = htmlWritten.get(state)?.get(node);
    if (cached !== undefined) return cached;
    const value = defaultHandlers.html(node);
    if (parent === undefined) return value;
    const index = indexIn(parent, node, state);
    const afterBreak = breaksLineBeforeHtml(parent, index - 1, state, info);
    const indent =
      afterBreak &&
      (interruptsParagraph(value) ||
        olderBuildOpensBlock(value, firstLineEnds(value, parent, parent.children[index + 1])))
        ? PAST_ANY_BLOCK
        : "";
    const [first = "", ...later] = value.split("\n");
    let html = value;
    if (later.length > 0 && breakLineHtml.get(state)?.has(node) === true) {
      const quoted = state.stack.includes("blockquote");
      const lazy =
        (quoted || state.stack.includes("listItem")) &&
        !state.stack.includes("containerDirective") &&
        !state.stack.includes("footnoteDefinition")
          ? lazyLines.get(state)
          : undefined;
      const lines = [first];
      const before = afterBreak ? indent : lineBefore(parent, index, state, info, value.charAt(0));
      let above = before === undefined ? undefined : before + first;
      let held = false;
      let aboveLazy = false;
      // After a lazy line the engine's own reading of that line is the paragraph's, so the next
      // line is judged behind the container's prefix after it, not after a line of its own.
      const changes = (bare: string): boolean =>
        aboveLazy && above !== undefined
          ? olderBuildOpensBlock(bare, true) ||
            (quoted && refusedAsDirective(bare)) ||
            !engineKeepsInContainer(readSyntax, above, true, bare, false)
          : changesParagraph(readSyntax, bare, above, quoted);
      for (const line of later) {
        const bare = line.replace(/^[\t ]+/, "");
        held ||= bare === "" || TYPED_OPENING.test(bare) || (!quoted && refusedAsDirective(bare));
        // A line led by spaces and tabs keeps them read back where three spaces more stand before
        // it: the reader takes at most three characters of whitespace off a paragraph's later
        // line, and four columns open no block.
        const ownWhitespace = bare !== line;
        let written: string;
        if (held) written = line;
        else if (ownWhitespace) written = READ_OFF + line;
        else if (!changes(bare)) written = bare;
        else if (
          lazy !== undefined &&
          above !== undefined &&
          !olderBuildOpensBlock(bare, true) &&
          !refusedAsDirective(bare) &&
          engineKeepsInContainer(readSyntax, above, aboveLazy, bare, true)
        ) {
          lines.push(lazyMark(lazy) + bare);
          above = bare;
          aboveLazy = true;
          continue;
        } else written = PAST_ANY_BLOCK + bare;
        lines.push(written);
        above = written;
        aboveLazy = false;
      }
      html = lines.join("\n");
    }
    // In a table cell a `|` would end the cell, and raw HTML takes no escape, so it is written as
    // its reference there, which reads back as that reference.
    const cellSafe = state.stack.includes("tableCell") ? html.replace(/\|/g, "&#124;") : html;
    const written = afterBreak ? `\n${indent}${cellSafe}` : cellSafe;
    let cache = htmlWritten.get(state);
    if (cache === undefined) {
      cache = new WeakMap();
      htmlWritten.set(state, cache);
    }
    cache.set(node, written);
    return written;
  };
  handler.peek = defaultHandlers.html.peek;
  return handler;
}

/** The `break` and `html` handlers of a markdown writer, which work only together: before inline
 *  HTML the break leaves its line ending for the HTML to write. The `root` handler finds the HTML
 *  on the lines hard breaks open. The `break` and `html` handlers ask `readSyntax`, its engine's
 *  own reader, whether a line of HTML would change its paragraph. */
export function hardBreakHandlers(readSyntax: ReadSyntax) {
  return {
    root: rootHandler,
    break: breakBeforeHtmlHandler(readSyntax),
    html: htmlAfterBreakHandler(readSyntax),
  };
}
