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
import { type BlockSchema, creatable } from "./block-schema";
import { blockIdOf } from "./editor/schema/block-ids";
import { dispatchAsOwnUndoStep } from "./shared-undo";

/** The text a link goes on. An empty range is a caret, where the link's text is its address. */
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

/** Whether the box can write a link at the caret: the editor may create the mark, and the
 *  caret's block takes it. */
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
    // The caret goes after the link, and a character typed there is not part of it.
    tr.setSelection(TextSelection.create(tr.doc, range.from + address.length));
    dispatchAsOwnUndoStep(view, tr.removeStoredMark(mark.type).setMeta(linkBoxKey, null));
    return;
  }
  // Dispatch stores marks on text alone, never on images, breaks or other inline leaves.
  view.state.doc.nodesBetween(range.from, range.to, (node, pos) => {
    if (node.isText) {
      tr.addMark(Math.max(range.from, pos), Math.min(range.to, pos + node.nodeSize), mark);
    }
  });
  tr.setSelection(TextSelection.create(tr.doc, range.from, range.to)).setMeta(linkBoxKey, null);
  dispatchAsOwnUndoStep(view, tr);
}

/** Opens the address box over `range`, and answers whether it opened. */
export function openLinkBox(view: EditorView, range: LinkRange): boolean {
  if (view.isDestroyed || !view.editable || !mayLink(view.state)) return false;
  view.dispatch(view.state.tr.setMeta(linkBoxKey, range).setMeta("addToHistory", false));
  return true;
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
      // A caret has no text yet: its link is a new one.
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

/**
 * `range`, in offsets of `before`'s content, moved to `after`'s by the two contents' own
 * difference; null where that difference removes or rewrites the range's own text, or, for a
 * caret, a stretch the caret stands inside.
 */
function movedByDifference(
  range: LinkRange,
  before: ProseMirrorNode,
  after: ProseMirrorNode
): LinkRange | null {
  const from = before.content.findDiffStart(after.content);
  const end = from === null ? null : before.content.findDiffEnd(after.content);
  if (from === null || end === null) return range;
  // Where the two ends overlap, a run repeated on both sides of the change, both move up by the
  // overlap, as ProseMirror's own document comparison does.
  const overlap = Math.max(from - Math.min(end.a, end.b), 0);
  const to = end.a + overlap;
  const caret = range.from === range.to;
  if (caret ? from < range.from && to > range.from : from < range.to && to > range.from) {
    return null;
  }
  const map = new StepMap([from, to - from, end.b + overlap - from]);
  const kept = map.map(range.from, 1);
  return caret ? { from: kept, to: kept } : { from: kept, to: map.map(range.to, -1) };
}

/**
 * `range` of `before`, where it stands in `after`; null where the change between them removes or
 * rewrites the range's own text, or, for a caret, removes the block it stands in.
 *
 * The range moves by the two documents' own difference, not by the transaction's mapping:
 * y-prosemirror writes another reader's change, and a local replace of the whole document writes
 * the reader's, as one step that maps every position as deleted. The difference is exact for each
 * position outside the text it rewrote. One transaction can change text on both sides of the
 * range, as an agent's edit of several blocks does, so where the whole documents' difference
 * reaches over the range, the range's own textblock, found again by its block id, is compared
 * alone. A range over several blocks has no such block, and that change closes the box.
 */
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
  let block: { node: ProseMirrorNode; start: number } | undefined;
  after.descendants((node, pos) => {
    if (block) return false;
    if (node.isTextblock && blockIdOf(node) === id) block = { node, start: pos + 1 };
    return !node.isTextblock;
  });
  if (!block) return null;
  const start = $from.start();
  const inBlock = movedByDifference(
    { from: range.from - start, to: range.to - start },
    $from.parent,
    block.node
  );
  return inBlock && { from: block.start + inBlock.from, to: block.start + inBlock.to };
}

/**
 * The link address box: a link over the selected text, or at a caret a link whose text is its
 * address. It writes a link only where an editor of `manifest`'s version may create the mark.
 */
export function linkBoxPlugin(manifest?: BlockSchema) {
  const canLink = () =>
    !manifest ||
    creatable(
      manifest.version,
      manifest.marks?.find((mark) => mark.name === "link")
    );
  const spec: LinkBoxSpec = {
    key: linkBoxKey,
    canLink,
    state: {
      init: () => null,
      apply(tr, range, oldState) {
        const next = tr.getMeta(linkBoxKey) as LinkRange | null | undefined;
        if (next !== undefined) return next;
        if (!range || !tr.docChanged) return range;
        return keptRange(range, oldState.doc, tr.doc);
      },
    },
    view: (view) => linkBox(view, canLink),
  };
  return $prose(() => new Plugin(spec));
}
