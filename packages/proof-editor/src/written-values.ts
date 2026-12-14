/**
 * Value-writing rules shared by every call of the serializer. Text carriage returns are
 * references, so a caller that normalizes Markdown line endings does not turn a stored character
 * into a soft break. A directive's attributes are written from their raw values once, with each
 * ampersand encoded too: directives decode references, but never backslash escapes. A container
 * directive's fence is longer than every line of its body that could close it: the reader closes
 * a container on such a line even inside fenced code the container holds. A block after a table
 * in a tight list item that the table's body would take as rows is written after a blank line
 * (./table-continuation.ts). The items of a list in a quote or a footnote definition are spaced
 * as the reader counts blank lines there (./quoted-list-spacing.ts). A line ending in inline code
 * stays one before a tag that opens no block (./code-span-lines.ts). An ordered list's numbers are
 * written as markers can carry them (`list`).
 */
import { directiveToMarkdown } from "mdast-util-directive";
import { defaultHandlers, type Handle, type Options } from "mdast-util-to-markdown";
import type { Processor } from "unified";
import { codeSpanHandlers } from "./code-span-lines.js";
import {
  type Block,
  endingQuotedListBlanks,
  holdsOnlyAnEmptyParagraph,
  inItemBelowQuotes,
  itemWritesOnly,
  noteTightItemContainer,
  quotedListSpacingHandlers,
  quotedListSpacingJoin,
} from "./quoted-list-spacing.js";
import { continuesTable } from "./table-continuation.js";
import { writtenFootnoteHandlers } from "./written-footnotes.js";

const directive = directiveToMarkdown().handlers?.containerDirective;
if (directive === undefined) throw new Error("the directive extension has no container writer");

/** A line holding only spaces or tabs, three or more colons, and trailing spaces or tabs: a
 *  closing fence wherever its leading whitespace advances at most three columns from the block's
 *  content column (`indentWidth`). */
const CLOSING_LINE = /^([\t ]*)(:{3,})[\t ]*$/gm;

/** Display width of `prefix` (spaces and tabs) starting at 0-based `column`: each tab advances to
 *  the next multiple of four, as CommonMark and micromark measure a container's prefix. */
function indentWidth(prefix: string, column: number): number {
  let at = column;
  for (let index = 0; index < prefix.length; index++) {
    at += prefix.charCodeAt(index) === 9 ? 4 - (at % 4) : 1;
  }
  return at - column;
}
// The shortcut alphabet of the directive handler: every other value needs its quoted form.
const SHORTCUT = /^[^\t\n\r "#'.<=>`}]+$/;
// A typed block's id takes the shortcut only when it is not empty and holds none of these, nor
// `&`: the reader decodes a character reference in a shortcut, and a caller finds a block's opener
// by the spelling `typedBlockIdAttribute` in packages/contracts/src/dispatch-block-ref.ts writes.
const ID_SHORTCUT = /^[^\t\n\r "#&'.<=>`}]+$/;
const REFERENCES: Readonly<Record<string, string>> = {
  "&": "&amp;",
  '"': "&#x22;",
  "\n": "&#xA;",
  "\r": "&#xD;",
};

/** A directive attribute's value, encoded from its original characters in one pass. In contrast
 * to text, a directive preserves backslashes verbatim, even before a reference or a quote. */
function quotedValue(value: string): string {
  return value.replace(/[&"\n\r]/g, (character) => REFERENCES[character] ?? character);
}

const containerDirective: Handle = (node, parent, state, info) => {
  const attributes = node.attributes;
  const parts: string[] = [];
  if (attributes !== undefined) {
    const id = attributes.id;
    if (id !== undefined && id !== null) {
      parts.push(ID_SHORTCUT.test(id) ? `#${id}` : `id="${quotedValue(id)}"`);
    }
    const classes = attributes.class;
    if (classes !== undefined && classes !== null) {
      const shortcuts: string[] = [];
      const quoted: string[] = [];
      for (const item of classes.split(/[\t\n\r ]+/)) {
        (SHORTCUT.test(item) ? shortcuts : quoted).push(item);
      }
      if (shortcuts.length > 0) parts.push(`.${shortcuts.map(quotedValue).join(".")}`);
      if (quoted.length > 0 && quoted.join(" ") !== "")
        parts.push(`class="${quotedValue(quoted.join(" "))}"`);
    }
    // An empty value is written `name=""`, as stored texts spell it: a client that holds the
    // writing of its upload to the upload byte for byte refuses the bare `name`.
    for (const [name, value] of Object.entries(attributes)) {
      if (name === "id" || name === "class" || typeof value !== "string") continue;
      parts.push(`${name}="${quotedValue(value)}"`);
    }
  }
  // The extension still writes all fences, nesting and content. It sees no attributes, so no
  // encoded value is escaped a second time; only the original values above are encoded.
  const unattributed = { ...node, attributes: {} };
  noteTightItemContainer(unattributed, parent as Block | undefined);
  const value = directive(unattributed, parent, state, info);
  const end = value.indexOf("\n");
  const opening = end < 0 ? value : value.slice(0, end);
  const written = /^:+/.exec(opening)?.[0] ?? ":::";
  const fenceAt = value.lastIndexOf("\n");
  const empty = holdsOnlyAnEmptyParagraph(node as Block);
  const onlyBlock = itemWritesOnly(node as Block, parent as Block | undefined);
  // An empty paragraph's line is a blank line of the list item around the block, which the reader
  // reads as spreading it, so it is written only where it spreads a spread item this block alone
  // fills. Such an item has no blank line between two blocks of its own, so a block holding more
  // writes that line above its closing fence, save in a footnote definition, which reads it as its
  // own end.
  const bare = empty && inItemBelowQuotes(state) && !onlyBlock;
  let body = bare || end < 0 || fenceAt <= end ? "" : value.slice(end + 1, fenceAt);
  body += endingQuotedListBlanks(node, state, true);
  if (!empty && onlyBlock && !state.stack.includes("footnoteDefinition")) body += "\n";
  const column = info.lineShift;
  let size = written.length;
  for (const [, indent = "", run = ""] of body.matchAll(CLOSING_LINE)) {
    if (indentWidth(indent, column) <= 3) size = Math.max(size, run.length + 1);
  }
  const fence = ":".repeat(size);
  const head = `${fence}${opening.slice(written.length)}${parts.length === 0 ? "" : `{${parts.join(" ")}}`}`;
  return end < 0 ? head : `${head}\n${body}${bare || fenceAt <= end ? "" : "\n"}${fence}`;
};

/** The largest number a list item's marker holds: CommonMark reads at most nine digits. */
const LARGEST_ORDERED = 999_999_999;

/** A marker-only line after a table can become a refused body row in older readers, so keep two
 *  nested empty list markers on one line. This applies to one empty sublist only: three bullet
 *  markers on one line could become a `- - -` thematic break. */
function sublistOnMarkerLineAfterTable(
  node: Parameters<typeof defaultHandlers.list>[0]
): Parameters<typeof defaultHandlers.list>[0] {
  const firstItem = node.children[0];
  if (firstItem === undefined || firstItem.children.length < 2) return node;
  const opening = firstItem.children[0];
  const sublist = firstItem.children[1];
  if (
    opening?.type !== "paragraph" ||
    (opening.children?.length ?? 0) !== 0 ||
    sublist?.type !== "list"
  ) {
    return node;
  }
  if (sublist.ordered === true && (sublist.start ?? 1) !== 1) return node;
  const innerFirst = sublist.children[0];
  if (innerFirst === undefined || !holdsOnlyAnEmptyParagraph(innerFirst as Block)) return node;
  return {
    ...node,
    children: [{ ...firstItem, children: firstItem.children.slice(1) }, ...node.children.slice(1)],
  };
}

/** A lone `-` ends a standalone table in older readers, where `*` and `+` become refused body
 *  rows; after a paragraph of words `-` would underline it instead. An empty task writes no box,
 *  so the boundary depends on the blocks written, not the item's checked state. */
function hyphenEndsTable(list: Block, beforeTable: Block | undefined): boolean {
  const first = list.children?.[0];
  return (
    list.ordered !== true &&
    first !== undefined &&
    holdsOnlyAnEmptyParagraph(first) &&
    (beforeTable?.type !== "paragraph" || !beforeTable.children?.length)
  );
}

/** A table continuation needs a blank line, so the item already reads spread. Write its other
 *  gaps as spread on the first pass too, without changing the document handed to the writer. */
function spreadTableItems(
  node: Parameters<typeof defaultHandlers.list>[0]
): Parameters<typeof defaultHandlers.list>[0] {
  let children: typeof node.children | undefined;
  for (let index = 0; index < node.children.length; index++) {
    const item = node.children[index];
    if (item.spread === true) continue;
    for (let block = 1; block < item.children.length; block++) {
      if (item.children[block - 1].type !== "table" || !continuesTable(item.children[block])) {
        continue;
      }
      children ??= node.children.slice();
      children[index] = { ...item, spread: true };
      break;
    }
  }
  return children === undefined ? node : { ...node, children };
}

/** An ordered list's start as its marker can carry it: a whole number from 0 to the largest,
 *  else 1, as a list whose start no marker carries reads back from 1. CommonMark reads only the
 *  first marker's number, so where the numbers would pass the largest, every item repeats the
 *  start rather than write a tenth digit, which would end the list. */
const list: Handle = (node, parent, state, info) => {
  const index = state.indexStack.at(-1) ?? -1;
  const siblings = (parent as Block | undefined)?.children ?? [];
  const afterTable =
    parent?.type === "listItem" &&
    (parent as Block).spread !== true &&
    index > 0 &&
    siblings[index] === node &&
    siblings[index - 1]?.type === "table";
  const shaped = spreadTableItems(afterTable ? sublistOnMarkerLineAfterTable(node) : node);
  const first = shaped.children[0];
  const needsAsterisk =
    afterTable &&
    first !== undefined &&
    holdsOnlyAnEmptyParagraph(first) &&
    !hyphenEndsTable(shaped, siblings[index - 2]);
  const bullet = state.options.bullet;
  const increment = state.options.incrementListMarker;
  state.options.bullet = needsAsterisk ? "*" : "-";
  // mdast-util-to-markdown keeps the last list's bullet across a container's opening, so the first
  // list inside a quote, typed block or definition would look adjacent to a list before it.
  if (siblings[index] !== node || siblings[index - 1]?.type !== "list") {
    state.bulletLastUsed = undefined;
  }
  try {
    if (shaped.ordered !== true) return defaultHandlers.list(shaped, parent, state, info);
    const order = shaped.start;
    const start =
      typeof order === "number" && Number.isFinite(order) && order >= 0 && order <= LARGEST_ORDERED
        ? Math.trunc(order)
        : 1;
    if (start + shaped.children.length - 1 > LARGEST_ORDERED) {
      state.options.incrementListMarker = false;
    }
    return defaultHandlers.list(
      start === order ? shaped : { ...shaped, start },
      parent,
      state,
      info
    );
  } finally {
    state.options.bullet = bullet;
    state.options.incrementListMarker = increment;
  }
};

const thematicBreak: Handle = (node, parent, state, info) => {
  const rule = state.options.rule;
  if (parent?.type === "listItem" && parent.children[0] === node) {
    // Adjacent lists can switch to `*` after the list handler checks for a rule's `*`.
    state.options.rule = state.bulletCurrent === "*" ? "-" : "*";
  }
  try {
    return defaultHandlers.thematicBreak(node, parent, state, info);
  } finally {
    state.options.rule = rule;
  }
};

const extension: Options = {
  handlers: {
    containerDirective,
    list,
    thematicBreak,
    ...writtenFootnoteHandlers,
    ...codeSpanHandlers,
    ...quotedListSpacingHandlers,
  },
  join: [quotedListSpacingJoin],
  unsafe: [
    // A `<` in a destination written raw is escaped: a leading one would open an angle-bracket
    // destination, and the escape of any other reads back as the same character.
    { character: "<", inConstruct: "destinationRaw" },
    { character: "\r", inConstruct: ["phrasing", "titleQuote", "titleApostrophe"] },
    // GFM's protocol tokenizer is case-insensitive; its upstream unsafe pattern only covers ps.
    {
      character: ":",
      before: "[PS]",
      after: "\\/",
      inConstruct: "phrasing",
      notInConstruct: ["autolink", "link", "image", "label"],
    },
  ],
};

/** Registers value rules on the same serializer whose handlers write blocks and inline content. */
export function remarkWrittenValues(this: Processor): void {
  const data = this.data();
  if (!data.toMarkdownExtensions) data.toMarkdownExtensions = [];
  data.toMarkdownExtensions.push(extension);
}
