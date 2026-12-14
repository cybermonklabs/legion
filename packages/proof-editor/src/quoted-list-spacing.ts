/**
 * The blank lines around a list in a quote or in a footnote definition, counted as the reader
 * counts them there.
 *
 * Outside both, a blank line between two items spreads the list, and remark's default rule writes
 * one where the list is spread. Inside them the reader gives the lines to another node:
 * - In a footnote definition, a blank line after an item spreads that item, and the list stays
 *   tight; one is written after an item that is spread and that its own lines do not spread.
 * - In a quote, the blank lines after an item that ends in a list are that list's, and two of them
 *   spread what that list's blank lines space (`spacedAfter`); two are written where that is
 *   spread and its own lines do not spread it, and none otherwise. In a footnote definition in a
 *   quote, or a quote in a definition, the same holds, with what the lines space taken as the
 *   definition sees it.
 * - In a quote, outside a definition, the blank lines after an item that ends in a footnote
 *   definition are the definition's: two spread the item where its own lines do not (one before a
 *   quote, a list or a definition), and none are written otherwise.
 * - After a list, before the next block of its container, the lines spread what they space there
 *   (`spacingAfterList`): as many are written as spread it where it is spread, and none where one
 *   would spread a tight node and the next block opens on the list's next line without it.
 * - At the end of a quote, or of a typed block inside one, two lines spread the list the quote
 *   ends in, where nothing else does; three at a typed block's fence where the list's last item
 *   ends in a quote, which takes one of them. The quote's handler writes them inside the quote,
 *   so they carry its prefix.
 */
import type { Handle, Join, State } from "mdast-util-to-markdown";
import { continuesTable } from "./table-continuation.js";

export interface Block {
  readonly type: string;
  readonly spread?: boolean | null;
  readonly depth?: number;
  readonly ordered?: boolean | null;
  readonly start?: number | null;
  readonly value?: string;
  readonly children?: readonly Block[];
}

/** Where the serializer stands, from its stack of constructs. */
interface Scope {
  /** The quotes around the position. */
  readonly quotes: number;
  /** Whether a footnote definition is around the position. */
  readonly definition: boolean;
  /** The quotes around the innermost footnote definition. */
  readonly quotesAtDefinition: number;
  /** Whether a typed block is around the position. */
  readonly typed: boolean;
  /** Whether a quote is around the innermost typed block. */
  readonly quotedTyped: boolean;
  /** Whether a list item is around the position. */
  readonly nested: boolean;
}

function quotesIn(stack: readonly string[]): number {
  return stack.filter((name) => name === "blockquote").length;
}

function scopeOf(state: State): Scope {
  const stack = state.stack;
  const definition = stack.lastIndexOf("footnoteDefinition");
  const typed = stack.lastIndexOf("containerDirective");
  return {
    quotes: quotesIn(stack),
    definition: definition >= 0,
    quotesAtDefinition: quotesIn(stack.slice(0, Math.max(definition, 0))),
    typed: typed >= 0,
    quotedTyped: typed >= 0 && quotesIn(stack.slice(0, typed)) > 0,
    nested: stack.includes("listItem"),
  };
}

function isList(node: Block | undefined): boolean {
  return node?.type === "list";
}

function lastChild(node: Block | undefined): Block | undefined {
  return node?.children?.at(-1);
}

/** Whether `block` is a quote, a list or a footnote definition, which the reader keeps open
 *  across lines by their prefix. */
function isContainer(block: Block | undefined): boolean {
  return (
    block !== undefined &&
    (block.type === "blockquote" || block.type === "footnoteDefinition" || isList(block))
  );
}

/** Whether `item` holds only a paragraph with nothing in it. */
export function holdsOnlyAnEmptyParagraph(item: Block): boolean {
  const children = item.children ?? [];
  return children.length === 1 && children[0].type === "paragraph" && !children[0].children?.length;
}

/** The blocks `item` writes: all but an empty paragraph it opens with before another block, which
 *  is written as nothing. */
export function writtenBlocks(item: Block): readonly Block[] {
  const children = item.children ?? [];
  const first = children[0];
  return children.length > 1 && first.type === "paragraph" && !first.children?.length
    ? children.slice(1)
    : children;
}

/** Whether a blank line between two of `blocks` is written: one stands after each block but a
 *  footnote definition or a list, whose own lines end it. */
function spreadElsewhere(blocks: readonly Block[]): boolean {
  return blocks.slice(0, -1).some((block) => block.type !== "footnoteDefinition" && !isList(block));
}

/** Whether `spaced`, a spread list or item, is spread by blank lines it writes itself: an item
 *  between two of its blocks, and in a quote a list after an item that ends in no list (an empty
 *  item of a nested list aside). */
export function spreadByItsOwnLines(spaced: Block, quoted: boolean, nested: boolean): boolean {
  if (spaced.spread !== true) return false;
  if (spaced.type === "listItem") {
    const written = writtenBlocks(spaced);
    if (written.length === 1 && written[0].type === "footnoteDefinition") {
      return spreadElsewhere(written[0].children ?? []);
    }
    return written.length > 1;
  }
  if (!quoted) return false;
  return (spaced.children ?? [])
    .slice(0, -1)
    .some((item) => !isList(lastChild(item)) && !(nested && holdsOnlyAnEmptyParagraph(item)));
}

/** What the reader spaces by blank lines after `list`: in a quote the list, else its last item;
 *  in a quote an item ending in a footnote definition, whose lines they are; and what the lines
 *  after a list the last item ends in space. */
function spacedAfter(list: Block, quoted: boolean): Block {
  const last = lastChild(list) as Block;
  const inner = lastChild(last);
  if (isList(inner)) return spacedAfter(inner as Block, quoted);
  if (quoted && inner?.type === "footnoteDefinition") return last;
  return quoted ? list : last;
}

/** Whether `block` ends in a paragraph holding text, directly or in a list, item or quote it ends
 *  in, which a line of text after it would continue. */
function endsInParagraph(block: Block | undefined): boolean {
  if (block === undefined) return false;
  if (block.type === "paragraph") return !!block.children?.length;
  return (
    (isList(block) || block.type === "listItem" || block.type === "blockquote") &&
    endsInParagraph(lastChild(block))
  );
}

/** Whether `block` ends in a list, directly or at the end of a quote it ends in, that ends in no
 *  paragraph a line of text after it would continue. */
function endsInClosedList(block: Block | undefined): boolean {
  const last = lastChild(block);
  if (isList(last)) return !endsInParagraph(last);
  return last?.type === "blockquote" && endsInClosedList(last);
}

function holdsLineBreak(node: Block): boolean {
  if (node.type === "break" || (typeof node.value === "string" && /[\r\n]/.test(node.value)))
    return true;
  return node.children?.some(holdsLineBreak) ?? false;
}

/** Whether `block` opens on the line after a paragraph without a blank line: a quote, a code
 *  block, a heading written on one line, a rule, a typed block, a footnote definition, or a list
 *  that can interrupt a paragraph, whose first item holds something. */
export function opensAfterParagraph(block: Block): boolean {
  switch (block.type) {
    case "blockquote":
    case "code":
    case "thematicBreak":
    case "containerDirective":
    case "footnoteDefinition":
      return true;
    case "heading":
      return (block.depth ?? 1) > 2 || !holdsLineBreak(block);
    case "list": {
      if (block.ordered === true && (block.start ?? 1) !== 1) return false;
      const first = block.children?.[0];
      return first !== undefined && !holdsOnlyAnEmptyParagraph(first);
    }
    default:
      return false;
  }
}

/** Whether `right` opens on the line after `left` without a blank line: what `opensAfterParagraph`
 *  says of it, except a table opens only after a paragraph (after a list or quote its lines read
 *  as a lazy continuation), and a list opens after any non-paragraph container whatever its first
 *  item holds. */
function opensAfterBlock(left: Block, right: Block): boolean {
  if (right.type === "table") return left.type === "paragraph";
  if (isList(right) && left.type !== "paragraph") return true;
  return opensAfterParagraph(right);
}

/** Whether `left` and `right` need a blank line between them in a tight item (or a typed block or
 *  footnote definition inside one) so the reader keeps them as separate blocks rather than merging
 *  `right` into `left`. */
function itemBlocksNeedBlankLine(left: Block, right: Block): boolean {
  if (left.type === "paragraph" && right.type === "paragraph") return true;
  if (left.type === "table" && continuesTable(right)) return true;
  if (left.type === "blockquote" && right.type === "blockquote") return true;
  return !opensAfterBlock(left, right) && endsInParagraph(left);
}

/** The typed blocks and footnote definitions being written in a list item that is not spread,
 *  with no quote between: their lines are the item's, so a blank line between two of their blocks
 *  spreads it. */
const inTightItem = new WeakSet<object>();

/** Records whether `node`, a typed block or footnote definition about to be written in `parent`,
 *  stands in a list item that is not spread with no quote between. The handlers that write those
 *  nodes call it, so the GFM task handler stays the one that writes a list item. */
export function noteTightItemContainer(node: object, parent: Block | undefined): void {
  if (parent === undefined) return;
  if ((parent.type === "listItem" && parent.spread !== true) || inTightItem.has(parent)) {
    inTightItem.add(node);
  }
}

/** The blank lines after `item`, in a list in a quote outside any definition, where it ends in a
 *  footnote definition, before `next`: those lines are the definition's. */
function afterDefinitionItem(scope: Scope, item: Block, next: Block | undefined): number {
  if (item.spread === true && !spreadByItsOwnLines(item, true, scope.nested)) {
    return isContainer(next) ? 1 : 2;
  }
  if (
    next === undefined ||
    isContainer(next) ||
    next.type === "listItem" ||
    endsInClosedList(lastChild(item))
  ) {
    return 0;
  }
  return 1;
}

function definitionEndsItem(scope: Scope, item: Block | undefined): boolean {
  return scope.quotes > 0 && !scope.definition && lastChild(item)?.type === "footnoteDefinition";
}

/** What the reader reads blank lines after `list`, before `next`, as spacing, and how many it
 *  takes there; none where they space nothing or what they space is spread without them. */
function spacingAfterList(scope: Scope, list: Block, next: Block): [Block | undefined, number] {
  const container = isContainer(next);
  let spaced: Block | undefined;
  let blanks = 1;
  if (scope.quotes > 0 && scope.definition && container) {
    spaced = spacedAfter(list, false);
  } else if (scope.quotes > 0 && scope.definition) {
    // The quote stands inside the definition when the definition has fewer quotes around it.
    spaced = spacedAfter(list, scope.quotesAtDefinition === scope.quotes);
    blanks = 2;
  } else if (scope.quotes > 0 && (container || scope.quotedTyped)) {
    spaced = spacedAfter(list, true);
    // In a typed block inside the quote, a quote the last item ends in takes one blank line.
    if (scope.quotedTyped && lastChild(lastChild(spaced))?.type === "blockquote") blanks = 2;
  } else if (scope.quotes > 0) {
    spaced = spacedAfter(list, true);
    blanks = 2;
  } else if (scope.definition && container) {
    spaced = spacedAfter(list, false);
  }
  if (
    spaced === undefined ||
    spreadByItsOwnLines(spaced, scope.quotes > 0 && !scope.definition, scope.nested)
  ) {
    return [undefined, 0];
  }
  return [spaced, blanks];
}

/** The blank lines after `list`, before `next`, in `parent`, where the reader's count decides
 *  them; undefined where any count spaces nothing and the other rules decide. */
function afterList(scope: Scope, list: Block, next: Block, parent: Block): number | undefined {
  const last = lastChild(list);
  if (definitionEndsItem(scope, last)) return afterDefinitionItem(scope, last as Block, next);
  // In a definition outside a quote, the reader ends an empty item at a blank line after it, so
  // after a list that ends in one the line spreads the item holding the list: a spread item
  // writes it, as outside a definition.
  if (
    scope.definition &&
    scope.quotes === 0 &&
    parent.type === "listItem" &&
    parent.spread === true &&
    holdsOnlyAnEmptyParagraph(spacedAfter(list, false))
  ) {
    return undefined;
  }
  const [spaced, spacing] = spacingAfterList(scope, list, next);
  if (spaced?.spread === true) return spacing;
  // A blank line inside a definition can spread the list item around it even when the next
  // block interrupts its list. No such line is needed to separate those blocks.
  const blankSpreads =
    (spaced !== undefined && spacing === 1) ||
    (scope.definition &&
      (scope.typed || scope.nested) &&
      scope.quotes === 0 &&
      spacedAfter(list, false).spread !== true);
  const opens = isList(next) || opensAfterParagraph(next) || !endsInParagraph(list);
  if (opens && blankSpreads) return 0;
  return undefined;
}

/** The blank lines between two items of a list in a quote or a footnote definition. */
function betweenItems(scope: Scope, item: Block, next: Block): number | undefined {
  const last = lastChild(item);
  if (scope.definition) {
    if (scope.quotes > 0 && isList(last)) {
      // The lines are the inner list's, spacing what they would after its last item there.
      const spaced = spacedAfter(last as Block, scope.quotesAtDefinition === scope.quotes);
      return spaced.spread === true ? 2 : 0;
    }
    return item.spread === true && !spreadByItsOwnLines(item, false, false) ? 1 : 0;
  }
  if (definitionEndsItem(scope, item)) return afterDefinitionItem(scope, item, next);
  if (scope.quotes > 0 && isList(last)) {
    const spaced = spacedAfter(last as Block, true);
    return spaced.spread === true && !spreadByItsOwnLines(spaced, true, true) ? 2 : 0;
  }
  return undefined;
}

export const quotedListSpacingJoin: Join = (left, right, parent, state) => {
  const scope = scopeOf(state);
  const leftBlock = left as Block;
  const rightBlock = right as Block;
  const inTightFlow =
    (parent.type === "listItem" && (parent as Block).spread !== true) || inTightItem.has(parent);
  if (scope.quotes > 0 || scope.definition) {
    // In a quote, the blank lines after an item's footnote definition are the definition's: one
    // keeps a later paragraph out of it, and two spread the item.
    if (
      scope.quotes > 0 &&
      !scope.definition &&
      parent.type === "listItem" &&
      left.type === "footnoteDefinition" &&
      endsInParagraph(lastChild(leftBlock)) &&
      !opensAfterParagraph(rightBlock)
    ) {
      return parent.spread === true ? 2 : 1;
    }
    if (parent.type === "list" && left.type === "listItem" && right.type === "listItem") {
      return betweenItems(scope, leftBlock, rightBlock);
    }
    if (left.type === "list") {
      const after = afterList(scope, leftBlock, rightBlock, parent as Block);
      if (after !== undefined) return after;
    }
  }
  if (inTightFlow) return itemBlocksNeedBlankLine(leftBlock, rightBlock) ? 1 : 0;
};

/** The blank lines that end `node`, a quote or a typed block inside one, whose blocks end in a
 *  list that only they spread; `atFence` is whether a typed block's closing fence follows them
 *  in a quote. */
export function endingQuotedListBlanks(node: Block, state: State, atFence: boolean): string {
  const scope = scopeOf(state);
  const list = lastChild(node);
  if (scope.definition || scope.quotes === 0 || !isList(list)) return "";
  const spaced = spacedAfter(list as Block, true);
  if (spaced.spread !== true || spreadByItsOwnLines(spaced, true, scope.nested)) return "";
  const item = lastChild(spaced);
  return atFence && lastChild(item)?.type === "blockquote" ? "\n\n\n" : "\n\n";
}

/** Whether `block`, a quote, opens with a list that cannot interrupt a paragraph, directly or in a
 *  quote it opens with. */
function opensWithListAfterParagraph(block: Block): boolean {
  const first = block.children?.[0];
  if (isList(first)) return !opensAfterParagraph(first as Block);
  return first?.type === "blockquote" && opensWithListAfterParagraph(first);
}

/** mdast-util-to-markdown's quote handler, with the lines that end its list. In a tight item, a
 *  quote right after text opens with a line of its prefix alone where its first list could not
 *  interrupt a paragraph: the reader still holds the item's paragraph open on the quote's first
 *  line, and reads such a list there as more text. */
const blockquote: Handle = (node, parent, state, info) => {
  const exit = state.enter("blockquote");
  try {
    const tracker = state.createTracker(info);
    tracker.move("> ");
    tracker.shift(2);
    // A quote that is a typed block's last block ends at that block's fence.
    const atFence =
      scopeOf(state).quotedTyped &&
      parent?.type === "containerDirective" &&
      parent.children.at(-1) === node;
    const siblings = (parent?.children ?? []) as readonly Block[];
    const before = siblings[siblings.indexOf(node as Block) - 1];
    const opensBlank =
      parent?.type === "listItem" &&
      parent.spread !== true &&
      endsInParagraph(before) &&
      opensWithListAfterParagraph(node as Block);
    if (opensBlank) tracker.move("\n> ");
    const flow =
      (opensBlank ? "\n" : "") +
      state.containerFlow(node, tracker.current()) +
      endingQuotedListBlanks(node, state, atFence);
    return state.indentLines(flow, (line, _index, blank) => `>${blank ? "" : " "}${line}`);
  } finally {
    exit();
  }
};

export const quotedListSpacingHandlers = { blockquote };

/** Whether `node`, a block `parent` holds, is the only block a spread list item writes, so the
 *  line that spreads the item must stand inside it. */
export function itemWritesOnly(node: Block, parent: Block | undefined): boolean {
  if (parent?.type !== "listItem" || parent.spread !== true) return false;
  const written = writtenBlocks(parent);
  return written.length === 1 && written[0] === node;
}

/** Whether the blocks being written stand in a list item with no quote between, where a line
 *  holding only their prefix is a blank line of that item. */
export function inItemBelowQuotes(state: State): boolean {
  return state.stack.lastIndexOf("listItem") > state.stack.lastIndexOf("blockquote");
}
