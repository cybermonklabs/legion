import { extendListItemSchemaForTask } from "@milkdown/preset-gfm";
import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { DERIVED_ATTRIBUTES } from "./derived-attributes";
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

/** Whether `item` is a task whose first child is an empty paragraph and whose second child is a
 *  bullet list, an ordered list or a heading: the shape Tab makes when it moves an item into an
 *  emptied task, and the shape a task over a heading takes when its words are deleted. */
function isEmptiedTaskOverSublistOrHeading(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.checked != null &&
    opensWithEmptyParagraph(item) &&
    (isListType(second) || second === "heading")
  );
}

/**
 * Whether `item` writes its second block on its marker's line, without its empty first paragraph.
 * Its first child must be an empty paragraph, and its second child one of these:
 * - a heading, of any level;
 * - a bullet list, or an ordered list that starts at 1, whose first item's first line holds more
 *   than list markers (`firstLineHoldsMarkersAlone`).
 *
 * The empty paragraph is written as nothing, so an item that writes its second block on the next
 * line has its marker alone on its first line, and a bare marker breaks the item in two ways.
 * CommonMark lets a list item begin with at most one blank line, so a bare marker followed by a
 * blank line is an empty item that has ended.
 * remark's join writes a blank line between a paragraph, an empty one too, and a setext heading,
 * the form remark writes for a heading of level 1 or 2 that holds a line break, so after a bare
 * marker such a heading reads back outside the item.
 * A bare marker also interrupts no paragraph: under another item's words, as in
 * `* p\n  *\n    ## x`, the marker reads back as more of those words and the heading as a block
 * of the outer item.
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
 * `sublistOnMarkerLineSchema` writes a task whose first child is an empty paragraph and whose
 * second child is a bullet list, an ordered list or a heading as a plain item, so this rule takes
 * it as any other item, also as the first item of a sublist.
 * A task's box cannot stand before a line break: remark's task writer puts the box after the
 * marker, and with nothing after the marker the box lands at the start of the next line.
 * No Markdown reads an empty task back as a task.
 * The Go renderer writes an empty task as a plain empty item, and refuses an empty task that holds
 * more (render.go, `list`).
 *
 * It copies `list` in the Go renderer (packages/envoy/internal/dispatch/pmdoc/render.go), which
 * writes an empty first paragraph as nothing and the next block on the marker's line
 * (`opensWithUnwrittenParagraph`).
 * The Go renderer does that before any block.
 * This writer does it before a heading and such a sublist, and before the block of a spread first
 * sub-item under an item's words (`withSpreadSubItemsOnMarkerLine`); an empty first paragraph
 * before any other block, such as a code block or a footnote definition, keeps a bare marker line,
 * which `nonInterruptingSublistJoin` puts after a blank line when the item opens a sublist under
 * an item's words, but for the two exceptions that rule names.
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
 * The Go renderer has no such test: it writes the next block on the marker's line whatever that
 * block's first line holds.
 * The two functions call each other one list level deeper each time, so the document's depth
 * bounds them.
 */
function firstLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  return opensWithEmptyParagraph(item) && !writesSecondBlockOnMarkerLine(item);
}

/**
 * Whether `item`, the first item of a sublist right after a paragraph that holds words, is spread
 * and holds an empty paragraph and then a block other than a paragraph or a list, and is not a
 * task.
 * remark writes a blank line between the blocks of a spread item, so after the empty paragraph,
 * which it writes as nothing, the item's marker stands alone before a blank line.
 * CommonMark lets an item begin with at most one blank line, so the item ends at its marker and
 * the block reads back outside it, whatever `nonInterruptingSublistJoin` writes before the marker.
 * A task is left as the preset writes it (`nonInterruptingSublistJoin` says why).
 */
function spreadAndOpensWithBlock(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.spread === true &&
    item.attrs.checked == null &&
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
 * first item, and both readers read an item that opens with a block as holding an empty paragraph
 * first.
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
      before.content.size > 0 &&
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
 * The task-aware list item, with three changes to how it is written.
 * A task whose first child is an empty paragraph and whose second child is a bullet list, an
 * ordered list or a heading is written as a plain item (`writesSecondBlockOnMarkerLine` says why);
 * every other task is written as the preset writes it.
 * Where `writesSecondBlockOnMarkerLine` holds, it hands remark the item without its empty first
 * paragraph, and remark writes the heading or the sublist's first line after the item's marker,
 * as in `* ## x`, `* x\\\n  a\n  -` and `* P\n  * * B`.
 * It changes only what is written: the document keeps the item's empty first paragraph.
 * The browser and the Go reader both read an item that opens with a heading or a list as holding
 * an empty paragraph first, so the item reads back as it was.
 * A spread first sub-item that opens with another block after the item's words is handed to
 * remark without its empty paragraph (`withSpreadSubItemsOnMarkerLine`).
 * It keeps block ids, as `blockIdSchemas` does for every other block.
 * It lists the attributes the editor derives on a list item as `derivedAttrs`, which
 * y-prosemirror's patched diff leaves out of its match (`./derived-attributes.mjs` says why); as
 * the last extension of the list item, its spec is the one the schema holds.
 * `./lib` installs it right after the block-id plugins, and `./proof-schema`, which builds
 * `./lib-headless`'s schema, right after the block-id schemas.
 */
export const sublistOnMarkerLineSchema = extendListItemSchemaForTask.extendSchema(
  (previous) => (ctx) => {
    const spec = withBlockIdSpec(previous(ctx));
    return {
      ...spec,
      derivedAttrs: DERIVED_ATTRIBUTES.list_item,
      toMarkdown: {
        ...spec.toMarkdown,
        runner(state, node) {
          const item = isEmptiedTaskOverSublistOrHeading(node)
            ? node.type.create({ ...node.attrs, checked: null }, node.content, node.marks)
            : node;
          const written = writesSecondBlockOnMarkerLine(item) ? withoutEmptyParagraph(item) : item;
          spec.toMarkdown.runner(state, withSpreadSubItemsOnMarkerLine(written));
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
 * with an empty paragraph, followed by nothing, by a list, or by another block that is not a
 * paragraph or a heading (a code block, a footnote definition, a quote, a rule, a table or a typed
 * block), whose first line then stands on the line after the marker. A bare marker interrupts no
 * paragraph. An item `sublistOnMarkerLineSchema` writes on its marker's line reaches remark
 * without its empty paragraph, so it opens with its heading or its list, or a spread item with its
 * block (`withSpreadSubItemsOnMarkerLine`), and is not of this kind.
 * On the line after the paragraph's text, such a list would read back as more of that text, or
 * with `-` as a setext underline that makes the paragraph a heading.
 * The blank line keeps the list a list, and the item then reads back spread.
 * Two such first items take no blank line, and are written as remark writes them.
 * One is an item whose empty paragraph a paragraph follows: remark puts a blank line between the
 * two, which ends the item at its marker whatever stands before it.
 * The other is a task followed by a block other than a list: remark's task writer puts the box at
 * the start of the line after the marker, and no Markdown reads an empty task back as a task.
 * It copies part of `itemBlocks` in the Go renderer
 * (packages/envoy/internal/dispatch/pmdoc/render.go), with `opensAfterParagraphAlone` from
 * render_list_spacing.go for its two lists. The block before the list must be the paragraph
 * itself: Go's `blockEndsInParagraph` also takes a list or a quote that ends in a paragraph, and
 * this rule does not. Go writes the block after an empty first paragraph on the marker's line, so
 * its first item writes a bare marker only when it holds nothing else.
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
  // `sublistOnMarkerLineSchema` hands remark an item that writes its heading, its list or its block
  // on the marker's line without its empty paragraph, so it opens with that here and takes no
  // blank line.
  const first = right.children.at(0);
  const opening = first?.children.at(0);
  if (opening?.type !== "paragraph" || opening.children?.length) return;
  // A task item writes its box only before words, so an empty one is a bare marker too.
  const next = first?.children.at(1);
  if (next === undefined || next.type === "list") return 1;
  // Before another block, the block's first line follows the marker's on the next line. A
  // paragraph there and a task's box are the two exceptions the doc comment names.
  if (next.type !== "paragraph" && typeof first?.checked !== "boolean") return 1;
};
