/**
 * Footnote values written by the one Markdown serializer. Calls and definitions use the same
 * spelling of the decoded label: the parser matches their source identifiers before it decodes
 * escapes and references, so different escapes can leave a call unresolved. Whitespace in a
 * label is a reference, not label syntax, and literal ampersands and backslashes are encoded once.
 *
 * A definition indents its content by four spaces, except a whitespace-only line. The parser
 * keeps a whitespace-only line of fenced code verbatim through the definition's container; adding
 * its four spaces would therefore add four spaces to the code on every save. List and quote
 * handlers still write their own prefixes inside the definition. A definition that is the only
 * block a spread list item writes, with nothing else to spread it, opens its content on the line
 * after its label, which the reader reads as a blank line of the item, spreading it; its content
 * is written from that line on, so the position each of its blocks is written at is its own. In a
 * list item that is not spread, a block that can stand right after a paragraph follows the
 * definition's paragraph with no blank line between (`tightItemDefinitionJoin`): the reader
 * spreads an item that a blank line stands in.
 */
import type { Handle, Join } from "mdast-util-to-markdown";
import {
  type Block,
  itemWritesOnly,
  opensAfterParagraph,
  spreadByItsOwnLines,
} from "./quoted-list-spacing.js";

/** A decoded label's one spelling, shared by its call and definition. A `|` is a reference too,
 *  so a call in a table cell does not end the cell. */
function labelValue(value: string): string {
  return value.replace(/[&\\[\]|\t\n\r ]/g, (character) => `&#${character.charCodeAt(0)};`);
}

const footnoteReference: Handle & { peek?: () => string } = (node, _parent, state) =>
  `[^${labelValue(state.associationId(node))}]`;
footnoteReference.peek = () => "[";

/** The definitions being written right inside a list item that is not spread. */
const inTightItem = new WeakSet<object>();

const footnoteDefinition: Handle = (node, parent, state, info) => {
  const tracker = state.createTracker(info);
  const exit = state.enter("footnoteDefinition");
  if (parent?.type === "listItem" && (parent as Block).spread !== true) inTightItem.add(node);
  let value = tracker.move(`[^${labelValue(state.associationId(node))}]:`);
  if (node.children !== undefined && node.children.length > 0) {
    const later =
      itemWritesOnly(node as Block, parent as Block | undefined) &&
      !state.stack.includes("blockquote") &&
      state.stack.indexOf("footnoteDefinition") === state.stack.length - 1 &&
      !spreadByItsOwnLines(parent as Block, false, false);
    if (later) value += tracker.move("\n");
    tracker.shift(4);
    const content = state.containerFlow(node, tracker.current());
    value += later
      ? tracker.move(
          state.indentLines(content, (line) => (/^[\t ]*$/.test(line) ? line : `    ${line}`))
        )
      : tracker.move(
          ` ${state.indentLines(content, (line, index) =>
            index === 0 || /^[\t ]*$/.test(line) ? line : `    ${line}`
          )}`
        );
  }
  exit();
  return value;
};

export const writtenFootnoteHandlers = { footnoteDefinition, footnoteReference };

/** No blank line between the paragraph of a definition right inside a list item that is not
 *  spread and a block that can stand right after a paragraph, a list that can interrupt it among
 *  them. */
export const tightItemDefinitionJoin: Join = (left, right, parent) =>
  inTightItem.has(parent) && left.type === "paragraph" && opensAfterParagraph(right as Block)
    ? 0
    : undefined;
