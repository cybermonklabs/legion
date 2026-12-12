/**
 * Writes inline HTML that opens the first line of a paragraph, or of a heading of level 1 or 2 that
 * remark writes setext, as the Go renderer writes it (`firstLineInline` in
 * packages/envoy/internal/dispatch/pmdoc/render_inline.go), so that the line opens no block of
 * HTML. A block of HTML there would end the textblock and take the lines after it, a list item's
 * sublist and the items after it among them, as HTML, and Go's reader refuses a document holding
 * one.
 *
 * The textblocks judged are those whose first child is an `html` node, not under a mark, whose
 * value is not empty and holds no line ending, outside a table cell, and not the first paragraph of
 * a task item, whose box stands before the node on its line (`firstLineTextblocks`, read as the
 * writing starts). Each is written as the writer's own handler writes it, and its first line is
 * judged as it is written, the syntax after the node included: it opens a block of HTML where the
 * engine's own reader opens one on it, or goldmark's block parser, which Go's reader keeps, opens
 * one micromark does not (`opensGoldmarkOnlyFirstLine`). Where it does:
 *   - Where the engine reads an empty link, `[]()`, and then the value as one html node of that
 *     value, and the value is no mark span (`htmlMarkSpan`), `[]()` is written right before the
 *     node. Both readers read the empty link as nothing, and a line that opens with a link opens no
 *     block, so the node and everything after it stay the textblock's.
 *   - Every other value reads back as no one html node in some reader, `[]()` before it or not: a
 *     composite value, which holds more than one construct, or a construct and text, and which the
 *     readers read one construct at a time; an unclosed value, which both read inline as text; and
 *     a mark span, which a reader takes as a mark's opening, the empty link then reading as a mark
 *     on nothing. So the node is written as a text node of its characters, joined with the text
 *     right after it, as the readers join it, and escaped as any text is, so `<div>**x**</div>`
 *     keeps its stars as text, and a node after it, such as `<i>` after `<!X`, stays a node of its
 *     own.
 * Either way the textblock is written again with mdast-util-to-markdown's own text handler, which
 * escapes every text as `state.safe` does (`withSafeText`): the live editor's (Milkdown's) writes a
 * text that ends in whitespace as it is, so the node's text could still open a block of HTML on
 * the line, and a text at the textblock's end would lose its trailing spaces and tabs.
 * Every other textblock, and one whose first line opens no block, is written as the writer's own
 * handler writes it. Writer only: a parse runs no handler.
 *
 * The judgement wraps the `paragraph` and `heading` handlers the writer holds, not the defaults:
 * the handlers a remark-stringify option names replace those of the writer's extensions, and
 * `./directive-like-lines` writes paragraphs and headings through such an extension, so a
 * handler named in the options would drop its escape. `./hard-break-before-html` builds the one
 * instance (`firstLineHtml`), with the engine's reader and its goldmark-only rule, and its `root`
 * handler installs it (`install`) before the tree is written.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
type Parent = NonNullable<Parameters<Handle>[1]>;
type Paragraph = Parameters<typeof defaultHandlers.paragraph>[0];
type Heading = Parameters<typeof defaultHandlers.heading>[0];
type Phrasing = Paragraph["children"][number];

/** The link of no text and no destination written before a node its line keeps: both readers read
 *  it as nothing. */
const EMPTY_LINK = "[]()";

/** An mdast node as this module reads one. */
export interface FirstLineNode {
  readonly type: string;
  readonly value?: unknown;
  readonly depth?: number;
  readonly checked?: unknown;
  readonly url?: unknown;
  readonly children?: readonly FirstLineNode[];
}

/** The engine's own reader: the parse list's syntax extensions (`parse`), and its transforms,
 *  which turn a span a mark recognizer takes into the mark (`runSync`). */
export interface FirstLineReader {
  parse(markdown: string): FirstLineNode;
  runSync(tree: FirstLineNode, markdown: string): FirstLineNode;
}

/** What the writer asks of a value and of a line, and the installation of its judgement. */
export interface FirstLineHtml {
  /** Reads which textblocks of the tree `state` writes open with a judged html node
   *  (`firstLineTextblocks`), and wraps the `paragraph` and `heading` handlers `state` holds in
   *  the judgement of the first line, once for each state: the `root` handler calls it before the
   *  tree is written. */
  install(root: FirstLineNode, state: State): void;
  /** Whether `line`, a textblock's whole first line as written, opens a block of HTML in either
   *  reader: the engine's (`engineOpensHtmlBlock`), or goldmark's where micromark opens none
   *  (`goldmarkOnlyOpens`), including type 7, which cannot interrupt a paragraph. */
  opensHtmlBlock(line: string): boolean;
  engineOpensHtmlBlock(line: string): boolean;
  /** goldmark's openings beyond micromark's on the whole first line: its later-line openings
   *  (meta and self-closing raw tags), a raw name a form feed ends, spaced closing block tags, and
   *  complete type-7 tag lines. */
  goldmarkOnlyOpens(line: string): boolean;
  /** Whether the engine reads `[]()` and `value` as one html node of `value`, and `value` is no
   *  mark span: the empty link keeps such a node on its line. */
  keptAfterEmptyLink(value: string): boolean;
  /** Whether `value` is a mark span: an opening `<span>` tag a reader's recognizer takes as a
   *  mark's opening, Go's (`goTakesAsMark`) or the engine's (`engineTakesAsMark`). */
  htmlMarkSpan(value: string): boolean;
  goTakesAsMark(value: string): boolean;
  engineTakesAsMark(value: string): boolean;
}

/** A line ending of any kind. */
const LINE_ENDING = /\r?\n|\r/;

/** An attribute as Go's reader reads one off a span (`anchorAttribute` in pmdoc's parse.go). */
const GO_ANCHOR_ATTRIBUTE = /([a-zA-Z0-9_-]+)="([^"]*)"/g;

/** Each textblock of `root` whose first line the writer judges, with its first node's value: a
 *  paragraph or a heading of level 1 or 2 whose first child is an html node of a value that is not
 *  empty and holds no line ending, outside a table cell, and not the first paragraph of a task item
 *  (`checked` a boolean), whose box stands before the node. A mark around the node is a parent of
 *  it, so such a node is no first child. A heading remark writes ATX opens its line with its `#`,
 *  so its line is not judged (`judged`). */
function firstLineTextblocks(root: FirstLineNode): Map<FirstLineNode, string> {
  const found = new Map<FirstLineNode, string>();
  const visit = (node: FirstLineNode, parent: FirstLineNode | undefined, index: number): void => {
    if (node.type === "tableCell") return;
    if (node.type === "paragraph" || node.type === "heading") {
      const first = node.children?.[0];
      const taskBox =
        node.type === "paragraph" &&
        parent?.type === "listItem" &&
        index === 0 &&
        typeof parent.checked === "boolean";
      if (
        !taskBox &&
        (node.type === "paragraph" || (node.depth ?? 0) <= 2) &&
        first?.type === "html" &&
        typeof first.value === "string" &&
        first.value !== "" &&
        !LINE_ENDING.test(first.value)
      )
        found.set(node, first.value);
      return;
    }
    for (const [at, child] of (node.children ?? []).entries()) visit(child, node, at);
  };
  visit(root, undefined, 0);
  return found;
}

/** Whether `tree` holds a mark the engine's transforms make of a span a recognizer takes
 *  (`remarkProofMarks`, `remarkDispatchMarks`). */
function holdsSpanMark(tree: FirstLineNode): boolean {
  return (
    tree.type === "proofMark" ||
    tree.type === "dispatchMark" ||
    (tree.children ?? []).some(holdsSpanMark)
  );
}

/** `children`, a textblock's, with their first, an html node, a text node of `value`, its value,
 *  joined with the texts right after it, as the readers join them: a mark is a parent in mdast, so
 *  those texts are under no mark, as the node is. */
function withFirstAsText(children: readonly Phrasing[], value: string): Phrasing[] {
  let text = value;
  let at = 1;
  for (let next = children[at]; next?.type === "text"; next = children[at]) {
    text += next.value;
    at += 1;
  }
  return [{ type: "text", value: text }, ...children.slice(at)];
}

function withSafeText(
  write: Handle,
  node: Paragraph | Heading,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const text = state.handlers.text;
  state.handlers.text = defaultHandlers.text;
  try {
    return write(node, parent, state, info);
  } finally {
    state.handlers.text = text;
  }
}

/**
 * The writer's judgement of a first line, over `reader`, the engine's own reader, and
 * `opensGoldmarkOnlyFirstLine`, goldmark's first-line openings beyond micromark's, from
 * `./hard-break-before-html`. It judges the whole line as written, including following syntax.
 * `discardWriting` drops HTML judgements derived from the first writing before the safe rewrite,
 * whose text can change whether a later HTML line would end the paragraph. */
export function firstLineJudge(
  reader: FirstLineReader,
  opensGoldmarkOnlyFirstLine: (line: string) => boolean,
  discardWriting: (state: State) => void
): FirstLineHtml {
  /** The textblocks of the tree each writer state writes (`firstLineTextblocks`): none where the
   *  writing starts below the tree's root. */
  const textblocks = new WeakMap<State, ReadonlyMap<FirstLineNode, string>>();

  const engineOpensHtmlBlock = (line: string): boolean =>
    reader.parse(line).children?.[0]?.type === "html";
  const goldmarkOnlyOpens = opensGoldmarkOnlyFirstLine;
  const opensHtmlBlock = (line: string): boolean =>
    engineOpensHtmlBlock(line) || goldmarkOnlyOpens(line);

  const goTakesAsMark = (value: string): boolean => {
    if (!value.trim().startsWith("<span")) return false;
    const attrs = new Map(
      Array.from(value.matchAll(GO_ANCHOR_ATTRIBUTE), (match) => [match[1], match[2]] as const)
    );
    const proof = attrs.get("data-proof");
    return proof === "comment" || proof === "suggestion" || attrs.get("data-dispatch") === "ask";
  };

  const engineTakesAsMark = (value: string): boolean => {
    // After a word, so the span stands in a paragraph's line and opens no block of HTML.
    const markdown = `a ${value}`;
    return holdsSpanMark(reader.runSync(reader.parse(markdown), markdown));
  };

  const htmlMarkSpan = (value: string): boolean => goTakesAsMark(value) || engineTakesAsMark(value);

  const keptAfterEmptyLink = (value: string): boolean => {
    if (htmlMarkSpan(value)) return false;
    const [paragraph, ...others] = reader.parse(EMPTY_LINK + value).children ?? [];
    const [link, html, ...more] = paragraph?.children ?? [];
    return (
      others.length === 0 &&
      more.length === 0 &&
      paragraph?.type === "paragraph" &&
      link?.type === "link" &&
      link.url === "" &&
      (link.children ?? []).length === 0 &&
      html?.type === "html" &&
      html.value === value
    );
  };

  /** `write`, the handler of a paragraph or a heading the writer holds, judged: where its
   *  textblock is one `install` found, and its first line as written opens with the node and opens
   *  a block of HTML, the textblock is written again with safe text (`withSafeText`), `[]()`
   *  before the node it keeps, or the node as text. */
  const judged =
    (write: Handle): Handle =>
    (node: Paragraph | Heading, parent: Parent | undefined, state: State, info: Info): string => {
      const written = write(node, parent, state, info);
      const value = textblocks.get(state)?.get(node);
      if (value === undefined) return written;
      const line = written.split(LINE_ENDING, 1)[0] ?? "";
      if (!line.startsWith(value) || !opensHtmlBlock(line)) return written;
      discardWriting(state);
      if (keptAfterEmptyLink(value)) {
        return EMPTY_LINK + withSafeText(write, node, parent, state, info);
      }
      return withSafeText(
        write,
        { ...node, children: withFirstAsText(node.children, value) },
        parent,
        state,
        info
      );
    };

  return {
    install: (root, state) => {
      const installed = textblocks.has(state);
      textblocks.set(state, firstLineTextblocks(root));
      if (installed) return;
      state.handlers.paragraph = judged(state.handlers.paragraph);
      state.handlers.heading = judged(state.handlers.heading);
    },
    opensHtmlBlock,
    engineOpensHtmlBlock,
    goldmarkOnlyOpens,
    keptAfterEmptyLink,
    htmlMarkSpan,
    goTakesAsMark,
    engineTakesAsMark,
  };
}
