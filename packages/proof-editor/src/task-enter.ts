import { schemaCtx } from "@milkdown/core";
import { chainCommands } from "@milkdown/kit/prose/commands";
import type { Node, NodeType, ResolvedPos } from "@milkdown/kit/prose/model";
import type { Command } from "@milkdown/kit/prose/state";
import { $shortcut } from "@milkdown/kit/utils";
import { splitListItem } from "@milkdown/prose/schema-list";

/**
 * The priority of this module's Enter binding: one above 50, the default that every other binding
 * of Enter in the editor's keymap holds (the commonmark preset's `NextListItem`, the gfm preset's
 * `ExitTable` and the base keymap's), so the keymap offers Enter to it first and to the others in
 * their own order after it.
 */
const AHEAD_OF_THE_PRESETS_ENTER = 51;

/** The item's one block is a paragraph with nothing in it. */
function holdsNothing(item: Node): boolean {
  return item.childCount === 1 && item.firstChild?.content.size === 0;
}

/** The list item of `itemType` that holds the block `$pos` stands in, or undefined where the
 *  block stands in no such item. */
function itemAround($pos: ResolvedPos, itemType: NodeType): Node | undefined {
  if ($pos.depth < 2) return undefined;
  const item = $pos.node(-1);
  return item.type === itemType ? item : undefined;
}

/**
 * Splits a checked task item as the commonmark preset's `NextListItem` does, with `split`, the
 * `splitListItem` of `itemType`, and unchecks one of the two items in the same transaction, so
 * one undo step of either undo manager takes back both. `splitListItem` copies the item's
 * attributes into the item it makes, `checked` among them, so on its own the next item of a
 * checked task came checked, with words its writer never checked.
 *
 * The box stays with the item's words. The new item, after the caret, gets the empty box, unless
 * the split left the item before the caret with an empty paragraph alone and the new item holds
 * something: the caret stood at the start of the item's words, or on its empty first line above
 * its sublist, so the split moved them down, and the emptied item above gets the empty box.
 *
 * It declines, leaving Enter to the preset's binding, in any item but a checked task, where the
 * preset's split copies no wrong box: an unchecked task's next item is unchecked and a plain
 * item's is plain. It declines in an empty last block of its item too, which `splitListItem`
 * does not split: there it lifts the item out of a nested list, or declines itself, and
 * `liftEmptyTask` takes the lift of an empty task.
 */
function splitCheckedTask(itemType: NodeType, split: Command): Command {
  return (state, dispatch, view) => {
    const { $from } = state.selection;
    const item = itemAround($from, itemType);
    if (item === undefined || item.attrs.checked !== true) return false;
    if ($from.parent.content.size === 0 && $from.indexAfter(-1) === item.childCount) return false;
    const pos = $from.before(-1);
    return split(
      state,
      dispatch &&
        ((tr) => {
          // The split keeps the item at `pos`, holding what came before the caret, and puts the
          // item it makes, holding what came after, right after it.
          const kept = tr.doc.nodeAt(pos);
          const made = kept && tr.doc.nodeAt(pos + kept.nodeSize);
          if (kept && made) {
            const movedDown = holdsNothing(kept) && !holdsNothing(made);
            tr.setNodeAttribute(movedDown ? pos : pos + kept.nodeSize, "checked", false);
          }
          dispatch(tr);
        }),
      view
    );
  };
}

/**
 * Lifts an empty task item that ends a nested list out one level as the commonmark preset's
 * `NextListItem` does, with `split`, the `splitListItem` of `itemType`, and gives the item the
 * lift makes an unchecked box in the same transaction, so one undo step of either undo manager
 * takes back both. The lift does not move the item: it deletes it and makes a new one with
 * `createAndFill`, which holds no `checked`, so on its own the lifted task came out a plain item,
 * where Shift-Tab, which moves the item itself, keeps it a task. The box is unchecked whether the
 * emptied task was checked or not, as the box of each new item Enter makes after a task is.
 *
 * It declines, leaving Enter to the preset's binding, in any item but a task, whose lift makes the
 * plain item it was, and in a task that holds anything but its one empty paragraph. It declines
 * where `splitListItem` lifts nothing too: in an item whose list stands in no other item, or one
 * that does not end its list.
 */
function liftEmptyTask(itemType: NodeType, split: Command): Command {
  return (state, dispatch, view) => {
    const item = itemAround(state.selection.$from, itemType);
    if (item === undefined || typeof item.attrs.checked !== "boolean") return false;
    if (!holdsNothing(item)) return false;
    return split(
      state,
      dispatch &&
        ((tr) => {
          // The lift puts the caret in the empty paragraph of the item it makes.
          const { $from: $made } = tr.selection;
          if (itemAround($made, itemType) !== undefined) {
            tr.setNodeAttribute($made.before(-1), "checked", false);
          }
          dispatch(tr);
        }),
      view
    );
  };
}

/**
 * Enter in a task item: `splitCheckedTask`, then `liftEmptyTask`, both with one `splitListItem`,
 * in the editor's keymap ahead of the preset's own binding. Milkdown builds every keymap into one
 * ProseMirror plugin, which it puts after the ProseMirror plugins of each Milkdown plugin the
 * editor uses, and after its input rules plugin, whose `handleKeyDown` runs the input rules on
 * Enter. A binding there keeps that order, where a `handleKeyDown` of a plugin the editor uses
 * would take Enter before those input rules. And every path that offers a key to the
 * `handleKeyDown` props reaches it: a desktop keydown, and the Android and iOS paths
 * `./caret-before-enter.ts` names.
 */
export const taskEnterKeymap = $shortcut((ctx) => {
  const itemType = ctx.get(schemaCtx).nodes.list_item;
  const split = splitListItem(itemType);
  const command = chainCommands(splitCheckedTask(itemType, split), liftEmptyTask(itemType, split));
  return {
    Enter: { key: "Enter", onRun: () => command, priority: AHEAD_OF_THE_PRESETS_ENTER },
  };
});
