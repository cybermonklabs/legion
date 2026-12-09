import { schemaCtx } from "@milkdown/core";
import type { Node, NodeType } from "@milkdown/kit/prose/model";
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

/**
 * Splits a checked task item as the commonmark preset's `NextListItem` does, with
 * `splitListItem`, and unchecks one of the two items in the same transaction, so one undo step
 * of either undo manager takes back both. `splitListItem` copies the item's attributes into the
 * item it makes, `checked` among them, so on its own the next item of a checked task came
 * checked, with words its writer never checked.
 *
 * The box stays with the item's words. The new item, after the caret, gets the empty box, unless
 * the split left the item before the caret with an empty paragraph alone and the new item holds
 * something: the caret stood at the start of the item's words, or on its empty first line above
 * its sublist, so the split moved them down, and the emptied item above gets the empty box.
 *
 * It declines, leaving Enter to the preset's binding, in any item but a checked task, where the
 * preset's split copies no wrong box: an unchecked task's next item is unchecked and a plain
 * item's is plain. It declines in an empty last block of its item too, which `splitListItem`
 * does not split: there it lifts the item out of a nested list, or declines itself.
 */
function splitCheckedTask(itemType: NodeType): Command {
  const split = splitListItem(itemType);
  return (state, dispatch, view) => {
    const { $from } = state.selection;
    if ($from.depth < 2) return false;
    const item = $from.node(-1);
    if (item.type !== itemType || item.attrs.checked !== true) return false;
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
 * Enter in a checked task item: `splitCheckedTask`, in the editor's keymap ahead of the preset's
 * own binding. Milkdown builds every keymap into one ProseMirror plugin, which it puts after the
 * ProseMirror plugins of each Milkdown plugin the editor uses, and after its input rules plugin,
 * whose `handleKeyDown` runs the input rules on Enter. A binding there keeps that order, where a
 * `handleKeyDown` of a plugin the editor uses would take Enter before those input rules. And every
 * path that offers a key to the `handleKeyDown` props reaches it: a desktop keydown, and the
 * Android and iOS paths `./caret-before-enter.ts` names.
 */
export const taskEnterKeymap = $shortcut((ctx) => {
  const command = splitCheckedTask(ctx.get(schemaCtx).nodes.list_item);
  return {
    Enter: { key: "Enter", onRun: () => command, priority: AHEAD_OF_THE_PRESETS_ENTER },
  };
});
