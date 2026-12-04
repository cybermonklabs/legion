import { schemaCtx } from "@milkdown/core";
import type { Node, NodeType, ResolvedPos } from "@milkdown/kit/prose/model";
import {
  type Command,
  EditorState,
  Plugin,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { liftListItem, sinkListItem } from "@milkdown/prose/schema-list";
import { maxBlockNesting } from "./block-nesting";
import { readThePage } from "./progressive-build";

function isList(node: Node): boolean {
  return node.type.name === "bullet_list" || node.type.name === "ordered_list";
}

/** Both ends must be in direct paragraphs of items in the same list. */
function selectedListDepth(selection: TextSelection, itemType: NodeType): number | undefined {
  const { $from, $to } = selection;
  if (
    $from.depth < 3 ||
    $from.depth !== $to.depth ||
    $from.parent.type.name !== "paragraph" ||
    $to.parent.type.name !== "paragraph" ||
    $from.node(-1).type !== itemType ||
    $to.node(-1).type !== itemType ||
    $from.start(-2) !== $to.start(-2) ||
    !isList($from.node(-2))
  ) {
    return undefined;
  }
  const listDepth = $from.depth - 2;
  for (let level = listDepth - 1; level > 0; level--) {
    if ($from.node(level).type.name === "ask") return undefined;
  }
  return listDepth;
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

function canIndent($from: ResolvedPos, $to: ResolvedPos, listDepth: number): boolean {
  const start = $from.index(listDepth);
  if (start === 0) return false;
  // Count the new parent item and sublist as well as every existing container on the path.
  let depth = 2;
  for (let level = 1; level <= listDepth; level++) {
    if (countsTowardNesting($from.node(level))) depth++;
  }
  if (depth >= maxBlockNesting) return false;
  const list = $from.node(listDepth);
  const end = $to.indexAfter(listDepth);
  for (let index = start; index < end; index++) {
    if (!subtreeFits(list.child(index), depth)) return false;
  }
  return true;
}

function liftKeepingFollowingBlocks(
  lift: Command,
  state: EditorState,
  dispatch: (tr: Transaction) => void,
  listDepth: number
): boolean {
  const { $from } = state.selection;
  const itemDepth = listDepth - 1;
  const start = $from.after(listDepth);
  const end = $from.end(itemDepth);
  if (start === end) return lift(state, dispatch);

  // Native lift would leave these blocks behind in a new item, or refuse if they cannot
  // start an item. Lift with the list as the last child, then reattach the original blocks.
  const following = state.doc.slice(start, end);
  const tr = state.tr.delete(start, end);
  const trimmed = EditorState.create({ doc: tr.doc, selection: tr.selection });
  return lift(trimmed, (lifted) => {
    for (const step of lifted.steps) tr.step(step);
    const lastLiftedEnd = tr.selection.$to.end(itemDepth);
    dispatch(tr.replace(lastLiftedEnd, lastLiftedEnd, following).scrollIntoView());
  });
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
        const { selection, storedMarks } = state;
        if (!(selection instanceof TextSelection)) return false;
        const listDepth = selectedListDepth(selection, itemType);
        if (listDepth === undefined) return false;
        const { $from, $to } = selection;
        if (event.shiftKey) {
          // Never use the native command's other mode, which turns list items into blocks.
          if (
            listDepth < 2 ||
            $from.node(listDepth - 1).type !== itemType ||
            !isList($from.node(listDepth - 2))
          ) {
            return false;
          }
        } else if (!canIndent($from, $to, listDepth)) {
          return false;
        }
        const dispatch = storedMarks
          ? (tr: Transaction) => view.dispatch(tr.setStoredMarks(storedMarks))
          : view.dispatch;
        return event.shiftKey
          ? liftKeepingFollowingBlocks(lift, state, dispatch, listDepth)
          : sink(state, dispatch);
      },
    },
  });
});
