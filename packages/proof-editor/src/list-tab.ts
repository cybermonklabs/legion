import { schemaCtx } from "@milkdown/core";
import { type Node, type NodeType, type ResolvedPos, Slice } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  type Command,
  EditorState,
  Plugin,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { Mapping, ReplaceStep } from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";
import { liftListItem, sinkListItem } from "@milkdown/prose/schema-list";
import { maxBlockNesting } from "./block-nesting";
import { readThePage } from "./progressive-build";

function isList(node: Node): boolean {
  return node.type.name === "bullet_list" || node.type.name === "ordered_list";
}

function hasOuterList($pos: ResolvedPos, depth: number, itemType: NodeType): boolean {
  return depth >= 3 && $pos.node(depth - 1).type === itemType && isList($pos.node(depth - 2));
}

function directItemListDepth($pos: ResolvedPos, itemType: NodeType): number | undefined {
  if (
    $pos.depth < 3 ||
    $pos.parent.type.name !== "paragraph" ||
    $pos.node(-1).type !== itemType ||
    !isList($pos.node(-2))
  ) {
    return undefined;
  }
  const depth = $pos.depth - 2;
  for (let level = depth - 1; level > 0; level--) {
    if ($pos.node(level).type.name === "ask") return undefined;
  }
  return depth;
}

function countsTowardNesting(node: Node): boolean {
  // The other block containers are quotes, typed blocks and footnote definitions. Table
  // structure does not count, and its cells cannot hold any of those containers.
  return node.isBlock && !node.isTextblock && !node.isLeaf && !node.type.spec.tableRole;
}

function subtreeFits(node: Node, depth: number): boolean {
  if (!countsTowardNesting(node)) return true;
  depth++;
  if (depth > maxBlockNesting) return false;
  for (let index = 0; index < node.childCount; index++) {
    if (!subtreeFits(node.child(index), depth)) return false;
  }
  return true;
}

function indentDepth($pos: ResolvedPos, listDepth: number): number {
  // Count the new parent item and sublist as well as every existing container on the path.
  let depth = 2;
  for (let level = 1; level <= listDepth; level++) {
    if (countsTowardNesting($pos.node(level))) depth++;
  }
  return depth;
}

function touchesParagraph(item: Node, pos: number, from: number, to: number): boolean {
  pos++;
  for (let index = 0; index < item.childCount && pos < to; index++) {
    const block = item.child(index);
    const end = pos + block.nodeSize;
    if (block.type.name === "paragraph") {
      const contentStart = pos + 1;
      const contentEnd = end - 1;
      // An empty paragraph has one caret position and no content to overlap.
      const selected =
        contentStart === contentEnd
          ? from <= contentStart && contentStart <= to
          : from < contentEnd && contentStart < to;
      if (selected) return true;
    }
    pos = end;
  }
  return false;
}

function moveSelectedItems(
  state: EditorState,
  selection: TextSelection | AllSelection,
  itemType: NodeType,
  command: Command,
  outdent: boolean
): Transaction | undefined {
  const { $from, $to, from, to } = selection;
  let singleItem: number | undefined;
  if (selection.empty || ($from.parent.isTextblock && $from.sameParent($to))) {
    const depth = directItemListDepth($from, itemType);
    if (depth === undefined) return undefined;
    if (outdent) {
      if (!hasOuterList($from, depth, itemType)) return undefined;
    } else if (
      $from.index(depth) === 0 ||
      !subtreeFits($from.node(depth + 1), indentDepth($from, depth))
    ) {
      return undefined;
    }
    singleItem = $from.before(depth + 1);
  }
  const tr = state.tr;
  let relocated: Mapping | undefined;

  function appendSteps(move: Transaction): void {
    for (const step of move.steps) {
      tr.step(step);
      relocated?.appendMap(tr.mapping.maps[tr.steps.length - 1]);
    }
  }

  function moveRun(first: number, last: number): boolean {
    const mapping = relocated ?? tr.mapping;
    // Anchor inside each item's first paragraph, not at a wrapper boundary that can be replaced.
    const $first = tr.doc.resolve(mapping.map(first + 2));
    const depth = $first.depth - 2;
    // Never use the native command's other mode, which turns list items into blocks.
    if (outdent && !hasOuterList($first, depth, itemType)) return false;
    const $last = first === last ? $first : tr.doc.resolve(mapping.map(last + 2));

    const group = EditorState.create({ doc: tr.doc, selection: new TextSelection($first, $last) });
    if (!outdent) return command(group, appendSteps);
    const itemDepth = depth - 1;
    const start = $first.after(depth);
    const end = $first.end(itemDepth);
    if (start === end) return command(group, appendSteps);

    // Native lift would leave following blocks in a new item, or refuse if they cannot
    // start an item. Lift with the list as the last child, then reattach the original blocks.
    const following = group.doc.slice(start, end);
    const trim = group.tr.step(new ReplaceStep(start, end, Slice.empty));
    const trimmed = EditorState.create({ doc: trim.doc, selection: trim.selection });
    return command(trimmed, (lifted) => {
      if (relocated === undefined) {
        relocated = new Mapping();
        relocated.appendMapping(tr.mapping);
      }
      const removed = tr.steps.length;
      appendSteps(trim);
      appendSteps(lifted);
      const at = lifted.selection.$to.end(itemDepth);
      tr.step(new ReplaceStep(at, at, following));
      // Pair the deletion and insertion so anchors inside those blocks keep their offsets.
      relocated.appendMap(tr.mapping.maps[tr.steps.length - 1], removed);
    });
  }

  function visitList(list: Node, start: number, depth: number, nested: boolean): void {
    const left = Math.max(0, from - start);
    const right = Math.min(list.content.size, to - start);
    const indent = depth + 2;
    const moved: { first: number; end: number }[] = [];
    if (outdent ? nested : indent < maxBlockNesting) {
      let first = -1;
      let last = -1;
      let end = -1;
      const movePendingRun = () => {
        if (first !== -1 && moveRun(first, last)) moved.push({ first, end });
        first = -1;
      };
      list.nodesBetween(
        left,
        right,
        (item, pos, _parent, index) => {
          if (
            (outdent || index > 0) &&
            touchesParagraph(item, pos, from, to) &&
            (outdent || subtreeFits(item, indent))
          ) {
            if (first === -1) first = pos;
            last = pos;
            end = pos + item.nodeSize;
          } else {
            movePendingRun();
          }
          return false;
        },
        start
      );
      movePendingRun();
    }
    if (moved.length === 1 && moved[0].first <= from && to <= moved[0].end) return;

    // Revisit only original branches that did not move. A sink may have appended items to
    // one of those branches; mapping its original anchors never selects the new siblings.
    let run = 0;
    list.nodesBetween(
      left,
      right,
      (item, pos) => {
        while (run < moved.length && pos >= moved[run].end) run++;
        if (run === moved.length || pos < moved[run].first) visitBlocks(item, pos + 1, depth + 1);
        return false;
      },
      start
    );
  }

  function visitBlocks(container: Node, start: number, depth: number): void {
    container.nodesBetween(
      Math.max(0, from - start),
      Math.min(container.content.size, to - start),
      (node, pos) => {
        // A decision's list contains options, not items the reader can indent.
        if (node.type.name === "ask") return false;
        if (isList(node)) {
          visitList(node, pos + 1, depth + 1, container.type === itemType);
        } else if (countsTowardNesting(node)) {
          visitBlocks(node, pos + 1, depth + 1);
        }
        return false;
      },
      start
    );
  }

  if (singleItem === undefined) visitBlocks(state.doc, 0, 0);
  else moveRun(singleItem, singleItem);
  if (!tr.docChanged) return undefined;
  if (relocated) tr.setSelection(selection.map(tr.doc, relocated));
  if (state.storedMarks) tr.setStoredMarks(state.storedMarks);
  // ProseMirror shows the selection just moved by the reader, not the page's saved location.
  return tr.scrollIntoView();
}

function tabKey(event: KeyboardEvent): boolean {
  return (
    event.key === "Tab" && !event.altKey && !event.ctrlKey && !event.metaKey && !event.isComposing
  );
}

export const listTabPlugin = $prose((ctx) => {
  const itemType = ctx.get(schemaCtx).nodes.list_item;
  const sink = sinkListItem(itemType);
  const lift = liftListItem(itemType);

  return new Plugin({
    props: {
      handleDOMEvents: {
        keydown(view, event) {
          // The DOM caret can move before selectionchange reaches ProseMirror. Read it
          // before any keymap reads the selection, including the table's cell navigation.
          if (tabKey(event) && view.editable && !view.composing && view.hasFocus()) {
            readThePage(view);
          }
          return false;
        },
      },
      handleKeyDown(view, event) {
        if (!tabKey(event) || !view.editable || view.composing || !view.hasFocus()) return false;
        const { state } = view;
        const { selection } = state;
        if (!(selection instanceof TextSelection || selection instanceof AllSelection)) {
          return false;
        }
        const outdent = event.shiftKey;
        const tr = moveSelectedItems(state, selection, itemType, outdent ? lift : sink, outdent);
        if (!tr) return false;
        view.dispatch(tr);
        return true;
      },
    },
  });
});
