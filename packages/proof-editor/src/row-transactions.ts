import { Fragment } from "@milkdown/kit/prose/model";
import { type EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { maxBlockNesting } from "./block-nesting";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { firstChildRow, isHostBlock, isOutlineList, outlineRowAt } from "./outliner-row-types";
import { type OutlineNode, sectionEnd } from "./outliner-structure";

export function headingLevel(
  state: EditorState,
  rows: readonly OutlineNode[],
  direction: -1 | 1
): Transaction | undefined {
  const { doc } = state;
  const tr = state.tr;
  let end = 0;
  for (const row of [...rows].sort((a, b) => a.pos - b.pos)) {
    if (row.pos < end) continue;
    end = sectionEnd(doc, row.pos);
    for (let pos = row.pos; pos < end; ) {
      const node = doc.nodeAt(pos);
      if (!node) return undefined;
      if (node.type.name === "heading") {
        const level = node.attrs.level + direction;
        if (level < 1 || level > 6) return undefined;
        tr.setNodeAttribute(pos, "level", level);
      }
      pos += node.nodeSize;
    }
  }
  return tr.scrollIntoView();
}

export function indentParagraphs(
  state: EditorState,
  rows: readonly OutlineNode[]
): Transaction | undefined {
  const { doc, schema } = state;
  const first = rows[0];
  if (!first || !schema.nodes.bullet_list || !schema.nodes.list_item) return undefined;
  const $first = doc.resolve(first.pos);
  let depth = 0;
  for (let level = 1; level <= $first.depth; level++) {
    const node = $first.node(level);
    if (node.type.name === "ask") return undefined;
    if (node.isBlock && !node.isTextblock && !node.isLeaf && !node.type.spec.tableRole) depth++;
  }
  if (depth + 4 > maxBlockNesting) return undefined;
  const above = $first.nodeBefore;
  if (above?.type !== schema.nodes.paragraph || $first.index() <= firstChildRow($first.parent))
    return undefined;
  let end = first.pos;
  for (const { node, pos } of rows) {
    if (node.type !== schema.nodes.paragraph || pos !== end || !doc.resolve(pos).sameParent($first))
      return undefined;
    end += node.nodeSize;
  }
  const list = schema.nodes.bullet_list;
  const item = schema.nodes.list_item;
  const nested = list.create(
    null,
    rows.map(({ node }) => item.create(null, node))
  );
  const outer = list.create(null, item.create(null, [above, nested]));
  const from = first.pos - above.nodeSize;
  const $from = doc.resolve(from);
  if (!$from.parent.canReplace($from.index(), doc.resolve(end).index(), Fragment.from(outer)))
    return undefined;
  const tr = state.tr.replaceWith(from, end, outer);
  if (state.selection instanceof TextSelection) {
    const inside = first.pos + 5;
    tr.setSelection(
      TextSelection.create(
        tr.doc,
        inside + state.selection.$anchor.parentOffset,
        inside + state.selection.$head.parentOffset
      )
    );
  }
  return tr.scrollIntoView();
}

function splitHostTitle(state: EditorState, selection: TextSelection): Transaction | undefined {
  const { $from, $to } = selection;
  const paragraph = state.schema.nodes.paragraph;
  if (
    $from.parent.type !== paragraph ||
    $from.depth < 2 ||
    $from.index(-1) !== 0 ||
    !isHostBlock($from.node(-1))
  )
    return undefined;
  for (let depth = $from.depth - 1; depth > 0; depth--) {
    if ($from.node(depth).type.name === "ask") return undefined;
  }
  const above = $from.parentOffset === 0 && $from.parent.content.size > 0;
  const sibling = above ? $from.before(-1) : $from.after(-1);
  const $sibling = state.doc.resolve(sibling);

  const suffix = above ? Fragment.empty : $from.parent.content.cut($to.parentOffset);
  const words = paragraph.create(null, suffix);
  let next = words;
  if (!$sibling.parent.canReplaceWith($sibling.index(), $sibling.index(), paragraph)) {
    const reading = $from.node(-1).type;
    if (
      reading.name !== "reading" ||
      !$sibling.parent.canReplaceWith($sibling.index(), $sibling.index(), reading)
    )
      return undefined;
    next = reading.create(null, words);
  }
  const tr = state.tr.delete($from.pos, above ? $to.pos : $from.end());
  const at = tr.mapping.map(sibling);
  tr.insert(at, next);
  const caret =
    above && $to.parentOffset < $from.parent.content.size
      ? tr.mapping.map($from.pos)
      : at + (next === words ? 1 : 2);
  return tr.setSelection(TextSelection.create(tr.doc, caret)).scrollIntoView();
}

export function splitOutlineRow(state: EditorState): Transaction | undefined {
  const { selection, schema } = state;
  if (!(selection instanceof TextSelection)) return undefined;
  const cursor = selection.$from;
  if (!cursor.sameParent(selection.$to)) return undefined;
  const hostSplit = splitHostTitle(state, selection);
  if (hostSplit) return hostSplit;
  const above = cursor.parentOffset === 0;
  const { parent } = cursor;
  if (parent.type.name !== "paragraph" && parent.type.name !== "heading") return undefined;
  const item =
    cursor.depth > 1 && cursor.node(-1).type.name === "list_item" ? cursor.node(-1) : undefined;
  if (item && parent.type === schema.nodes.paragraph && cursor.index(-1) > 0) {
    const aboveWords = above && selection.$to.parentOffset < parent.content.size;
    const at = aboveWords ? cursor.before() : cursor.after();
    const suffix = aboveWords ? Fragment.empty : parent.content.cut(selection.$to.parentOffset);
    const tr = state.tr.delete(cursor.pos, aboveWords ? selection.to : cursor.end());
    const insertion = tr.mapping.map(at);
    tr.insert(insertion, parent.type.create({ ...parent.attrs, [BLOCK_ID_ATTR]: null }, suffix));
    const caret = aboveWords ? tr.mapping.map(cursor.pos) : insertion + 1;
    return tr.setSelection(TextSelection.create(tr.doc, caret)).scrollIntoView();
  }
  if (item && cursor.index(-1) === 0 && (parent.content.size > 0 || item.childCount > 1)) {
    const at = above ? cursor.before(-1) : cursor.after(-1);
    const suffix = above ? Fragment.empty : parent.content.cut(selection.$to.parentOffset);
    const sibling = item.type.create(
      { ...item.attrs, [BLOCK_ID_ATTR]: null, checked: item.attrs.checked == null ? null : false },
      schema.nodes.paragraph.create(null, suffix)
    );
    const tr = state.tr.delete(cursor.pos, above ? selection.to : cursor.end());
    const insertion = tr.mapping.map(at);
    tr.insert(insertion, sibling);
    const caret =
      above && selection.$to.parentOffset < parent.content.size
        ? tr.mapping.map(cursor.pos)
        : insertion + 2;
    return tr.setSelection(TextSelection.create(tr.doc, caret)).scrollIntoView();
  }
  if (!above && parent.type.name === "heading" && cursor.parentOffset < parent.content.size) {
    const at = sectionEnd(state.doc, cursor.before());
    const $at = state.doc.resolve(at);
    if (!$at.parent.canReplaceWith($at.index(), $at.index(), parent.type)) return undefined;
    const sibling = parent.type.create(
      { ...parent.attrs, [BLOCK_ID_ATTR]: null },
      parent.content.cut(selection.$to.parentOffset)
    );
    const tr = state.tr.delete(cursor.pos, cursor.end());
    const insertion = tr.mapping.map(at);
    tr.insert(insertion, sibling);
    return tr.setSelection(TextSelection.create(tr.doc, insertion + 1)).scrollIntoView();
  }
  if (!above || selection.$to.parentOffset === parent.content.size) return undefined;
  const paragraph = schema.nodes.paragraph.create();
  const tr = state.tr;
  if (!selection.empty) tr.deleteSelection();
  const row = outlineRowAt(cursor);
  const at = row && firstChildRow(row.node) === 1 ? row.pos : cursor.before();
  const $at = tr.doc.resolve(at);
  const blank =
    parent.type.name === "heading"
      ? parent.type.create({ ...parent.attrs, [BLOCK_ID_ATTR]: null })
      : paragraph;
  if (!$at.parent.canReplaceWith($at.index(), $at.index(), blank.type)) return undefined;
  tr.insert(at, blank);
  return tr.setSelection(TextSelection.create(tr.doc, tr.mapping.map(cursor.pos))).scrollIntoView();
}

export function deleteRows(
  state: EditorState,
  rows: readonly OutlineNode[]
): Transaction | undefined {
  const ranges: { from: number; to: number }[] = [];
  for (const { pos } of [...rows].sort((a, b) => a.pos - b.pos)) {
    const previous = ranges.at(-1);
    if (previous && pos < previous.to) continue;
    const to = sectionEnd(state.doc, pos);
    if (previous?.to === pos && state.doc.resolve(previous.from).sameParent(state.doc.resolve(pos)))
      previous.to = to;
    else ranges.push({ from: pos, to });
  }
  const tr = state.tr;
  for (const range of ranges.reverse()) {
    let { from, to } = range;
    const $from = tr.doc.resolve(from);
    if (isOutlineList($from.parent) && from === $from.start() && to === $from.end()) {
      from = $from.before();
      to = $from.after();
    }
    const $start = tr.doc.resolve(from);
    const $end = tr.doc.resolve(to);
    if (!$start.sameParent($end)) return undefined;
    if ($start.parent.canReplace($start.index(), $end.index())) tr.delete(from, to);
    else if ($start.depth === 0 && from === 0 && to === tr.doc.content.size) {
      tr.replaceWith(from, to, state.schema.nodes.paragraph.create());
    } else return undefined;
  }
  return tr.docChanged ? tr.scrollIntoView() : undefined;
}
