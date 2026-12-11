import { extendListItemSchemaForTask } from "@milkdown/preset-gfm";
import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { withBlockIdSpec } from "./editor/schema/block-ids";
import { headingChildrenAsWritten } from "./hard-break-before-html";

/** A remark-stringify `join` rule. */
type Join = NonNullable<RemarkStringifyOptions["join"]>[number];

/** A node of a container's flow, as remark hands it to a `join` rule. */
type FlowNode = Parameters<Join>[0];

/** Whether `node` is a paragraph that the writer writes as nothing. One that holds nothing is: the
 *  preset's paragraph writer writes it so, since the live editor leaves out the preset's
 *  preserved-line plugin (`PRESET_REMARK_PLUGINS` in ./lib.ts) and the headless engine registers
 *  none. So is one that holds hard breaks alone: the writer writes a paragraph's final run of hard
 *  breaks as nothing (./hard-break-before-html.ts), as the Go renderer's `asWritten` drops it
 *  before its list writer asks whether a paragraph is empty. A soft line break (a hard break with
 *  `isInline`) is written as a line ending, so a paragraph holding one is not empty. */
function isEmptyParagraph(node: ProseMirrorNode | null | undefined): boolean {
  if (node?.type.name !== "paragraph") return false;
  for (let index = 0; index < node.childCount; index++) {
    const child = node.child(index);
    if (child.type.name !== "hardbreak" || child.attrs.isInline === true) return false;
  }
  return true;
}

/** Whether `item` opens with a paragraph that the writer writes as nothing (`isEmptyParagraph`). */
function opensWithEmptyParagraph(item: ProseMirrorNode): boolean {
  return isEmptyParagraph(item.firstChild);
}

/** Whether a node of type `name` is a bullet list or an ordered list. */
function isListType(name: string | undefined): boolean {
  return name === "bullet_list" || name === "ordered_list";
}

/** `item` without its first child, the empty paragraph it opens with, written as a plain item if
 *  it was a task (`isEmptiedTaskBeforeBlock`). A sub-item can lose its empty paragraph before its
 *  own runner sees it (`withSpreadSubItemsOnMarkerLine`), so that path clears `checked` here. */
function withoutEmptyParagraph(item: ProseMirrorNode): ProseMirrorNode {
  const content = item.content.cut(item.child(0).nodeSize);
  return item.attrs.checked == null
    ? item.copy(content)
    : item.type.create({ ...item.attrs, checked: null }, content, item.marks);
}

/** Whether `item` is a task that holds another block after a first paragraph written as nothing:
 *  the shape a task takes when its words are deleted, and the shape Tab makes when it moves an
 *  item into such a task. Milkdown's paragraph writer drops its last hard break, even a soft line
 *  break (`serializeText` in @milkdown/preset-commonmark); any earlier soft break writes text,
 *  while hard breaks alone are written as nothing (`isEmptyParagraph`). */
function isEmptiedTaskBeforeBlock(item: ProseMirrorNode): boolean {
  if (item.attrs.checked == null || item.childCount < 2) return false;
  const first = item.firstChild;
  if (first?.type.name !== "paragraph") return false;
  for (let index = 0; index < first.childCount; index++) {
    const child = first.child(index);
    if (
      child.type.name !== "hardbreak" ||
      (child.attrs.isInline === true && index < first.childCount - 1)
    )
      return false;
  }
  return true;
}

/**
 * Whether `item` writes its second block on its marker's line, without its empty first paragraph.
 * Its first child must be an empty paragraph, and its second child one of these:
 * - a heading, of any level;
 * - a bullet list, or an ordered list that starts at 1, whose first item's first line holds more
 *   than list markers (`firstLineHoldsMarkersAlone`).
 *
 * The empty paragraph is written as nothing, so an item that writes its second block on the next
 * line has its marker alone on its first line, and a bare marker interrupts no paragraph: under
 * another item's words, as in `* p\n  *\n    ## x`, the marker reads back as more of those words
 * and the heading as a block of the outer item, unless a blank line stands before the marker:
 * `nonInterruptingSublistJoin` writes one there, and the outer item then reads back spread.
 * On the marker's line, the heading's first line holds the heading's marks or text, so the line
 * interrupts a paragraph, and remark writes no blank line before the item's first block.
 *
 * A sublist's first line interrupts a paragraph only where both conditions on the list hold,
 * because CommonMark decides once per line whether the line interrupts a paragraph.
 * So in `* P\n  * *`, the outer marker interrupts the paragraph `P`, but the inner marker has
 * nothing after it and cannot: the line reads back as an item that holds the text `*`.
 * An ordered list that starts at another number cannot either, so `* P\n  * 2. B` reads back as
 * an item that holds the text `2. B`.
 * The condition on the first item also keeps this writer from writing `* * *`, which reads back
 * as a rule.
 *
 * A task is no exception.
 * `sublistOnMarkerLineSchema` writes a task that holds another block after an empty first
 * paragraph as a plain item (`isEmptiedTaskBeforeBlock`), whatever that block is, so this rule
 * and every other rule of this module take it as any other item, also as the first item of a
 * sublist.
 * A task's box cannot stand before a line break: remark's task writer puts the box after the
 * marker, and with nothing after the marker the box lands at the start of the next line, where
 * both readers read it, and the block after it, outside the item.
 * No Markdown reads an empty task back as a task.
 * The Go renderer writes every task whose first paragraph is empty as a plain item, whatever
 * follows that paragraph (render.go, `list`).
 *
 * It copies `list` in the Go renderer (packages/envoy/internal/dispatch/pmdoc/render.go), which
 * writes an empty first paragraph as nothing (`opensWithUnwrittenParagraph`) and the next block
 * on the marker's line, but a list only where its `writesSublistOnMarkerLine` holds, which the
 * condition on a list here copies.
 * Go writes every other list on the line after a bare marker line, but for the first item of a
 * list right after a table's last row (`listAfterTable`), which this writer copies
 * (`opensListRightAfterTable`).
 * This writer writes a heading and such a sublist on the marker's line, and the block of a spread
 * first sub-item under an item's words (`withSpreadSubItemsOnMarkerLine`).
 * Before any other block, such as a code block or a footnote definition, an empty first paragraph
 * keeps a bare marker line, with the block on the line after it: `nonInterruptingSublistJoin`
 * writes no blank line between them, and a blank line before the marker when the item opens a
 * sublist under an item's words.
 */
function writesSecondBlockOnMarkerLine(item: ProseMirrorNode): boolean {
  if (!opensWithEmptyParagraph(item)) return false;
  const second = item.maybeChild(1);
  if (second?.type.name === "heading") return true;
  const first =
    second?.type.name === "bullet_list" ||
    (second?.type.name === "ordered_list" && second.attrs.order === 1)
      ? second.firstChild
      : null;
  return first !== null && !firstLineHoldsMarkersAlone(first);
}

/**
 * Whether the first line `item` writes holds list markers alone: the item opens with an empty
 * paragraph and does not write its second block on its marker's line
 * (`writesSecondBlockOnMarkerLine`), so nothing follows its marker on that line.
 * An item that writes a heading there holds the heading's first line after its marker, so an
 * empty item over a sublist whose first item is such an item writes `* * ## x`.
 * The Go renderer's `firstLineHoldsMarkersAlone` (render.go) takes such an item only where its
 * empty paragraph stands alone or before a list: Go writes every other block after an empty first
 * paragraph on the marker's line, where this writer leaves the marker alone on its line before
 * any block but a heading.
 * The two functions call each other one list level deeper each time, so the document's depth
 * bounds them.
 */
function firstLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  return opensWithEmptyParagraph(item) && !writesSecondBlockOnMarkerLine(item);
}

/**
 * The open mdast nodes of Milkdown's serializer, with the fields this module reads.
 * `SerializerState` is a `Stack` (`@milkdown/transformer`), which keeps them in `elements`,
 * innermost last, each with its type, the nodes written into it so far (`children`, absent
 * before the first) and the props it was opened with (`props`, which a list item's runner opens
 * with its `spread`).
 * A runner is handed no parent of the node it writes, and this stack is the one record of where
 * that node stands; `Stack` declares it protected, so it is read through this type.
 */
interface OpenMdastNodes {
  readonly elements: readonly {
    readonly type: string;
    readonly children?: readonly { readonly type: string }[];
    readonly props: { readonly spread?: unknown };
  }[];
}

/**
 * Whether `item` opens with an empty paragraph followed by another block, and is the first item of
 * a list that stands on the line right after a table's last row: in the list item around that
 * list, the block right before it is a table, and that item is tight, so remark writes the two on
 * consecutive lines (`joinDefaults` in mdast-util-to-markdown).
 * Where `writesSecondBlockOnMarkerLine` does not hold, `item` would write its marker alone on that
 * line, and the block on the lines after it.
 * A marker alone interrupts no paragraph, and goldmark, whose block parser Go's reader keeps,
 * reads the table as a paragraph first, so Go's reader would take that line as one more row of
 * the table, and it refuses the document.
 * With the block's first line on its marker's line, as `* *`, `1. *` or a code fence after `*`,
 * the marker has something after it and interrupts the table, and both readers read the item there
 * holding the block.
 * A list's first item there stands after no table and keeps its bare marker, so the line holds two
 * markers at most, which is no thematic break.
 * `state` is the serializer whose list runner opened that list and calls `item`'s runner: the
 * innermost open mdast node is that list, which holds no item yet when `item` is its first, and
 * the one around it is the list item that holds the list.
 * An item that holds only its empty paragraph has no block to write there, and
 * `nonInterruptingSublistJoin` puts a blank line before its list instead (`continuesTable`).
 * It copies `listAfterTable` in the Go renderer (`list` and `itemBlocks` in render.go), which
 * takes the marker-line form under any marker; Go writes any other block after an empty first
 * paragraph on the marker's line wherever it stands.
 */
function opensListRightAfterTable(state: unknown, item: ProseMirrorNode): boolean {
  if (!opensWithEmptyParagraph(item) || item.childCount < 2) return false;
  const { elements } = state as OpenMdastNodes;
  const list = elements.at(-1);
  const around = elements.at(-2);
  return (
    list?.type === "list" &&
    !list.children?.length &&
    around?.type === "listItem" &&
    around.props.spread === false &&
    around.children?.at(-1)?.type === "table"
  );
}

/**
 * Whether `item`, the first item of a sublist right after a paragraph that holds words, is spread
 * and holds an empty paragraph and then a block other than a paragraph or a list.
 * Left as it is, it would write its marker alone on its line, which interrupts no paragraph, so
 * `nonInterruptingSublistJoin` would put a blank line between the words and the sublist.
 * A task is no exception: `withoutEmptyParagraph` clears its checked state too, so it reaches
 * remark as a plain item even when its empty paragraph is cut before its own runner sees it.
 */
function spreadAndOpensWithBlock(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.spread === true &&
    opensWithEmptyParagraph(item) &&
    second !== undefined &&
    second !== "paragraph" &&
    !isListType(second)
  );
}

/**
 * `item` with the empty first paragraph cut from the first item of each sublist that stands right
 * after one of its paragraphs that holds words, where that first item is spread and opens with
 * another block (`spreadAndOpensWithBlock`).
 * remark then writes the block's first line on that item's marker line, as the Go renderer writes
 * an empty first paragraph before any block (`opensWithUnwrittenParagraph` in
 * packages/envoy/internal/dispatch/pmdoc/render.go): `* P\n  * > q\n\n    y`.
 * A marker with words after it interrupts a paragraph, so the line reads back as the sublist's
 * first item, right after the words with no blank line between them, and both readers read an
 * item that opens with a block as holding an empty paragraph first.
 * A tight such item keeps its bare marker line, after the blank line `nonInterruptingSublistJoin`
 * writes.
 * A rule there is written with the other bullet, as remark writes every list whose item opens with
 * a rule.
 * Every other item is returned as it is.
 */
function withSpreadSubItemsOnMarkerLine(item: ProseMirrorNode): ProseMirrorNode {
  let content = item.content;
  item.forEach((child, _offset, index) => {
    const before = index > 0 ? item.child(index - 1) : null;
    const first = child.firstChild;
    if (
      before?.type.name === "paragraph" &&
      !isEmptyParagraph(before) &&
      isListType(child.type.name) &&
      first !== null &&
      spreadAndOpensWithBlock(first)
    ) {
      const sublist = child.copy(child.content.replaceChild(0, withoutEmptyParagraph(first)));
      content = content.replaceChild(index, sublist);
    }
  });
  return content === item.content ? item : item.copy(content);
}

/**
 * The task-aware list item, with four changes to how it is written.
 * A task that holds another block after an empty first paragraph is written as a plain item
 * (`isEmptiedTaskBeforeBlock`; `writesSecondBlockOnMarkerLine` says why), which the changes below
 * then take as any other item; every other task is written as the preset writes it.
 * Where `writesSecondBlockOnMarkerLine` holds, it hands remark the item without its empty first
 * paragraph, and remark writes the heading or the sublist's first line after the item's marker,
 * as in `* ## x`, `* x\\\n  a\n  -` and `* P\n  * * B`.
 * It changes only what is written: the document keeps the item's empty first paragraph.
 * The browser and the Go reader both read an item that opens with a heading or a list as holding
 * an empty paragraph first, so the item reads back as it was.
 * Where `opensListRightAfterTable` holds, it hands remark the item without its empty first
 * paragraph too, so that no marker stands alone on the line right after a table's last row.
 * A spread first sub-item that opens with another block after the item's words is handed to
 * remark without its empty paragraph (`withSpreadSubItemsOnMarkerLine`).
 * It keeps block ids, as `blockIdSchemas` does for every other block.
 * `./lib` installs it right after the block-id plugins, and `./proof-schema`, which builds
 * `./lib-headless`'s schema, right after the block-id schemas.
 */
export const sublistOnMarkerLineSchema = extendListItemSchemaForTask.extendSchema(
  (previous) => (ctx) => {
    const spec = withBlockIdSpec(previous(ctx));
    return {
      ...spec,
      toMarkdown: {
        ...spec.toMarkdown,
        runner(state, node) {
          const item = isEmptiedTaskBeforeBlock(node)
            ? node.type.create({ ...node.attrs, checked: null }, node.content, node.marks)
            : node;
          const written =
            writesSecondBlockOnMarkerLine(item) || opensListRightAfterTable(state, item)
              ? withoutEmptyParagraph(item)
              : item;
          spec.toMarkdown.runner(state, withSpreadSubItemsOnMarkerLine(written));
        },
      },
    };
  }
);

/** An inline node, as far as `holdsBreak` reads it. */
interface Phrasing {
  readonly type: string;
  readonly children?: readonly Phrasing[];
  readonly value?: unknown;
}

/** Whether `nodes` hold a hard break, directly or inside a mark. */
function holdsBreak(nodes: readonly Phrasing[]): boolean {
  return nodes.some((node) => node.type === "break" || holdsBreak(node.children ?? []));
}

/** Whether inline nodes force a level-1 or level-2 heading to be setext: a break node or a
 *  literal line ending, as remark's `formatHeadingAsSetext` checks. */
function holdsLineEnding(nodes: readonly Phrasing[]): boolean {
  return nodes.some(
    (node) =>
      node.type === "break" ||
      (typeof node.value === "string" && /[\r\n]/.test(node.value)) ||
      holdsLineEnding(node.children ?? [])
  );
}

/** Whether `node`, a node of the tree Milkdown's serializer hands remark, is a paragraph that the
 *  writer writes as nothing (`isEmptyParagraph` says why): it holds nothing, where Milkdown's
 *  serializer leaves `children` off, or hard breaks alone, which Milkdown writes as `break` nodes,
 *  less the paragraph's last. Milkdown writes a soft line break as a text, so a paragraph holding
 *  one is not empty. */
function isEmptyMdastParagraph(
  node:
    | { readonly type: string; readonly children?: readonly { readonly type: string }[] }
    | undefined
): boolean {
  return (
    node?.type === "paragraph" && (node.children ?? []).every((child) => child.type === "break")
  );
}

/**
 * Whether `block`, a list, a list item or a quote, ends in a paragraph that holds text, directly
 * or in a list or a quote it ends in: a line of text right after it would be a lazy line of that
 * paragraph. It copies `blockEndsInParagraph` in the Go renderer (render_list_spacing.go).
 */
function endsInParagraph(block: FlowNode): boolean {
  switch (block.type) {
    case "list":
    case "listItem":
    case "blockquote": {
      const last = block.children.at(-1);
      return last !== undefined && endsInParagraph(last);
    }
    case "paragraph":
      return !isEmptyMdastParagraph(block);
    default:
      return false;
  }
}

/**
 * Whether `block` is a list whose last item holds only a paragraph that the writer writes as
 * nothing (`isEmptyMdastParagraph`), which remark writes as its marker alone, a task's box left off
 * too. It copies `endsInEmptyItem` in the Go renderer (render_list_spacing.go).
 */
function endsInEmptyItem(block: FlowNode): boolean {
  if (block.type !== "list") return false;
  const last = block.children.at(-1);
  return last?.children.length === 1 && isEmptyMdastParagraph(last.children[0]);
}

/**
 * Whether `block`, written on the line right after a quote or a list, opens there as itself.
 * A list does, whatever its first line holds, since only a paragraph of the same block takes that
 * line as its own text; a table does not, since after a container its header row reads as one
 * more line of the paragraph the container ends in; a heading does where it is written on one
 * line, holding no hard break after the `root` handler's pass takes its final run off
 * (`headingChildrenAsWritten` in ./hard-break-before-html); and so do a quote, a code block
 * (which remark writes fenced), a rule, a footnote definition and a typed block, whatever they hold.
 * It copies `opensAfterBlock` in the Go renderer (render_list_spacing.go) for a quote or a list
 * before `block`, with `opensAfterParagraphAlone`.
 */
function opensAfterContainer(block: FlowNode): boolean {
  if (block.type === "heading") return !holdsBreak(headingChildrenAsWritten(block));
  switch (block.type as string) {
    case "list":
    case "blockquote":
    case "code":
    case "thematicBreak":
    case "footnoteDefinition":
    case "containerDirective":
      return true;
    default:
      return false;
  }
}

/**
 * Whether `block`'s first line, written on the line right after a table's last row, would read
 * back as more of the table rather than as `block`: a paragraph's text, or the text of a heading
 * remark writes setext (a level-one or level-two heading still holding a hard break after the
 * `root` handler's pass takes its final run off, as `headingChildrenAsWritten` reads it), which
 * both readers read as a row; another table's header row, a row too; an ordered list starting past 1, which
 * interrupts no paragraph and which Go's reader refuses there; and a list whose first item holds
 * only an empty paragraph, which remark writes as its marker alone (a task's box left off too),
 * which interrupts no paragraph either.
 * goldmark, whose block parser Go's reader keeps, reads the table as a paragraph first, so Go's
 * reader takes such a marker as one more row of the table, and refuses the document.
 * Every other block opens there: a list whose first item opens with an empty paragraph and another
 * block writes that block on its marker's line (`opensListRightAfterTable`).
 * It copies `continuesTable` in the Go renderer (render_list_spacing.go), but for one case: Go
 * writes a lone `-` there where no text stands before the table, which both readers read as an
 * empty item, and this writer writes `*`, which Go's reader refuses there too.
 */
function continuesTable(block: FlowNode): boolean {
  switch (block.type) {
    case "paragraph":
    case "table":
      return true;
    case "heading":
      return block.depth <= 2 && holdsBreak(headingChildrenAsWritten(block));
    case "list": {
      if (block.ordered && (block.start ?? 1) !== 1) return true;
      const first = block.children[0];
      const only = first?.children.length === 1 ? first.children[0] : undefined;
      return isEmptyMdastParagraph(only);
    }
    default:
      return false;
  }
}

/**
 * remark-stringify `join` rule for the lines between a list item's blocks.
 * remark writes a tight item's blocks on consecutive lines and a spread item's with one blank line
 * between them, and always one between two paragraphs (`joinDefaults` in mdast-util-to-markdown).
 * The rule changes that where the line remark writes would end the item early, read a block back
 * as part of another, or spread a tight item before a heading written ATX after the `root` pass.
 *
 * After the item's empty first paragraph it writes no blank line, before any block.
 * That paragraph is written as nothing, so the item's marker stands alone on its line and the
 * next block opens on the line after it.
 * CommonMark lets a list item begin with at most one blank line, and the bare marker's line is
 * that one, so a blank line after it would end the item at its marker, and every later block of
 * the item would read back outside it: `* Zed\n*\n\n  *` reads back as three items of one list,
 * `* Zed\n*\n\n  2. Kid` as an ordered list after the outer one, and `*\n\n  ```\n  x\n  ```\n\n  * c`
 * as an empty item, then a code block and a list.
 * Enter at the end of a spread item's words makes the new item spread too.
 * The blank lines between the item's later blocks stay, so a spread item that holds two blocks
 * after that paragraph still reads back spread, as the Go renderer's writing of it does: Go
 * writes the block after an empty first paragraph on the marker's line, or a list it cannot
 * write there on the line after the marker with no blank line between them (`list` in
 * packages/envoy/internal/dispatch/pmdoc/render.go).
 * Before a paragraph, the empty one is not kept: `*\n  y` reads back as an item that opens with
 * `y`, as Go's `- y` does.
 * A task is no exception: `sublistOnMarkerLineSchema` hands remark every task that holds a block
 * after a first paragraph written as nothing as a plain item (`isEmptiedTaskBeforeBlock`).
 *
 * Between a quote or a list that ends in a paragraph holding text (`endsInParagraph`) and a block
 * that cannot open on the line right after it (`opensAfterContainer`), it writes one blank line,
 * and one between two quotes.
 * The heading checks in `opensAfterContainer` and `continuesTable` read `headingChildrenAsWritten`:
 * no children where Milkdown leaves them off, and otherwise already without the final run the
 * `root` handler's pass takes off before any block is written.
 * On the line right after that paragraph, the block's first line would read back as a lazy line of
 * its text (`    > q\n    y` reads back as a quote holding `q y`), and a quote right after a quote
 * would read back as more of it.
 * A spread item writes that blank line already, so the rule changes a tight one alone, which then
 * reads back with the spread both readers give the Go renderer's writing of it: spread, but in a
 * quote where the blank line follows a sublist.
 * It copies that case of `itemBlocks` in the Go renderer (render.go):
 * `!opensAfterBlock(previous, child) && blockEndsInParagraph(previous)`, and
 * `mergesIntoQuote(previous, child)`, from render_list_spacing.go.
 *
 * Between a list that ends in an empty item (`endsInEmptyItem`) and the next block of the item
 * that holds the list, it writes no blank line, before any block.
 * goldmark, whose block parser Go's reader keeps, ends every list item around an empty item at a
 * blank line after it, so the next block would read back outside the item, and Go's reader refuses
 * that Markdown (`emptyItemEndsOuterItem` in list_spacing.go); the browser's reader keeps the block
 * in the item.
 * On the line right after the empty item's bare marker, at the item's indent, every block opens as
 * the item's next block: the list ends in no paragraph that the line could continue, and the line
 * stands left of the empty item's content. `*\n  *\n  y` reads back in both readers as an item
 * holding a list of one empty item and then `y`, and `* w\n\n  *\n  y` as one holding `w` first,
 * so an empty first paragraph or words before the list make no difference.
 * The item then reads back tight where that blank line was all that spread it.
 * It copies that case of `blanksAfterList` in the Go renderer (render_list_spacing.go):
 * `frame.items > 0 && endsInEmptyItem(list)`, where `opensOnNextLine` holds for every block,
 * since the list ends in no paragraph (`endsInParagraph`).
 * The two cases Go takes before it have no copy here: a list whose last item ends in a footnote
 * definition ends in no empty item, and this writer, unlike Go's `spacingAfterList`, writes no
 * blank lines after any list to spread it in a quote or a footnote definition.
 *
 * Between a paragraph that holds text and the list right after it, it writes one blank line when
 * that list cannot interrupt a paragraph.
 * A paragraph holding text takes the next line as more of its text, unless that line opens a
 * block that can interrupt a paragraph.
 * Two kinds of list cannot.
 * One is an ordered list that starts at a number other than 1.
 * The other is a list whose first item's first line is a bare marker: an item that still opens
 * with an empty paragraph, followed by nothing or by another block, which the rule above puts on
 * the line after the marker. A bare marker interrupts no paragraph. An item
 * `sublistOnMarkerLineSchema` writes on its marker's line reaches remark without its empty
 * paragraph, so it opens with its heading or its list, or a spread item with its block
 * (`withSpreadSubItemsOnMarkerLine`), and is not of this kind.
 * On the line after the paragraph's text, such a list would read back as more of that text, or
 * with `-` as a setext underline that makes the paragraph a heading.
 * The blank line keeps the list a list, and the item then reads back spread.
 * A task's item is of that kind too: remark's task writer writes its box only before words, so an
 * empty task is a bare marker, and `sublistOnMarkerLineSchema` hands remark a task that holds a
 * block after its empty paragraph as a plain item.
 * It copies part of `itemBlocks` in the Go renderer, with `opensAfterParagraphAlone` from
 * render_list_spacing.go for its two lists. The block before the list must be the paragraph
 * itself: a list opens on the line after a quote or a list whatever its first line holds
 * (`opensAfterContainer`). Go writes the block after an empty first paragraph on the marker's line
 * unless it is a list it does not write there (`writesSublistOnMarkerLine` in render.go), so its
 * first item writes a bare marker only when it holds nothing else or opens with such a list.
 *
 * A paragraph followed by a heading with no remaining line ending needs no blank line in a tight
 * item. The `root` handler's pass in ./hard-break-before-html takes final hard breaks off before
 * any block is written, so the join reads the heading as its handler writes it: ATX without any
 * other line ending, setext when a level-1 or level-2 heading still holds one.
 *
 * Between a table and a block whose first line would read back as more of the table on the line
 * right after its last row (`continuesTable`), it writes one blank line.
 * A spread item writes that blank line already, so the rule changes a tight one alone, which then
 * reads back spread, as both readers read the Go renderer's writing of it.
 * It copies that case of `itemBlocks` in the Go renderer (render.go):
 * `previous.Type == "table" && continuesTable(child, textBeforeTable)`.
 * `./lib` and `./lib-headless` install it.
 */
export const nonInterruptingSublistJoin: Join = (left, right, parent) => {
  if (parent.type !== "listItem") return;
  if (isEmptyMdastParagraph(left)) {
    if (parent.children[0] === left) return 0;
    return;
  }
  if (left.type === "table" && continuesTable(right)) return 1;
  if (left.type === "blockquote" && right.type === "blockquote") return 1;
  if (
    (left.type === "blockquote" || left.type === "list") &&
    endsInParagraph(left) &&
    !opensAfterContainer(right)
  )
    return 1;
  if (endsInEmptyItem(left)) return 0;
  if (
    parent.spread === false &&
    left.type === "paragraph" &&
    right.type === "heading" &&
    !holdsLineEnding(headingChildrenAsWritten(right))
  )
    return 0;
  if (left.type !== "paragraph" || right.type !== "list") return;
  if (right.ordered && (right.start ?? 1) !== 1) return 1;
  // The first item's first line is a bare marker when it still opens with an empty paragraph.
  // `sublistOnMarkerLineSchema` hands remark an item that writes its heading, its list or its block
  // on the marker's line without its empty paragraph, so it opens with that here and takes no
  // blank line.
  const first = right.children.at(0);
  const opening = first?.children.at(0);
  // A task item writes its box only before words, so an empty one is a bare marker too, and
  // `sublistOnMarkerLineSchema` hands remark one that holds a block after its empty paragraph as
  // a plain item.
  if (isEmptyMdastParagraph(opening)) return 1;
};
