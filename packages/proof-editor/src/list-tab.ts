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
import { armListTabExit, armsListTabExit, cancelListTabExit, isListTabExit } from "./list-tab-exit";
import { taskFromBox } from "./outliner-actions";
import { readThePage } from "./progressive-build";
import { dispatchListKey, separateUndoStep } from "./shared-undo";
import { taskEnter } from "./task-enter";

function withoutShortcut(shortcuts: string | string[], key: string): string | string[] {
  if (typeof shortcuts === "string") return shortcuts === key ? [] : shortcuts;
  return shortcuts.filter((shortcut) => shortcut !== key);
}

/**
 * Removes the preset's Tab and Shift+Tab bindings. Otherwise the preset's sink and lift
 * bindings could still move list items when `listTabPlugin` declines either key.
 */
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

function touchesParagraph(item: Node, pos: number, from: number, to: number): boolean {
  pos++;
  for (let index = 0; index < item.childCount && pos < to; index++) {
    const block = item.child(index);
    const end = pos + block.nodeSize;
    if (block.type.name === "paragraph") {
      const contentStart = pos + 1;
      const contentEnd = end - 1;
      // A caret and an empty paragraph can touch the boundary without overlapping text.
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
  let inList = false;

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
    const list = $last.node(depth);
    const appendLift = (lifted: Transaction) => {
      // Native lift copies the old list's start; a newly formed sublist starts at 1.
      // An existing sublist that receives the later items keeps its own numbering.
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
      appendLift(lifted);
      const at = lifted.selection.$to.end(itemDepth);
      tr.step(new ReplaceStep(at, at, following));
      // Pair the deletion and insertion so anchors inside those blocks keep their offsets.
      relocated.appendMap(tr.mapping.maps[tr.steps.length - 1], removed);
    });
  }

  function visitList(list: Node, start: number, depth: number): void {
    const left = Math.max(0, from - start);
    const right = Math.min(list.content.size, to - start);
    // Sinking adds a containing item and a sublist to this item's path.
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
        if (touched) inList = true;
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
  if (!tr.docChanged) return inList ? tr : undefined;
  if (relocated) tr.setSelection(selection.map(tr.doc, relocated));
  // ProseMirror shows the selection just moved by the reader, not the page's saved location.
  return tr.scrollIntoView();
}

/**
 * The editor's Tab, or Shift+Tab where `outdent`, on the list items the selection of `state`
 * touches (`moveSelectedItems`), with the sink and lift commands of the state's own list items.
 * It is undefined where the selection is neither a text nor an all selection or touches no list
 * item, and changes nothing where it touches only items that cannot move. `listTabPlugin` runs
 * it for both keys, and `@legion/proof-editor/testing` gives it to a host's tests, so they run
 * the editor's own Tab.
 */
export function listTabTransaction(state: EditorState, outdent: boolean): Transaction | undefined {
  const { selection } = state;
  if (!(selection instanceof TextSelection || selection instanceof AllSelection)) {
    return undefined;
  }
  const itemType = state.schema.nodes.list_item;
  const commands = { itemType, sink: sinkListItem(itemType), lift: liftListItem(itemType) };
  return moveSelectedItems(state, selection, commands, outdent);
}

/** No input method is composing the key, and the editor is editable and focused. */
function editorTakesKey(view: EditorView, event: KeyboardEvent): boolean {
  return (
    event.keyCode !== 229 &&
    !event.isComposing &&
    view.editable &&
    !view.composing &&
    view.hasFocus()
  );
}

function canHandleTab(view: EditorView, event: KeyboardEvent): boolean {
  return (
    event.key === "Tab" &&
    !event.altKey &&
    !event.ctrlKey &&
    !event.metaKey &&
    editorTakesKey(view, event)
  );
}

/**
 * Enter's input rules, such as a code fence typed before the caret, which Milkdown's input rules
 * plugin runs ahead of every keymap (`customInputRules`). The plugin dispatches on the view it is
 * given, so it is given one whose `dispatch` is the command's.
 */
function enterInputRules(event: KeyboardEvent): Command {
  return (state, dispatch, view) => {
    const rules = customInputRulesKey.get(state);
    if (rules === undefined || dispatch === undefined || view === undefined) return false;
    const ruleView: EditorView = Object.create(view, { dispatch: { value: dispatch } });
    return rules.props.handleKeyDown?.call(rules, ruleView, event) === true;
  };
}

/**
 * Enter right after a box at the start of a list item's first paragraph: the task the box asks for
 * where the manifest allows it (`taskFromBox`), as an Undo step of its own in both histories, with
 * the typing of the box before it and what is typed next after it, as a space typed after the box
 * makes it (./outliner-actions.ts).
 */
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

/**
 * For Enter in a list item, Enter's input rules, the task a box before the caret asks for
 * (`taskOnEnter`) and then `split`: Enter in a task (`taskEnter`) and the command the commonmark
 * preset's list item keymap runs (`NextListItem`); for Backspace at an item's start,
 * `LiftFirstListItem`'s command. Only with no modifier held and when the editor takes the key;
 * null for any other key, place or state. `listTabPlugin` runs it ahead of the input rules plugin
 * and that keymap, so that its edit is a list key's own undo step (`dispatchListKey`). Where the
 * command declines, the keymaps take the key.
 */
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
    // A block whose parent is an item, where `splitListItem` acts; Enter elsewhere stays native.
    const { $from } = selection;
    const inItem = $from.depth > 0 && $from.node(-1).type === itemType;
    return inItem ? chainCommands(enterInputRules(event), taskOnEnter, split) : null;
  }
  if (!(selection instanceof TextSelection)) return null;
  const { $cursor } = selection;
  // The start of the item's first block, which the schema makes a paragraph.
  const atItemStart =
    $cursor !== null &&
    $cursor.parentOffset === 0 &&
    $cursor.index(-1) === 0 &&
    $cursor.node(-1).type === itemType;
  return atItemStart ? joinBackward : null;
}

export const listTabPlugin = $prose((ctx) => {
  const itemType = ctx.get(schemaCtx).nodes.list_item;
  const splitItem = splitListItem(itemType);
  const split = chainCommands(taskEnter(itemType, splitItem), splitItem);

  return new Plugin({
    props: {
      handleDOMEvents: {
        keydown(view, event) {
          if (isListTabExit(event)) return true;
          // The DOM caret can move before selectionchange reaches ProseMirror. Read it
          // before any keymap reads the selection, including the table's cell navigation.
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
          return itemKey(view.state, (tr) => dispatchListKey(view, tr), view);
        }
        if (!canHandleTab(view, event)) return false;
        const tr = listTabTransaction(view.state, event.shiftKey);
        if (!tr) return false;
        if (!tr.docChanged) return true;
        // A description is imported just before the first edit. Never merge that import or
        // another list key into this key's undo step, in either of the editor's undo managers:
        // `closeHistory` closes the local step, and `dispatchListKey` the shared one
        // (./shared-undo.ts).
        dispatchListKey(view, closeHistory(tr));
        return true;
      },
    },
    view: (view) => ({
      destroy: () => cancelListTabExit(view.dom),
    }),
  });
});
