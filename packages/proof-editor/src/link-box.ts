import { createButton, createField, createPopup } from "@legion/design/dom";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  type PluginSpec,
  TextSelection,
} from "@milkdown/kit/prose/state";
import { StepMap } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { markAsTyped } from "./authored-tracker";
import { type BlockSchema, creatable, elementVersions } from "./block-schema";
import { blockIdOf } from "./editor/schema/block-ids";
import { diffSpans } from "./editor/schema/block-ids-plugin";
import { hasMod } from "./outliner-keys";
import { blockWithId } from "./record-mark-retype";
import { dispatchAsOwnUndoStep } from "./shared-undo";

export interface LinkRange {
  from: number;
  to: number;
}

interface LinkBoxSpec extends PluginSpec<LinkRange | null> {
  canLink(): boolean;
}

const linkBoxKey = new PluginKey<LinkRange | null>("link-box");

function mayLink(state: EditorState): boolean {
  return (linkBoxKey.get(state)?.spec as LinkBoxSpec | undefined)?.canLink() === true;
}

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

export function linkFitsAt(state: EditorState): boolean {
  const link = state.schema.marks.link;
  const { $head, empty } = state.selection;
  return (
    empty &&
    link !== undefined &&
    $head.parent.inlineContent &&
    $head.parent.type.allowsMarkType(link) &&
    mayLink(state)
  );
}

export function writeLink(view: EditorView, range: LinkRange, address: string): void {
  if (view.isDestroyed || !view.editable) return;
  const { schema } = view.state;
  const mark = schema.marks.link.create({ href: address });
  const tr = view.state.tr;
  if (range.from === range.to) {
    const $at = tr.doc.resolve(range.from);
    if (!$at.parent.inlineContent || !$at.parent.type.allowsMarkType(mark.type)) return;
    tr.insert(range.from, schema.text(address, mark.addToSet($at.marks())));
    markAsTyped(view.state, tr, range.from, range.from + address.length);
    tr.setSelection(TextSelection.create(tr.doc, range.from + address.length));
    dispatchAsOwnUndoStep(view, tr.removeStoredMark(mark.type).setMeta(linkBoxKey, null));
    return;
  }
  view.state.doc.nodesBetween(range.from, range.to, (node, pos) => {
    if (node.isText) {
      tr.addMark(Math.max(range.from, pos), Math.min(range.to, pos + node.nodeSize), mark);
    }
  });
  tr.setSelection(TextSelection.create(tr.doc, range.from, range.to)).setMeta(linkBoxKey, null);
  dispatchAsOwnUndoStep(view, tr);
}

export function openLinkBox(view: EditorView, range: LinkRange): boolean {
  if (view.isDestroyed || !view.editable || !mayLink(view.state)) return false;
  view.dispatch(view.state.tr.setMeta(linkBoxKey, range).setMeta("addToHistory", false));
  return true;
}

export function closeLinkBox(view: EditorView): void {
  if (view.isDestroyed || !linkBoxKey.getState(view.state)) return;
  view.dispatch(view.state.tr.setMeta(linkBoxKey, null).setMeta("addToHistory", false));
}

function linkBox(view: EditorView) {
  const form = createPopup(document, { room: "form", tag: "form" });
  form.classList.add("proof-link-box");
  form.setAttribute("role", "dialog");
  form.setAttribute("aria-label", "Link address");
  form.setAttribute("aria-modal", "true");
  const field = createField(document, {
    label: "Address",
    inputMode: "url",
    autocomplete: "url",
    required: true,
  });
  field.root.classList.add("proof-link-field");
  const { input } = field;
  const save = createButton(document, { label: "Apply", look: "primary", type: "submit" });
  const cancel = createButton(document, { label: "Cancel", look: "secondary" });
  form.append(field.root, save, cancel);
  let open = false;
  function close(restore = true): void {
    if (!open) return;
    open = false;
    form.remove();
    closeLinkBox(view);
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
    if (range && view.editable && mayLink(view.state)) writeLink(view, range, address);
    close();
  });
  input.addEventListener("input", () => input.setCustomValidity(""));
  cancel.addEventListener("click", () => close());
  form.addEventListener("keydown", (event) => {
    if (event.isComposing) return;
    if (hasMod(event) && !event.altKey && !event.shiftKey && event.key.toLowerCase() === "k") {
      close();
      return;
    }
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
      if (!range || !view.editable || !mayLink(view.state)) {
        close();
        return;
      }
      if (open) return;
      open = true;
      let address: string | undefined;
      let foundText = range.from === range.to;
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

function movedByDifference(
  range: LinkRange,
  before: ProseMirrorNode,
  after: ProseMirrorNode
): LinkRange | null {
  const {
    before: [old],
    after: [made],
  } = diffSpans(before, after);
  if (!old || !made) return range;
  const caret = range.from === range.to;
  if (
    caret
      ? old.from < range.from && old.to > range.from
      : old.from < range.to && old.to > range.from
  ) {
    return null;
  }
  const map = new StepMap([old.from, old.to - old.from, made.to - made.from]);
  const kept = map.map(range.from, 1);
  return caret ? { from: kept, to: kept } : { from: kept, to: map.map(range.to, -1) };
}

function keptRange(
  range: LinkRange,
  before: ProseMirrorNode,
  after: ProseMirrorNode
): LinkRange | null {
  const kept = movedByDifference(range, before, after);
  if (kept) return kept;
  const $from = before.resolve(range.from);
  const id = blockIdOf($from.parent);
  if (!id || !$from.parent.isTextblock || !$from.sameParent(before.resolve(range.to))) return null;
  const found = blockWithId(after, id);
  if (!found) return null;
  const start = $from.start();
  const inBlock = movedByDifference(
    { from: range.from - start, to: range.to - start },
    $from.parent,
    found.block
  );
  return inBlock && { from: found.base + inBlock.from, to: found.base + inBlock.to };
}

export function linkBoxPlugin(manifest?: BlockSchema) {
  const spec: LinkBoxSpec = {
    key: linkBoxKey,
    canLink: () =>
      !manifest || creatable(manifest.version, elementVersions(manifest, "mark", "link")),
    state: {
      init: () => null,
      apply(tr, range, oldState) {
        const next = tr.getMeta(linkBoxKey) as LinkRange | null | undefined;
        if (next !== undefined) return next;
        if (!range || !tr.docChanged) return range;
        return keptRange(range, oldState.doc, tr.doc);
      },
    },
    view: linkBox,
  };
  return $prose(() => new Plugin(spec));
}
