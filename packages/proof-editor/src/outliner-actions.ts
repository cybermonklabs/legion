import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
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

// Replace only the preset's unguarded task rule. Its schema and checkbox renderer stay.
export const outlinerGfm = gfm.filter((plugin) => plugin !== wrapInTaskListInputRule);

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

export function outlinerActionsPlugin(manifest?: BlockSchema) {
  const canLink = () => mayCreate(manifest, "mark", "link");
  const canTask = () => mayCreate(manifest, "node", "list_item");
  return $prose(
    () =>
      new Plugin({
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
              } else if (view.editable && event.key === "Enter" && canTask()) {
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
            if (view.isDestroyed || !view.editable || !canTask() || text !== " " || from !== to)
              return false;
            const $from = view.state.doc.resolve(from);
            const item = itemAt($from);
            if (
              !item ||
              item.node.attrs.checked != null ||
              $from.parent.type.name !== "paragraph" ||
              $from.before() !== item.pos + 1 ||
              $from.parentOffset !== 3
            )
              return false;
            const marker = $from.parent.textBetween(0, 3);
            if (marker !== "[ ]" && marker !== "[x]") return false;
            const tr = view.state.tr.delete(from - 3, to).setNodeMarkup(item.pos, undefined, {
              ...item.node.attrs,
              checked: marker === "[x]",
            });
            // The existing task plugin owns the sole checkbox renderer.
            dispatchAsOwnUndoStep(view, tr);
            return true;
          },
        },
      })
  );
}
