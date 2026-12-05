import { Plugin, PluginKey, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { gfm, wrapInTaskListInputRule } from "@milkdown/preset-gfm";
import { toggleTaskAtPos } from "proof-sdk-upstream/src/editor/plugins/task-checkboxes";
import { type BlockSchema, creatable } from "./block-schema";
import { foldAtSelection, foldHiding, toggleFold } from "./outliner-folds";
import { itemAt, moveSelectedOutline } from "./outliner-structure";
import { readThePage } from "./progressive-build";
import { dispatchAsOwnUndoStep, separateUndoStep } from "./shared-undo";

// Replace only the preset's unguarded task rule. Its schema and checkbox renderer stay.
export const outlinerGfm = gfm.filter((plugin) => plugin !== wrapInTaskListInputRule);

interface LinkRange {
  from: number;
  to: number;
}

const linkBoxKey = new PluginKey<LinkRange | null>("outline-link-box");

/** Matches the existing link renderer's schemes, plus Dispatch's own routed links. */
export function linkAddress(value: string): string | undefined {
  const address = value.trim();
  if (!address || /[\s\p{Cc}]/u.test(address)) return undefined;
  if (!/^(https?:\/\/|ftp:\/\/|mailto:|tel:|dispatch:\/\/)/i.test(address)) return undefined;
  try {
    const parsed = new URL(address);
    if (parsed.protocol === "dispatch:" && !parsed.host) return undefined;
    return address;
  } catch {
    return undefined;
  }
}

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

function writeLink(view: EditorView, range: LinkRange, address: string): void {
  if (view.isDestroyed || !view.editable) return;
  const mark = view.state.schema.marks.link.create({ href: address });
  const tr = view.state.tr;
  // Dispatch stores marks on text alone, never on images, breaks or other inline leaves.
  view.state.doc.nodesBetween(range.from, range.to, (node, pos) => {
    if (node.isText) {
      tr.addMark(Math.max(range.from, pos), Math.min(range.to, pos + node.nodeSize), mark);
    }
  });
  tr.setSelection(TextSelection.create(tr.doc, range.from, range.to)).setMeta(linkBoxKey, null);
  dispatchAsOwnUndoStep(view, tr);
}

function linkBox(view: EditorView, canLink: () => boolean) {
  const form = document.createElement("form");
  form.className = "proof-link-box";
  form.setAttribute("role", "dialog");
  form.setAttribute("aria-label", "Link address");
  form.setAttribute("aria-modal", "true");
  const label = document.createElement("label");
  label.textContent = "Address";
  const input = document.createElement("input");
  input.type = "text";
  input.inputMode = "url";
  input.setAttribute("autocomplete", "url");
  input.required = true;
  label.append(input);
  const save = document.createElement("button");
  save.type = "submit";
  save.textContent = "Apply";
  const cancel = document.createElement("button");
  cancel.type = "button";
  cancel.textContent = "Cancel";
  form.append(label, save, cancel);
  let open = false;
  function close(restore = true): void {
    if (!open) return;
    open = false;
    form.remove();
    if (!view.isDestroyed && linkBoxKey.getState(view.state)) {
      view.dispatch(view.state.tr.setMeta(linkBoxKey, null).setMeta("addToHistory", false));
    }
    if (restore && !view.isDestroyed) view.focus();
  }
  form.addEventListener("submit", (event) => {
    event.preventDefault();
    const address = linkAddress(input.value);
    input.setCustomValidity(address ? "" : "Enter a valid link address.");
    if (!address) {
      input.reportValidity();
      return;
    }
    const range = linkBoxKey.getState(view.state);
    if (range && view.editable && canLink()) writeLink(view, range, address);
    close();
  });
  input.addEventListener("input", () => input.setCustomValidity(""));
  cancel.addEventListener("click", () => close());
  form.addEventListener("keydown", (event) => {
    if (event.isComposing) return;
    if (event.key === "Escape") {
      event.preventDefault();
      close();
    }
    if (event.key === "Tab") {
      if (event.shiftKey && document.activeElement === input) {
        event.preventDefault();
        cancel.focus();
      } else if (!event.shiftKey && document.activeElement === cancel) {
        event.preventDefault();
        input.focus();
      }
    }
    event.stopPropagation();
  });
  const outside = (event: PointerEvent) => {
    if (open && event.target instanceof globalThis.Node && !form.contains(event.target))
      close(false);
  };
  document.addEventListener("pointerdown", outside, true);
  return {
    update() {
      const range = linkBoxKey.getState(view.state);
      if (!range || !view.editable || !canLink()) {
        close();
        return;
      }
      if (open) return;
      open = true;
      // marks() at `from` describes the character before the selection at a mark boundary.
      // Read the selected text instead, including when its first inline node is a hard break.
      let address: string | undefined;
      let foundText = false;
      view.state.doc.nodesBetween(range.from, range.to, (node) => {
        if (!foundText && node.isText) {
          foundText = true;
          address = node.marks.find((mark) => mark.type.name === "link")?.attrs.href;
        }
        return !foundText;
      });
      input.value = address ?? "";
      input.setCustomValidity("");
      document.body.append(form);
      input.focus();
    },
    destroy() {
      open = false;
      form.remove();
      document.removeEventListener("pointerdown", outside, true);
    },
  };
}

export function outlinerActionsPlugin(manifest?: BlockSchema) {
  const canLink = () => mayCreate(manifest, "mark", "link");
  const canTask = () => mayCreate(manifest, "node", "list_item");
  return $prose(
    () =>
      new Plugin<LinkRange | null>({
        key: linkBoxKey,
        state: {
          init: () => null,
          apply(tr, range) {
            const next = tr.getMeta(linkBoxKey) as LinkRange | null | undefined;
            if (next !== undefined) return next;
            if (!range || !tr.docChanged) return range;
            const from = tr.mapping.mapResult(range.from, 1);
            const to = tr.mapping.mapResult(range.to, -1);
            return from.deletedAcross || to.deletedAcross || from.pos >= to.pos
              ? null
              : { from: from.pos, to: to.pos };
          },
        },
        view: (view) => linkBox(view, canLink),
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
              const mac = navigator.userAgent.includes("Mac");
              const mod = mac ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
              const key = event.key.toLowerCase();
              const move =
                event.shiftKey &&
                !event.ctrlKey &&
                (mac ? event.metaKey && !event.altKey : event.altKey && !event.metaKey) &&
                (event.key === "ArrowUp" || event.key === "ArrowDown");
              const fold =
                mod &&
                event.altKey &&
                !event.shiftKey &&
                (event.key.toLowerCase() === "f" || (mac && event.code === "KeyF"));
              if (
                !(
                  move ||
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
              } else if (view.editable && move) {
                const tr = moveSelectedOutline(
                  view.state,
                  event.key === "ArrowUp" ? -1 : 1,
                  foldHiding(view.state)
                );
                if (tr) dispatchAsOwnUndoStep(view, tr);
                // A boundary move is still an editor command, not a browser selection command.
                handled = true;
              } else if (mod && event.key.toLowerCase() === "k" && canLink()) {
                const range = selectedText(view);
                if (range) {
                  view.dispatch(
                    view.state.tr.setMeta(linkBoxKey, range).setMeta("addToHistory", false)
                  );
                  handled = true;
                }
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
