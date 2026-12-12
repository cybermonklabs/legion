import { extendListItemSchemaForTask } from "@milkdown/preset-gfm";
import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { withBlockIdSpec } from "./editor/schema/block-ids";

/** Whether `item` opens with a paragraph that holds nothing, which the preset's paragraph writer
 *  writes as nothing: the live editor leaves out the preset's preserved-line plugin
 *  (`PRESET_REMARK_PLUGINS` in ./lib.ts), and the headless engine registers none. */
function opensWithEmptyParagraph(item: ProseMirrorNode): boolean {
  const first = item.firstChild;
  return first?.type.name === "paragraph" && first.content.size === 0;
}

/** Whether a node of type `name` is a bullet list or an ordered list. */
function isListType(name: string | undefined): boolean {
  return name === "bullet_list" || name === "ordered_list";
}

/** `item` without its first child, the empty paragraph it opens with. */
function withoutEmptyParagraph(item: ProseMirrorNode): ProseMirrorNode {
  return item.copy(item.content.cut(item.child(0).nodeSize));
}

/** Whether `item` is a task whose first child is an empty paragraph and that holds a block after
 *  it: the shape Tab makes when it moves an item into an emptied task, and the shape a task over
 *  a block takes when its words are deleted. */
function isEmptiedTaskOverABlock(item: ProseMirrorNode): boolean {
  return item.attrs.checked != null && opensWithEmptyParagraph(item) && item.childCount > 1;
}

/**
 * Whether `item` writes its second block on its marker's line, without its empty first paragraph.
 * Its first child must be an empty paragraph, and its second child any block but a list, or a
 * bullet list, or an ordered list that starts at 1, whose first item's first line holds more than
 * list markers (`firstLineHoldsMarkersAlone`).
 *
 * The empty paragraph is written as nothing, so an item that wrote its second block on the next
 * line would have its marker alone on its first line, and a bare marker breaks the item in three
 * ways.
 * CommonMark lets a list item begin with at most one blank line, so a bare marker followed by a
 * blank line is an empty item that has ended: the blank line a spread item writes between its
 * blocks, the one remark writes between a paragraph and the next, and the one before a setext
 * heading, the form remark writes for a heading of level 1 or 2 that holds a line break, each
 * leave the next block outside the item.
 * A bare marker also interrupts no paragraph: under another item's words, as in
 * `* p\n  *\n    ## x`, the marker reads back as more of those words and the block as a block of
 * the outer item, and a blank line written before the marker to keep it a marker spreads the
 * outer item.
 * On the marker's line, the block's first line holds its own syntax, a heading's marks, a quote's
 * `>`, a fence or a paragraph's words, so the line interrupts a paragraph, and remark writes no
 * blank line before the item's first block. Both readers read an item that opens with any block
 * but a paragraph as holding an empty paragraph first, so the item reads back as it was; an empty
 * paragraph before a paragraph is the one no Markdown carries, and the two read back as one.
 * A list whose item opens with a rule is written with the other bullet, as remark writes every
 * such list, since `* ***` would read back as a rule.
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
 * `sublistOnMarkerLineSchema` writes a task whose first child is an empty paragraph and that holds
 * a block after it as a plain item, so this rule takes it as any other item, also as the first
 * item of a sublist.
 * A task's box cannot stand before a line break: remark's task writer puts the box after the
 * marker, and with nothing after the marker the box lands at the start of the next line.
 * No Markdown reads an empty task back as a task.
 */
function writesSecondBlockOnMarkerLine(item: ProseMirrorNode): boolean {
  if (!opensWithEmptyParagraph(item)) return false;
  const second = item.maybeChild(1);
  if (second === null) return false;
  if (!isListType(second.type.name)) return true;
  const first =
    second.type.name === "bullet_list" || second.attrs.order === 1 ? second.firstChild : null;
  return first !== null && !firstLineHoldsMarkersAlone(first);
}

/**
 * Whether the first line `item` writes holds list markers alone: the item opens with an empty
 * paragraph and does not write its second block on its marker's line
 * (`writesSecondBlockOnMarkerLine`), so nothing follows its marker on that line.
 * An item that writes a block there holds the block's first line after its marker, so an empty
 * item over a sublist whose first item is such an item writes `* * ## x`.
 * The two functions call each other one list level deeper each time, so the document's depth
 * bounds them.
 */
function firstLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  return opensWithEmptyParagraph(item) && !writesSecondBlockOnMarkerLine(item);
}

/**
 * The task-aware list item, with two changes to how it is written.
 * A task whose first child is an empty paragraph and that holds a block after it is written as a
 * plain item (`writesSecondBlockOnMarkerLine` says why); every other task is written as the preset
 * writes it.
 * Where `writesSecondBlockOnMarkerLine` holds, it hands remark the item without its empty first
 * paragraph, and remark writes the second block's first line after the item's marker, as in
 * `* ## x`, `* > q`, `* x\\\n  a\n  -` and `* P\n  * * B`.
 * It changes only what is written: the document keeps the item's empty first paragraph.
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
          const item = isEmptiedTaskOverABlock(node)
            ? node.type.create({ ...node.attrs, checked: null }, node.content, node.marks)
            : node;
          spec.toMarkdown.runner(
            state,
            writesSecondBlockOnMarkerLine(item) ? withoutEmptyParagraph(item) : item
          );
        },
      },
    };
  }
);

/**
 * remark-stringify `join` rule: one blank line between a list item's paragraph that holds text and
 * the list right after it, when that list cannot interrupt a paragraph.
 * A tight item writes its blocks on consecutive lines.
 * A paragraph holding text takes the next line as more of its text, unless that line opens a
 * block that can interrupt a paragraph.
 * An empty paragraph takes no lazy line, so a list after it opens on the next line.
 * An empty item may begin with only one blank line, so a blank line after its empty paragraph
 * would end the item and move the list out of it.
 * The rule acts before two kinds of list alone, the two that cannot interrupt a paragraph.
 * One is an ordered list that starts at a number other than 1.
 * The other is a list whose first item's first line is a bare marker: an item that still opens
 * with an empty paragraph, followed by nothing or by a list. An item `sublistOnMarkerLineSchema`
 * writes on its marker's line reaches remark without its empty paragraph, so it opens with its
 * block or its list, and is not of this kind.
 * On the line after the paragraph's text, such a list would read back as more of that text, or
 * with `-` as a setext underline that makes the paragraph a heading.
 * The blank line keeps the list a list, and the item then reads back spread.
 * The block before the list must be the paragraph itself, not a list or a quote that ends in one.
 * `./lib` and `./lib-headless` install it.
 */
export const nonInterruptingSublistJoin: NonNullable<RemarkStringifyOptions["join"]>[number] = (
  left,
  right,
  parent
) => {
  if (parent.type !== "listItem" || left.type !== "paragraph" || right.type !== "list") return;
  // Milkdown's serializer leaves `children` off a paragraph it closed with nothing in it.
  if (!left.children?.length) return;
  if (right.ordered && (right.start ?? 1) !== 1) return 1;
  // The first item's first line is a bare marker when it still opens with an empty paragraph.
  // `sublistOnMarkerLineSchema` hands remark an item that writes its block or its list on the
  // marker's line without its empty paragraph, so it opens with that here and takes no blank line.
  const opening = right.children.at(0)?.children.at(0);
  if (opening?.type === "paragraph" && !opening.children?.length) return 1;
};
