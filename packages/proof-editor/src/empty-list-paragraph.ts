import { extendListItemSchemaForTask } from "@milkdown/preset-gfm";
import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { SerializerState } from "@milkdown/transformer";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { withBlockIdSpec } from "./editor/schema/block-ids";

/** A remark-stringify `join` rule. */
type Join = NonNullable<RemarkStringifyOptions["join"]>[number];

/** A node of a container's flow, as remark hands it to a `join` rule. */
type FlowNode = Parameters<Join>[0];

/** Whether `node` is a paragraph that holds nothing or hard breaks alone, soft (`isInline`) or
 *  not. An item's first such paragraph is written as nothing (`withFirstParagraphEmptied`), as
 *  Go's `childrenAsWritten` writes it (packages/envoy/internal/dispatch/pmdoc/render.go), unless
 *  the item keeps it as an empty link (`keepsEmptyFirstParagraph`).
 *  The preset's paragraph writer writes an empty paragraph as nothing, since the live editor
 *  leaves out its preserved-line plugin (`PRESET_REMARK_PLUGINS` in ./lib.ts) and the headless
 *  engine registers none. */
function isEmptyParagraph(node: ProseMirrorNode | null | undefined): boolean {
  if (node?.type.name !== "paragraph") return false;
  for (let index = 0; index < node.childCount; index++) {
    if (node.child(index).type.name !== "hardbreak") return false;
  }
  return true;
}

/**
 * `item` with a breaks-only first paragraph emptied for writing, keeping the paragraph's
 * attributes and block id. Milkdown's `serializeText` (@milkdown/preset-commonmark) drops only
 * the last break and writes an earlier soft break as a line ending. Emptying the paragraph before
 * the marker-line decisions makes those decisions and the serializer agree that it writes nothing.
 * Otherwise a bare marker after a table would read as a row in Go, or end the item before its
 * sublist in the browser. Hard breaks alone, or hard breaks followed by one soft break, already
 * write nothing (./hard-break-before-html.ts), so emptying them changes no Markdown.
 */
function withFirstParagraphEmptied(item: ProseMirrorNode): ProseMirrorNode {
  const first = item.firstChild;
  if (first === null || first.childCount === 0 || !isEmptyParagraph(first)) return item;
  return item.copy(item.content.replaceChild(0, first.copy()));
}

/** Whether `item` opens with a paragraph that the writer writes as nothing (`isEmptyParagraph`). */
function opensWithEmptyParagraph(item: ProseMirrorNode): boolean {
  return isEmptyParagraph(item.firstChild);
}

/** Whether `item` opens with a paragraph written as nothing (`isEmptyParagraph`) and its second
 *  child is a paragraph, empty or not. Written as nothing, the first paragraph would leave the
 *  marker alone on its line: both readers read `*\n  y` as an item that opens with `y`, and an
 *  empty paragraph after it reads back as no paragraph. So `sublistOnMarkerLineSchema` writes each
 *  paragraph of the item's leading run of such paragraphs as an empty link
 *  (`writeKeepingEmptyFirstParagraph`).
 *  It copies `writesEmptyFirstParagraph` in the Go renderer (render.go). */
function keepsEmptyFirstParagraph(item: ProseMirrorNode): boolean {
  return opensWithEmptyParagraph(item) && item.maybeChild(1)?.type.name === "paragraph";
}

/** Whether a node of type `name` is a bullet list or an ordered list. */
function isListType(name: string | undefined): boolean {
  return name === "bullet_list" || name === "ordered_list";
}

/** `item` as a plain item holding `content`: its attributes and marks with `checked` cleared. */
function asPlainItem(item: ProseMirrorNode, content = item.content): ProseMirrorNode {
  return item.type.create({ ...item.attrs, checked: null }, content, item.marks);
}

/** `item` without its first child, the empty paragraph it opens with, written as a plain item if
 *  it was a task (`isEmptiedTaskBeforeBlock`). A sub-item can lose its empty paragraph before its
 *  own runner sees it (`withSpreadSubItemsOnMarkerLine`), so that path clears `checked` here. */
function withoutEmptyParagraph(item: ProseMirrorNode): ProseMirrorNode {
  const content = item.content.cut(item.child(0).nodeSize);
  return item.attrs.checked == null ? item.copy(content) : asPlainItem(item, content);
}

/** Whether `item` is a task that holds a block other than a paragraph right after a first
 *  paragraph written as nothing: the shape a task takes when its words are deleted, and the shape
 *  Tab makes when it moves an item into such a task. A first paragraph of hard breaks alone is
 *  one, which the item's runner empties (`withFirstParagraphEmptied`). A task whose second child
 *  is a paragraph (`keepsEmptyFirstParagraph`) writes its box before an empty link, so it keeps its
 *  checked state. */
function isEmptiedTaskBeforeBlock(item: ProseMirrorNode): boolean {
  return (
    item.attrs.checked != null &&
    item.childCount >= 2 &&
    opensWithEmptyParagraph(item) &&
    !keepsEmptyFirstParagraph(item)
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
 * paragraph as a plain item (`isEmptiedTaskBeforeBlock`), whatever that block is but a paragraph
 * it writes after an empty link, so this rule and every other rule of this module take it as any
 * other item, also as the first item of a sublist.
 * A task's box cannot stand before a line break: remark's task writer puts the box after the
 * marker, and with nothing after the marker the box lands at the start of the next line, where
 * both readers read it, and the block after it, outside the item.
 * No Markdown reads such an empty task back as a task.
 * The Go renderer writes every such task as a plain item (render.go, `list`).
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
 * Before a paragraph, empty or not, an empty first paragraph is written as an empty link
 * (`keepsEmptyFirstParagraph`).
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
 * paragraph, does not write it as an empty link (`keepsEmptyFirstParagraph`) and does not write
 * its second block on its marker's line (`writesSecondBlockOnMarkerLine`), so nothing follows its
 * marker on that line.
 * An item that writes a heading there holds the heading's first line after its marker, so an
 * empty item over a sublist whose first item is such an item writes `* * ## x`, and one whose
 * first item writes an empty link writes `* * []()`.
 * The Go renderer's `firstLineHoldsMarkersAlone` (render.go) takes such an item only where its
 * empty paragraph stands alone or before a list: Go writes an empty link before a paragraph, and
 * every other block after an empty first paragraph on the marker's line, where this writer leaves
 * the marker alone on its line before any block but a heading or a paragraph.
 * The two functions call each other one list level deeper each time, so the document's depth
 * bounds them.
 */
function firstLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  return (
    opensWithEmptyParagraph(item) &&
    !keepsEmptyFirstParagraph(item) &&
    !writesSecondBlockOnMarkerLine(item)
  );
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
 * paragraph on the marker's line wherever it stands. An item that writes its empty first
 * paragraph as an empty link (`keepsEmptyFirstParagraph`) has that link after its marker, so it
 * is no such item.
 */
function opensListRightAfterTable(state: unknown, item: ProseMirrorNode): boolean {
  if (!opensWithEmptyParagraph(item) || item.childCount < 2 || keepsEmptyFirstParagraph(item))
    return false;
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
 * A bare first sub-item would need a blank line before its sublist. A spread item instead puts
 * its block on the marker's line. So does a quoted item opening with a paragraph-ending
 * definition: the required blank after that definition belongs to it, but the extra blank before
 * the bare marker would wrongly spread the outer item.
 * A task is no exception: `withoutEmptyParagraph` clears its checked state too, so it reaches
 * remark as a plain item even when its empty paragraph is cut before its own runner sees it.
 */
function subItemOpensWithBlockOnMarkerLine(item: ProseMirrorNode, quoted: boolean): boolean {
  const second = item.maybeChild(1);
  return (
    opensWithEmptyParagraph(item) &&
    second !== null &&
    second.type.name !== "paragraph" &&
    !isListType(second.type.name) &&
    (itemSpread(item, quoted) ||
      (quoted && second.type.name === "footnote_definition" && endsInWrittenParagraph(second)))
  );
}

/**
 * `item` with the empty first paragraph cut from the first item of each sublist that stands right
 * after one of its paragraphs that holds words, where that first item opens with a block it writes
 * on its marker's line (`subItemOpensWithBlockOnMarkerLine`).
 * remark then writes the block's first line on that item's marker line, as the Go renderer writes
 * an empty first paragraph before a block other than a paragraph (`opensWithUnwrittenParagraph` in
 * packages/envoy/internal/dispatch/pmdoc/render.go): `* P\n  * > q\n\n    y`.
 * A marker with words after it interrupts a paragraph, so the line reads back as the sublist's
 * first item, right after the words with no blank line between them, and both readers read an
 * item that opens with a block as holding an empty paragraph first.
 * Other tight items keep their bare marker line, after the blank line `nonInterruptingSublistJoin`
 * writes; quoted paragraph-ending definitions use the marker-line form for the reason above.
 * A rule there is written with the other bullet, as remark writes every list whose item opens with
 * a rule.
 * Every other item is returned as it is.
 */
function withSpreadSubItemsOnMarkerLine(item: ProseMirrorNode, quoted: boolean): ProseMirrorNode {
  let content = item.content;
  item.forEach((child, _offset, index) => {
    const before = index > 0 ? item.child(index - 1) : null;
    const first = child.firstChild;
    if (
      before?.type.name === "paragraph" &&
      !isEmptyParagraph(before) &&
      isListType(child.type.name) &&
      first !== null &&
      subItemOpensWithBlockOnMarkerLine(first, quoted)
    ) {
      const sublist = child.copy(child.content.replaceChild(0, withoutEmptyParagraph(first)));
      content = content.replaceChild(index, sublist);
    }
  });
  return content === item.content ? item : item.copy(content);
}

function holdsEmptyParagraphItem(node: ProseMirrorNode): boolean {
  if (node.type.name === "list_item" && keepsEmptyFirstParagraph(node)) return true;
  return node.content.content.some(holdsEmptyParagraphItem);
}

function holdsInternalBreak(node: ProseMirrorNode): boolean {
  let end = node.childCount;
  while (end > 0 && node.child(end - 1).type.name === "hardbreak") end--;
  for (let index = 0; index < end; index++) {
    const child = node.child(index);
    if (child.type.name === "hardbreak" && child.attrs.isInline !== true) return true;
  }
  return false;
}

function endsInWrittenParagraph(node: ProseMirrorNode): boolean {
  const last = node.lastChild;
  switch (node.type.name) {
    case "list_item":
      if (keepsEmptyFirstParagraph(node) && node.content.content.every(isEmptyParagraph))
        return true;
      break;
    case "paragraph":
      return !isEmptyParagraph(node);
    case "blockquote":
      if (last?.type.name === "footnote_definition") return false;
      break;
    case "bullet_list":
    case "ordered_list":
    case "footnote_definition":
      break;
    default:
      return false;
  }
  return last !== null && endsInWrittenParagraph(last);
}

function opensAfterWrittenParagraph(node: ProseMirrorNode, quoted: boolean): boolean {
  if (node.type.name === "paragraph" || node.type.name === "table") return false;
  if (node.type.name === "heading") return !holdsInternalBreak(node);
  if (node.type.name === "ordered_list" && node.attrs.order !== 1) return false;
  if (!isListType(node.type.name)) return true;
  const first = node.firstChild;
  return (
    first !== null &&
    (!firstLineHoldsMarkersAlone(first) || subItemOpensWithBlockOnMarkerLine(first, quoted))
  );
}

// Required blank lines spread an ancestor even when the class item's empty run is not its tail.
// Derive only within that class, so existing nonclass first writings keep their bytes.
function itemSpread(item: ProseMirrorNode, quoted: boolean): boolean {
  if (item.attrs.spread === true || keepsEmptyFirstParagraph(item)) return true;
  if (!holdsEmptyParagraphItem(item)) return false;
  const blocks = item.content.content;
  const start = opensWithEmptyParagraph(item) ? 2 : 1;
  if (
    quoted &&
    !blocks.some(
      (block, index) =>
        index >= start - 1 &&
        index < blocks.length - 1 &&
        !isListType(block.type.name) &&
        block.type.name !== "footnote_definition"
    )
  )
    return false;
  for (let index = start; index < blocks.length; index++) {
    const left = blocks[index - 1];
    const right = blocks[index];
    if (left.type.name === "blockquote" && right.type.name === "blockquote") return true;
    if (left.type.name === "table") {
      const first = right.firstChild;
      if (
        right.type.name === "paragraph" ||
        right.type.name === "table" ||
        (right.type.name === "heading" && right.attrs.level <= 2 && holdsInternalBreak(right)) ||
        (right.type.name === "ordered_list" && right.attrs.order !== 1) ||
        (isListType(right.type.name) &&
          first?.childCount === 1 &&
          isEmptyParagraph(first.firstChild))
      )
        return true;
    }
    const opens =
      (isListType(right.type.name) && left.type.name !== "paragraph") ||
      (right.type.name === "table" && left.type.name === "paragraph") ||
      opensAfterWrittenParagraph(right, quoted);
    if (!opens && endsInWrittenParagraph(left)) return true;
  }
  return false;
}

/**
 * Writes `item`, which `keepsEmptyFirstParagraph` takes, as the commonmark preset's list-item
 * runner writes a plain item and GFM's writes a task, but for its leading run of paragraphs
 * written as nothing and for its spread: each paragraph of the run becomes a paragraph that holds
 * one link with no words and no address, which remark writes as `[]()`, so the item reads back
 * holding every one of them.
 * remark's task writer puts a task's box between the marker and the link, where both readers read
 * it as the task's box.
 * Both readers read `[]()` as a paragraph that holds nothing: the link has no words for the editor
 * to mark.
 * remark's default join writes one blank line between each two of those paragraphs and before the
 * block after them, where one follows, which keeps them apart: `* []()\n  y` reads back as one
 * paragraph.
 * That blank line makes both readers read the item spread, so it is written spread whatever its
 * own `spread`: remark then joins its later blocks as a spread item's, as a second writing of the
 * reading joins them, and that writing gives the same bytes.
 * The children after the run go through `withSpreadSubItemsOnMarkerLine`, as on the item's other
 * path.
 * It copies `list` in the Go renderer (render.go) where `writesEmptyFirstParagraph` holds.
 */
function writeKeepingEmptyFirstParagraph(
  state: SerializerState,
  item: ProseMirrorNode,
  quoted: boolean
): void {
  let index = 0;
  let runEnd = 0;
  while (isEmptyParagraph(item.maybeChild(index))) runEnd += item.child(index++).nodeSize;
  const { checked, label, listType } = item.attrs;
  state.openNode(
    "listItem",
    undefined,
    checked == null ? { spread: true } : { label, listType, spread: true, checked }
  );
  for (let link = 0; link < index; link++)
    state.openNode("paragraph").addNode("link", [], undefined, { url: "" }).closeNode();
  state.next(withSpreadSubItemsOnMarkerLine(item, quoted).content.cut(runEnd));
  state.closeNode();
}

/**
 * The task-aware list item, with six changes to how it is written.
 * It first empties the item's first paragraph where that paragraph holds hard breaks alone
 * (`withFirstParagraphEmptied`), which the Go renderer writes as nothing, so the changes below take
 * it as any other empty first paragraph.
 * A task that holds another block after an empty first paragraph is written as a plain item
 * (`isEmptiedTaskBeforeBlock`; `writesSecondBlockOnMarkerLine` says why), which the changes below
 * then take as any other item, but where `keepsEmptyFirstParagraph` holds; every other task is
 * written as the preset writes it.
 * Where `keepsEmptyFirstParagraph` holds, it writes each paragraph of the item's leading run of
 * empty paragraphs as an empty link, `[]()`, the first after a task's box, and the item spread,
 * with one blank line after each (`writeKeepingEmptyFirstParagraph`), so that both readers read
 * every paragraph and a task's checked state back in the item, and a second writing of the reading
 * gives the same bytes.
 * Where `writesSecondBlockOnMarkerLine` holds, it hands remark the item without its empty first
 * paragraph, and remark writes the heading or the sublist's first line after the item's marker,
 * as in `* ## x`, `* x\\\n  a\n  -` and `* P\n  * * B`.
 * It changes only what is written: the document keeps the item's empty first paragraph.
 * The browser and the Go reader both read an item that opens with a heading or a list as holding
 * an empty paragraph first, so the item reads back as it was.
 * Where `opensListRightAfterTable` holds, it hands remark the item without its empty first
 * paragraph too, so that no marker stands alone on the line right after a table's last row.
 * A first sub-item that needs the marker-line form after the item's words is handed to remark
 * without its empty paragraph (`withSpreadSubItemsOnMarkerLine`).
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
          const quoted = (state as unknown as OpenMdastNodes).elements.some(
            (open) => open.type === "blockquote"
          );
          const emptied = withFirstParagraphEmptied(node);
          const plain = isEmptiedTaskBeforeBlock(emptied) ? asPlainItem(emptied) : emptied;
          const item =
            plain.attrs.spread !== true && itemSpread(plain, quoted)
              ? plain.type.create({ ...plain.attrs, spread: true }, plain.content, plain.marks)
              : plain;
          if (keepsEmptyFirstParagraph(item)) {
            writeKeepingEmptyFirstParagraph(state, item, quoted);
            return;
          }
          const written =
            writesSecondBlockOnMarkerLine(item) || opensListRightAfterTable(state, item)
              ? withoutEmptyParagraph(item)
              : item;
          spec.toMarkdown.runner(state, withSpreadSubItemsOnMarkerLine(written, quoted));
        },
      },
    };
  }
);

/** An inline node, as far as `holdsBreak` reads it. */
interface Phrasing {
  readonly type: string;
  readonly children?: readonly Phrasing[];
}

/** Whether `nodes` hold a hard break, directly or inside a mark. */
function holdsBreak(nodes: readonly Phrasing[]): boolean {
  return nodes.some((node) => node.type === "break" || holdsBreak(node.children ?? []));
}

/** Whether `node`, a node of the tree Milkdown's serializer hands remark, is a paragraph that the
 *  writer writes as nothing (`isEmptyParagraph` says why): it holds nothing, where Milkdown's
 *  serializer leaves `children` off, as an item's first paragraph of breaks alone reaches this tree
 *  (`withFirstParagraphEmptied`), or hard breaks alone before the root handler takes that run off.
 *  In any other paragraph, Milkdown's `serializeText` has already dropped a final `hardbreak`, even
 *  a soft break, and earlier soft breaks reach this tree as text and are not empty. */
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
 * Whether `block`, a list, a list item, a quote or a footnote definition, ends in a paragraph that
 * holds text or an empty link of an item's leading run, directly or in a
 * list, a quote or a definition it ends in: a line of text right after it would be a lazy line of
 * that paragraph, since a definition's indentation does not close it in either reader. A quote that
 * ends in a definition is not one, so its writing stays main's.
 * It copies `blockEndsInParagraph` in the Go renderer (render_list_spacing.go), and `endsInEmptyRun`
 * where `endsInParagraph` there calls it.
 */
function endsInParagraph(block: FlowNode): boolean {
  switch (block.type as string) {
    case "list":
    case "listItem":
    case "blockquote":
    case "footnoteDefinition": {
      const last = (block as FlowNode & { children: FlowNode[] }).children.at(-1);
      if (last === undefined) return false;
      if (block.type === "blockquote" && (last.type as string) === "footnoteDefinition")
        return false;
      return endsInParagraph(last);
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
function endsInEmptyItem(block: FlowNode, nested = false): boolean {
  if (block.type !== "list") return false;
  const last = block.children.at(-1);
  if (last?.children.length === 1 && isEmptyMdastParagraph(last.children[0])) return true;
  const end = last?.children.at(-1);
  return nested && end !== undefined && endsInEmptyItem(end, true);
}

function holdsEmptyLinkItem(node: Phrasing): boolean {
  const [first, second] = node.children ?? [];
  if (
    node.type === "listItem" &&
    first?.type === "paragraph" &&
    second?.type === "paragraph" &&
    first.children?.length === 1
  ) {
    const link = first.children[0];
    if (link.type === "link" && "url" in link && link.url === "" && link.children?.length === 0)
      return true;
  }
  return node.children?.some(holdsEmptyLinkItem) ?? false;
}

/**
 * Whether `block`, written on the line right after a quote or a list, opens there as itself.
 * A list does, whatever its first line holds, since only a paragraph of the same block takes that
 * line as its own text; a table does not, since after a container its header row reads as one
 * more line of the paragraph the container ends in; a heading does where it is written on one
 * line, holding no hard break after the `root` handler's pass takes its final run off
 * (./hard-break-before-html); and so do a quote, a code block (which remark writes fenced), a
 * rule, a footnote definition and a typed block, whatever they hold.
 * It copies `opensAfterBlock` in the Go renderer (render_list_spacing.go) for a quote or a list
 * before `block`, with `opensAfterParagraphAlone`.
 */
function opensAfterContainer(block: FlowNode): boolean {
  if (block.type === "heading") return !holdsBreak(block.children ?? []);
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
 * `root` handler's pass takes its final run off), which both readers read as a row; another
 * table's header row, a row too; an ordered list starting past 1, which
 * interrupts no paragraph and which Go's reader refuses there; and a list whose first item holds
 * only an empty paragraph, which remark writes as its marker alone (a task's box left off too),
 * which interrupts no paragraph either.
 * goldmark, whose block parser Go's reader keeps, reads the table as a paragraph first, so Go's
 * reader takes such a marker as one more row of the table, and refuses the document.
 * Every other block opens there: a list whose first item keeps its empty first paragraph before
 * words writes an empty link, and one before another block writes that block on its marker's
 * line (`opensListRightAfterTable`).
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
      return block.depth <= 2 && holdsBreak(block.children ?? []);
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
 * as part of another.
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
 * Before a paragraph, empty or not, `sublistOnMarkerLineSchema` hands remark each paragraph of the
 * item's leading run of empty paragraphs holding an empty link (`keepsEmptyFirstParagraph`), which
 * is no empty paragraph to this rule, in an item it writes spread, so remark's default joins those
 * paragraphs and the item's later blocks as a spread item's: `* []()\n\n  y`, as Go writes it.
 * A task is no exception: `sublistOnMarkerLineSchema` hands remark every task that holds a block
 * after a first paragraph written as nothing as a plain item (`isEmptiedTaskBeforeBlock`), but one
 * it writes with an empty link, whose box stands before that link.
 *
 * Between a quote, a list or a footnote definition that ends in a paragraph holding text
 * (`endsInParagraph`) and a block that cannot open on the line right after it
 * (`opensAfterContainer`), it writes one blank line, and one between two quotes.
 * The heading checks in `opensAfterContainer` and `continuesTable` read the children already
 * without the final run the `root` handler takes off before any block is written, or none where
 * Milkdown leaves them off.
 * On the line right after that paragraph, the block's first line would read back as a lazy line of
 * its text (`    > q\n    y` reads back as a quote holding `q y`), and a quote right after a quote
 * would read back as more of it.
 * A spread item writes that blank line already, so the rule changes a tight one alone, which then
 * reads back with the spread both readers give the Go renderer's writing of it: spread, but in a
 * quote where the blank line follows a sublist.
 * It copies that case of `itemBlocks` in the Go renderer (render.go):
 * `!opensAfterBlock(previous, child) && blockEndsInParagraph(previous)`, and
 * `mergesIntoQuote(previous, child)`, from render_list_spacing.go.
 * A list whose last item holds only the empty links of its leading run ends in a paragraph to
 * that rule too: a line of text right after it would continue the last `[]()`.
 * The item's runner derives spread from required blank lines wherever an item of the class
 * stands below it (`itemSpread`), before a noninterrupting sublist as well as after a list.
 * Remark then joins every other pair of its blocks as a spread item's, so a second writing of the
 * reading gives the same bytes.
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
 * A list ending in a footnote definition ending in a paragraph takes the paragraph rule above.
 * Unlike Go's `spacingAfterList`, this writer needs no extra blank lines to preserve spread in a
 * quote or a footnote definition.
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
 * (`withSpreadSubItemsOnMarkerLine`), and an item it writes with an empty link reaches remark with
 * that link in its first paragraph (`keepsEmptyFirstParagraph`): neither is of this kind.
 * On the line after the paragraph's text, such a list would read back as more of that text, or
 * with `-` as a setext underline that makes the paragraph a heading.
 * The blank line keeps the list a list, and the item then reads back spread.
 * A task's item is of that kind too: remark's task writer writes its box only before words or an
 * empty link, so an empty task is a bare marker, and `sublistOnMarkerLineSchema` hands remark a
 * task that holds a block after its empty paragraph as a plain item, but where it writes an empty
 * link.
 * It copies part of `itemBlocks` in the Go renderer, with `opensAfterParagraphAlone` from
 * render_list_spacing.go for its two lists. The block before the list must be the paragraph
 * itself: a list opens on the line after a quote or a list whatever its first line holds
 * (`opensAfterContainer`). Go writes an empty link before a paragraph, and any other block after an
 * empty first paragraph on the marker's line unless it is a list it does not write there
 * (`writesSublistOnMarkerLine` in render.go), so its first item writes a bare marker only when it
 * holds nothing else or opens with such a list.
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
  return linesBetweenItemBlocks(left, right, parent);
};

/** The required blank lines between two blocks of a list item; undefined leaves remark's default. */
function linesBetweenItemBlocks(
  left: FlowNode,
  right: FlowNode,
  parent: Parameters<Join>[2]
): number | undefined {
  if (isEmptyMdastParagraph(left)) {
    if (parent.children[0] === left) return 0;
    return undefined;
  }
  if (left.type === "table" && continuesTable(right)) return 1;
  if (left.type === "blockquote" && right.type === "blockquote") return 1;
  if (
    (left.type === "blockquote" ||
      left.type === "list" ||
      (left.type as string) === "footnoteDefinition") &&
    endsInParagraph(left) &&
    !opensAfterContainer(right)
  )
    return 1;
  if (endsInEmptyItem(left, holdsEmptyLinkItem(left))) return 0;
  if (left.type !== "paragraph" || right.type !== "list") return undefined;
  if (right.ordered && (right.start ?? 1) !== 1) return 1;
  // The first item's first line is a bare marker when it still opens with an empty paragraph.
  // `sublistOnMarkerLineSchema` hands remark an item that writes its heading, its list or its block
  // on the marker's line without its empty paragraph, and one that writes an empty link with that
  // link in its first paragraph, so neither opens with an empty paragraph here and takes no blank
  // line.
  const first = right.children.at(0);
  const opening = first?.children.at(0);
  // A task item writes its box only before words or an empty link, so an empty one is a bare
  // marker too, and `sublistOnMarkerLineSchema` hands remark one that holds a block after its
  // empty paragraph as a plain item, but where it writes an empty link.
  if (isEmptyMdastParagraph(opening)) return 1;
  return undefined;
}
