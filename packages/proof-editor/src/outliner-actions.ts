import {
  type EditorState,
  Plugin,
  PluginKey,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { gfm, wrapInTaskListInputRule } from "@milkdown/preset-gfm";
import { toggleTaskAtPos } from "proof-sdk-upstream/src/editor/plugins/task-checkboxes";
import { type BlockSchema, creatable } from "./block-schema";
import { type LinkRange, linkAddress, openLinkBox, writeLink } from "./link-box";
import { foldAtSelection, toggleFold, visibleSiblings } from "./outliner-folds";
import { hasMod, isMac, moveDirection } from "./outliner-keys";
import { itemAt, moveSelectedOutline } from "./outliner-structure";
import { readThePage } from "./progressive-build";
import { dispatchAsOwnUndoStep, separateUndoStep } from "./shared-undo";

// Replace only the preset's unguarded task rule, which made a task on any Enter after a box, with
// a modifier held too, and where the manifest lets the editor make no list item. A space typed
// after the box (below) and a plain Enter in the item (./list-tab.ts) make it through
// `taskFromBox`. The preset's schema and checkbox renderer stay.
export const outlinerGfm = gfm.filter((plugin) => plugin !== wrapInTaskListInputRule);

/** The outliner actions' plugin, whose state says whether the manifest lets the editor make a list
 *  item, and so make one a task. */
const outlinerActionsKey = new PluginKey<boolean>("outliner-actions");

function mayCreate(
  manifest: BlockSchema | undefined,
  kind: "mark" | "node",
  name: string
): boolean {
  if (!manifest) return true;
  const element = (kind === "mark" ? manifest.marks : manifest.nodes)?.find(
    (item) => item.name === name
  );
  return creatable(manifest.version, element);
}

/** Whether the manifest lets the editor of `state` make a list item, and so make one a task: the
 *  outliner actions' plugin's state, false where that plugin is not installed. */
export function mayMakeTask(state: EditorState): boolean {
  return outlinerActionsKey.getState(state) === true;
}

function selectedText(view: EditorView): LinkRange | undefined {
  const { selection, doc, schema } = view.state;
  if (
    !view.editable ||
    !(selection instanceof TextSelection) ||
    selection.empty ||
    !schema.marks.link
  ) {
    return undefined;
  }
  let text = false;
  let allowed = true;
  doc.nodesBetween(selection.from, selection.to, (node, _pos, parent) => {
    if (node.isText) {
      if (!parent?.type.allowsMarkType(schema.marks.link)) allowed = false;
      else text = true;
    }
  });
  return text && allowed ? { from: selection.from, to: selection.to } : undefined;
}

/** The task that a box, `[ ]` or `[x]`, at the start of a list item's first paragraph and ending
 *  at `at` asks for: the box deleted and the item made a task, checked for `[x]`. Null where the
 *  manifest lets the editor make no list item (`outlinerActionsPlugin`), anywhere else, and in an
 *  item that is a task already. */
export function taskFromBox(state: EditorState, at: number): Transaction | null {
  if (!mayMakeTask(state)) return null;
  const $at = state.doc.resolve(at);
  const item = $at.depth > 1 ? $at.node(-1) : undefined;
  if (
    item?.type.name !== "list_item" ||
    item.attrs.checked != null ||
    $at.parent.type.name !== "paragraph" ||
    $at.index(-1) !== 0 ||
    $at.parentOffset !== 3 ||
    ($at.depth > 2 && $at.node(-3).type.name === "ask")
  )
    return null;
  const marker = $at.parent.textBetween(0, 3);
  if (marker !== "[ ]" && marker !== "[x]") return null;
  return state.tr.delete(at - 3, at).setNodeMarkup($at.before(-1), undefined, {
    ...item.attrs,
    checked: marker === "[x]",
  });
}

export function outlinerActionsPlugin(manifest?: BlockSchema) {
  const canLink = () => mayCreate(manifest, "mark", "link");
  return $prose(
    () =>
      new Plugin<boolean>({
        key: outlinerActionsKey,
        state: { init: () => mayCreate(manifest, "node", "list_item"), apply: (_tr, may) => may },
        props: {
          handleDOMEvents: {
            keydown(view, event) {
              if (
                view.isDestroyed ||
                event.defaultPrevented ||
                event.isComposing ||
                view.composing ||
                !view.hasFocus()
              )
                return false;
              const mac = isMac();
              const mod = hasMod(event);
              const key = event.key.toLowerCase();
              const move = moveDirection(event);
              const fold =
                mod &&
                event.altKey &&
                !event.shiftKey &&
                (event.key.toLowerCase() === "f" || (mac && event.code === "KeyF"));
              if (
                !(
                  move !== undefined ||
                  fold ||
                  (mod &&
                    !event.altKey &&
                    !event.shiftKey &&
                    (key === "k" || event.key === "Enter"))
                )
              )
                return false;
              readThePage(view);
              let handled = false;
              if (fold) {
                const pos = foldAtSelection(view.state);
                handled = pos !== undefined && toggleFold(view, pos);
              } else if (view.editable && move !== undefined) {
                const tr = moveSelectedOutline(view.state, move, visibleSiblings(view.state));
                if (tr) dispatchAsOwnUndoStep(view, tr);
                // A boundary move is still an editor command, not a browser selection command.
                handled = true;
              } else if (mod && event.key.toLowerCase() === "k" && canLink()) {
                const range = selectedText(view);
                handled = range !== undefined && openLinkBox(view, range);
              } else if (view.editable && event.key === "Enter" && mayMakeTask(view.state)) {
                const item = itemAt(view.state.selection.$from);
                if (item?.node.attrs.checked != null) {
                  separateUndoStep(view);
                  handled = toggleTaskAtPos(view, item.pos);
                  separateUndoStep(view);
                }
              }
              if (handled) event.preventDefault();
              return handled;
            },
            paste(view, event) {
              if (view.isDestroyed || !view.editable || !canLink()) return false;
              readThePage(view);
              const range = selectedText(view);
              const address = linkAddress(event.clipboardData?.getData("text/plain") ?? "");
              if (!range || !address) return false;
              event.preventDefault();
              writeLink(view, range, address);
              return true;
            },
          },
          handleTextInput(view, from, to, text) {
            if (view.isDestroyed || !view.editable || text !== " " || from !== to) return false;
            const tr = taskFromBox(view.state, from);
            if (!tr) return false;
            // The existing task plugin owns the sole checkbox renderer.
            dispatchAsOwnUndoStep(view, tr);
            return true;
          },
        },
      })
  );
}
