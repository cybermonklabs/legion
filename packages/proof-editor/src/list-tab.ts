import { schemaCtx } from "@milkdown/core";
import type { Ctx } from "@milkdown/kit/ctx";
import { customInputRulesKey } from "@milkdown/kit/prose";
import { chainCommands, joinBackward } from "@milkdown/kit/prose/commands";
import { closeHistory } from "@milkdown/kit/prose/history";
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
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { listItemKeymap } from "@milkdown/preset-commonmark";
import { liftListItem, sinkListItem, splitListItem } from "@milkdown/prose/schema-list";
import { maxBlockNesting } from "./block-nesting";
import { armListTabExit, armsListTabExit, isListTabExit } from "./list-tab-exit";
import { taskFromBox } from "./outliner-actions";
import type { OutlineNode } from "./outliner-structure";
import { readThePage } from "./progressive-build";
import { dispatchListKey, separateUndoStep } from "./shared-undo";

function withoutShortcut(shortcuts: string | string[], key: string): string | string[] {
  if (typeof shortcuts === "string") return shortcuts === key ? [] : shortcuts;
  return shortcuts.filter((shortcut) => shortcut !== key);
}

export function configureListTab(ctx: Ctx): void {
  ctx.update(listItemKeymap.key, (prev) => ({
    ...prev,
    SinkListItem: {
      ...prev.SinkListItem,
      shortcuts: withoutShortcut(prev.SinkListItem.shortcuts, "Tab"),
    },
    LiftListItem: {
      ...prev.LiftListItem,
      shortcuts: withoutShortcut(prev.LiftListItem.shortcuts, "Shift-Tab"),
    },
  }));
}

function isList(node: Node): boolean {
  return node.type.name === "bullet_list" || node.type.name === "ordered_list";
}

function hasOuterList($pos: ResolvedPos, depth: number, itemType: NodeType): boolean {
  return depth >= 3 && $pos.node(depth - 1).type === itemType && isList($pos.node(depth - 2));
}

function countsTowardNesting(node: Node): boolean {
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

function touchesParagraph(item: Node, pos: number, from: number, to: number): boolean {
  pos++;
  for (let index = 0; index < item.childCount && pos < to; index++) {
    const block = item.child(index);
    const end = pos + block.nodeSize;
    if (block.type.name === "paragraph") {
      const contentStart = pos + 1;
      const contentEnd = end - 1;
      const selected =
        from === to || contentStart === contentEnd
          ? from <= contentEnd && contentStart <= to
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
  { itemType, sink, lift }: { itemType: NodeType; sink: Command; lift: Command },
  outdent: boolean
): Transaction | undefined {
  const { from, to } = selection;
  const command = outdent ? lift : sink;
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
    const $first = tr.doc.resolve(mapping.map(first + 2));
    const depth = $first.depth - 2;
    if (outdent && !hasOuterList($first, depth, itemType)) return false;
    const $last = first === last ? $first : tr.doc.resolve(mapping.map(last + 2));

    const group = EditorState.create({ doc: tr.doc, selection: new TextSelection($first, $last) });
    if (!outdent) return command(group, appendSteps);
    const itemDepth = depth - 1;
    const list = $last.node(depth);
    const appendLift = (lifted: Transaction) => {
      if (
        list.type.name === "ordered_list" &&
        list.attrs.order !== 1 &&
        $last.indexAfter(depth) < list.childCount &&
        $last.node(depth + 1).lastChild?.type !== list.type
      ) {
        const $to = lifted.selection.$to;
        const adopted = $to.node(itemDepth).lastChild;
        if (adopted) {
          lifted.setNodeAttribute($to.end(itemDepth) - adopted.nodeSize, "order", 1);
        }
      }
      appendSteps(lifted);
    };
    const start = $first.after(depth);
    const end = $first.end(itemDepth);
    if (start === end) return command(group, appendLift);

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
      appendLift(lifted);
      const at = lifted.selection.$to.end(itemDepth);
      tr.step(new ReplaceStep(at, at, following));
      relocated.appendMap(tr.mapping.maps[tr.steps.length - 1], removed);
    });
  }

  function visitList(list: Node, start: number, depth: number): void {
    const left = Math.max(0, from - start);
    const right = Math.min(list.content.size, to - start);
    const indent = depth + 2;
    const moved: { first: number; end: number }[] = [];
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
        const touched = touchesParagraph(item, pos, from, to);
        if ((outdent || index > 0) && touched && (outdent || subtreeFits(item, indent))) {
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
    if (moved.length === 1 && moved[0].first <= from && to <= moved[0].end) return;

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
        if (node.type.name === "ask") return false;
        if (isList(node)) {
          visitList(node, pos + 1, depth + 1);
        } else if (countsTowardNesting(node)) {
          visitBlocks(node, pos + 1, depth + 1);
        }
        return false;
      },
      start
    );
  }

  visitBlocks(state.doc, 0, 0);
  if (!tr.docChanged) return undefined;
  if (relocated) tr.setSelection(selection.map(tr.doc, relocated));
  // ProseMirror shows the selection just moved by the reader, not the page's saved location.
  return tr.scrollIntoView();
}

export function editSelectedListItems(
  state: EditorState,
  rows: readonly OutlineNode[],
  outdent: boolean
): Transaction | undefined {
  const sorted = [...rows].sort((a, b) => a.pos - b.pos);
  const first = sorted[0];
  const last = sorted.at(-1);
  if (!first || !last) return undefined;
  const $start = state.doc.resolve(first.pos);
  const ancestors = Array.from({ length: $start.depth }, (_, index) => $start.node(index + 1));
  const itemType = state.schema.nodes.list_item;
  if (
    sorted.some(
      ({ node, pos }, index) =>
        node.type !== itemType ||
        node.firstChild?.type.name !== "paragraph" ||
        (index > 0 && sorted[index - 1].pos + sorted[index - 1].node.nodeSize !== pos)
    ) ||
    (!outdent && $start.index() === 0) ||
    ancestors.some((node) => node.type.name === "ask")
  )
    return undefined;
  const depth = ancestors.filter(countsTowardNesting).length;
  if (!outdent && sorted.some(({ node }) => !subtreeFits(node, depth + 2))) return undefined;
  const selection = TextSelection.create(
    state.doc,
    first.pos + 2,
    last.pos + 2 + (last.node.firstChild?.content.size ?? 0)
  );
  return moveSelectedItems(
    state,
    selection,
    { itemType, sink: sinkListItem(itemType), lift: liftListItem(itemType) },
    outdent
  );
}

function editorTakesKey(view: EditorView, event: KeyboardEvent): boolean {
  return (
    event.keyCode !== 229 &&
    !event.isComposing &&
    view.editable &&
    !view.composing &&
    view.hasFocus()
  );
}

export function canHandleTab(view: EditorView, event: KeyboardEvent): boolean {
  return (
    event.key === "Tab" &&
    !event.altKey &&
    !event.ctrlKey &&
    !event.metaKey &&
    editorTakesKey(view, event)
  );
}

function enterInputRules(event: KeyboardEvent): Command {
  return (state, dispatch, view) => {
    const rules = customInputRulesKey.get(state);
    if (rules === undefined || dispatch === undefined || view === undefined) return false;
    const ruleView: EditorView = Object.create(view, { dispatch: { value: dispatch } });
    return rules.props.handleKeyDown?.call(rules, ruleView, event) === true;
  };
}

const taskOnEnter: Command = (state, dispatch, view) => {
  const { selection } = state;
  const at = selection instanceof TextSelection ? selection.$cursor?.pos : undefined;
  const tr = at === undefined ? null : taskFromBox(state, at);
  if (tr === null) return false;
  if (dispatch) {
    dispatch(closeHistory(tr));
    if (view) separateUndoStep(view);
  }
  return true;
};

function listItemKeyCommand(
  view: EditorView,
  event: KeyboardEvent,
  itemType: NodeType,
  split: Command
): Command | null {
  if (event.key !== "Enter" && event.key !== "Backspace") return null;
  if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return null;
  if (!editorTakesKey(view, event)) return null;
  const { selection } = view.state;
  if (event.key === "Enter") {
    const { $from } = selection;
    const inItem = $from.depth > 0 && $from.node(-1).type === itemType;
    return inItem ? chainCommands(enterInputRules(event), taskOnEnter, split) : null;
  }
  if (!(selection instanceof TextSelection)) return null;
  const { $cursor } = selection;
  const atItemStart =
    $cursor !== null &&
    $cursor.parentOffset === 0 &&
    $cursor.index(-1) === 0 &&
    $cursor.node(-1).type === itemType;
  return atItemStart ? joinBackward : null;
}

export const listTabPlugin = $prose((ctx) => {
  const itemType = ctx.get(schemaCtx).nodes.list_item;
  const commands = { itemType, sink: sinkListItem(itemType), lift: liftListItem(itemType) };
  const split = splitListItem(itemType);

  return new Plugin({
    props: {
      handleDOMEvents: {
        keydown(view, event) {
          if (isListTabExit(event)) return true;
          if (canHandleTab(view, event)) {
            readThePage(view);
          }
          return false;
        },
      },
      handleKeyDown(view, event) {
        if (armsListTabExit(event) && editorTakesKey(view, event)) {
          armListTabExit(view.dom);
          return true;
        }
        const itemKey = listItemKeyCommand(view, event, itemType, split);
        if (itemKey !== null) {
          return itemKey(view.state, (tr) => dispatchListKey(view, closeHistory(tr)), view);
        }
        if (!canHandleTab(view, event)) return false;
        const { state } = view;
        const { selection } = state;
        if (!(selection instanceof TextSelection || selection instanceof AllSelection)) {
          return false;
        }
        const tr = moveSelectedItems(state, selection, commands, event.shiftKey);
        if (tr === undefined) return false;
        dispatchListKey(view, closeHistory(tr));
        return view.state.doc !== state.doc;
      },
    },
  });
});
