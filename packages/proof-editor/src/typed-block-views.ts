/**
 * The node views and plugins a host installs over the document's typed blocks that need nothing of
 * the host's own: the node view a block with slots for React takes (`SlottedBlockView`) and each
 * of its slots (`portalSlot`), the mark on the decision block the caret is inside
 * (`askBlockEditingPlugin`), and the refusal of a reading in an ask the server reads open
 * (`readingsInOpenAsksPlugin`). Dispatch installs them with its own decision-block, requirement and
 * typed-block views (`features/doc/ask-block.ts`).
 */

import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView, NodeView, ViewMutationRecord } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import { changedTopLevelBlocks } from "./changed-document-range";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

/**
 * A node view with host-owned chrome and optional slots a React portal fills and ProseMirror never
 * reads back: Dispatch's typed-block and requirement views. A slot needs a node view, as
 * Dispatch's decision block's does (`AskBlockView`): ProseMirror reads a DOM change inside a
 * spec-rendered node as a suspect edit and redraws the node from its state, which would wipe a
 * portal, so `ignoreMutation` excludes the slots and `stopEvent` keeps the keystrokes and clicks
 * in them out of the editor's keymaps. The slots stay mounted, and the portals in them with them,
 * while the block's own text changes; a changed id, type or attribute is another block, which
 * ProseMirror redraws (`update`).
 *
 * The host owns the attributes of the drawing's chrome as well: each element under `dom` that
 * neither holds the content hole nor sits inside it, such as a typed block's header. A change to
 * them is a DOM change ProseMirror would read as an edit, as above, so `ignoreMutation` ignores
 * it. Every other change takes ProseMirror's own rule: a change to the attributes of `dom`, of the
 * content hole or of an element that holds the hole or sits inside it, where the document's
 * attributes are drawn, and every change of children, text or selection outside the slots.
 */
export abstract class SlottedBlockView implements NodeView {
  abstract readonly dom: HTMLElement;
  abstract readonly contentDOM: HTMLElement | undefined;
  /** The view's slots, or none where it holds none. */
  protected abstract readonly slots: readonly HTMLElement[];
  private node: ProseMirrorNode;

  constructor(node: ProseMirrorNode) {
    this.node = node;
  }

  update(node: ProseMirrorNode): boolean {
    if (!node.sameMarkup(this.node)) {
      return false;
    }
    this.node = node;
    return true;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (this.slots.some((slot) => slot.contains(mutation.target))) {
      return true;
    }
    // Attributes on header chrome disjoint from the content hole belong to the host.
    // The root and any ancestor of the content hole still carry document attributes.
    if (
      mutation.type === "attributes" &&
      mutation.target !== this.dom &&
      this.dom.contains(mutation.target) &&
      !this.contentDOM?.contains(mutation.target) &&
      !mutation.target.contains(this.contentDOM ?? null)
    ) {
      return true;
    }
    // ProseMirror's own rule for everything else (`NodeViewDesc.ignoreMutation`).
    return this.contentDOM === undefined && mutation.type !== "selection";
  }

  stopEvent(event: Event): boolean {
    const { target } = event;
    return target instanceof Node && this.slots.some((slot) => slot.contains(target));
  }
}

/** One portal slot a node view gives React: a `not-prose` box ProseMirror does not edit, stamped
 *  with one `data-*` attribute. */
export function portalSlot(document: Document, dataKey: string, value: string): HTMLElement {
  const slot = document.createElement("div");
  // `not-prose` keeps the editor's Typography off everything React renders into the slot, as the
  // decision shell's own slots do.
  slot.className = "not-prose";
  slot.contentEditable = "false";
  slot.dataset[dataKey] = value;
  return slot;
}

/** The document position of the `ask` node the selection head sits inside, or undefined when
 * the caret is outside every decision block. */
export function editingAskBlockPos(state: EditorState): number | undefined {
  const $from = state.selection.$from;
  for (let depth = $from.depth; depth > 0; depth -= 1) {
    if ($from.node(depth).type.name === "ask") {
      return $from.before(depth);
    }
  }
  return undefined;
}

/** Marks the decision block the caret is inside with `data-dispatch-ask-editing="true"` and
 * clears it from every other, on each state update. The rows in the card render a block's options
 * for everyone; the source `- Option: description` list is the only place a human edits them, so
 * Dispatch's `styles.css` shows it only on the marked block — click into the question and the
 * source appears under it; click anywhere else in the document and it folds away. */
export const askBlockEditingPlugin = new Plugin({
  key: new PluginKey("dispatch-ask-block-editing"),
  view: (view) => {
    let marked: HTMLElement | undefined;
    const mark = (current: EditorView): void => {
      const pos = editingAskBlockPos(current.state);
      const target = pos === undefined ? null : current.nodeDOM(pos);
      const next = target instanceof HTMLElement ? target : undefined;
      if (marked !== undefined && marked !== next) {
        delete marked.dataset.dispatchAskEditing;
      }
      if (next !== undefined) {
        next.dataset.dispatchAskEditing = "true";
      }
      marked = next;
    };
    mark(view);
    return {
      destroy: () => {
        if (marked !== undefined) {
          delete marked.dataset.dispatchAskEditing;
        }
      },
      update: mark,
    };
  },
});

/** The answer state the server reads of the ask a block shows, by the block's id (the asks of
 *  the document's owner and its live text), or undefined while it reads none. */
export type AskStateOf = (blockId: string) => string | undefined;

/** Each reading of `doc` that stands in an ask block whose ask `askStateOf` reads open, by the
 *  ask block's id and the reading's. */
export function readingsInOpenAsks(doc: ProseMirrorNode, askStateOf: AskStateOf): Set<string> {
  return readingsBetween(doc, askStateOf, 0, doc.content.size);
}

function readingsBetween(
  doc: ProseMirrorNode,
  askStateOf: AskStateOf,
  from: number,
  to: number,
  visit?: () => void
): Set<string> {
  if (from === to) return new Set();
  const found = new Set<string>();
  doc.nodesBetween(from, to, (node) => {
    visit?.();
    if (node.type.name !== "ask") {
      return true;
    }
    const ask = String(node.attrs[BLOCK_ID_ATTR]);
    if (askStateOf(ask) === "open") {
      node.forEach((child) => {
        if (child.type.name === "reading") {
          found.add(`${ask}/${String(child.attrs[BLOCK_ID_ATTR])}`);
        }
      });
    }
    return false;
  });
  return found;
}

/** Refuses a local edit that leaves a reading in an ask the server reads as open, which it did
 *  not stand in before: a reading reads a decision, and an ask is one only once a person answers
 *  it, which the server holds on the ask alone, so the editor reads the ask's state from the
 *  server (`askStateOf`) rather than from the block. A remote update (y-prosemirror's sync,
 *  `y-sync$`) is never refused: the server settles what another writer wrote. */
export function readingsInOpenAsksPlugin(askStateOf: AskStateOf, visit?: () => void): Plugin {
  return new Plugin({
    key: new PluginKey("dispatch-readings-in-open-asks"),
    filterTransaction: (transaction, state) => {
      if (!transaction.docChanged || transaction.getMeta(ySyncPluginKey) !== undefined) {
        return true;
      }
      const change = changedTopLevelBlocks(state.doc, transaction.doc, [transaction]);
      const newOrigin = transaction.doc.resolve(0);
      const next = readingsBetween(
        transaction.doc,
        askStateOf,
        change ? newOrigin.posAtIndex(change.from) : 0,
        change ? newOrigin.posAtIndex(change.newEnd) : transaction.doc.content.size,
        visit
      );
      if (next.size === 0) return true;
      const oldOrigin = state.doc.resolve(0);
      const before = readingsBetween(
        state.doc,
        askStateOf,
        change ? oldOrigin.posAtIndex(change.from) : 0,
        change ? oldOrigin.posAtIndex(change.oldEnd) : state.doc.content.size,
        visit
      );
      // A reading the old document's changed blocks do not hold may stand outside them: a pasted
      // copy of an open ask keeps its block ids until `appendTransaction` mints new ones. The
      // blocks outside the range are the same on both sides, so the whole old document decides.
      let whole: Set<string> | undefined;
      for (const reading of next) {
        if (before.has(reading)) continue;
        whole ??= change
          ? readingsBetween(state.doc, askStateOf, 0, state.doc.content.size, visit)
          : before;
        if (!whole.has(reading)) {
          return false;
        }
      }
      return true;
    },
  });
}
