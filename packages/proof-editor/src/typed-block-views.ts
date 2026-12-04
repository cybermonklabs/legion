/**
 * The node views and plugins a host installs over the document's typed blocks that need nothing of
 * the host's own: the slot under the block a thread is anchored to (`AnchoredBlockView`), the mark
 * on the decision block the caret is inside (`askBlockEditingPlugin`), and the refusal of a reading
 * in an ask the server reads open (`readingsInOpenAsksPlugin`). Dispatch installs them with its own
 * decision-block and typed-block views (`features/doc/ask-block.ts`).
 */

import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView, NodeView, ViewMutationRecord } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import { changedTopLevelBlocks } from "./changed-document-range";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

/** The next key a mounted anchored view's host is published under, for React keys. */
let nextHostKey = 0;

/**
 * A thread's host slot under the block it is anchored to: the element a React portal fills, and
 * which ProseMirror never reads back (`ignoreMutation`).
 */
export interface AnchoredBlockHost {
  readonly blockId: string;
  /** Stable per mounted view in the editor, for React keys. */
  readonly key: number;
  readonly slot: HTMLElement;
}

/** Which block hosts a thread, and who to tell when its slot comes and goes. */
export interface AnchoredBlock {
  readonly blockId: string;
  /** The live slot, or `undefined` once no view holds one: the block left the document, or the
   *  editor was torn down. */
  readonly onHostChange: (host: AnchoredBlockHost | undefined) => void;
}

/** Draws a node exactly as ProseMirror's own default view would: its schema's `toDOM`, which for
 * every block of the Proof schema is the one that stamps `data-block-id` (`withBlockIdSpec` in
 * `./editor/schema/block-ids.ts`). Reading the spec rather than writing a drawing of our own is
 * what keeps a plain paragraph or heading drawn the way the document draws it. */
function renderBlockSpec(
  node: ProseMirrorNode,
  document: Document
): { dom: HTMLElement; contentDOM: HTMLElement | undefined } {
  const toDOM = node.type.spec.toDOM;
  if (toDOM === undefined) {
    throw new Error(`the ${node.type.name} block has no DOM spec of its own to draw`);
  }
  const { contentDOM, dom } = DOMSerializer.renderSpec(document, toDOM(node));
  return { contentDOM, dom: dom as HTMLElement };
}

/**
 * The node view of a plain block - a paragraph, a heading, a quote - which has none today. It
 * draws the block by its own schema spec and, for the one block a thread is anchored to, wraps
 * that drawing beside a slot a React portal fills, so the thread is drawn inside the document
 * column directly below its block without a line of DOM being injected into the editor's own
 * tree. A slot needs a node view, as Dispatch's decision block's does (`AskBlockView`): ProseMirror
 * reads a DOM change inside a spec-rendered node as a suspect edit and redraws the node from its
 * state, which would wipe the portal, so `ignoreMutation` excludes the slot and `stopEvent` keeps
 * the composer's keystrokes out of the editor's keymaps.
 *
 * Every other block of the type draws its spec and nothing else, which is what the default view
 * does: one node view per type is installed, and only the anchored block takes a slot.
 */
export class AnchoredBlockView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  private readonly key = nextHostKey++;
  private readonly slot: HTMLElement | undefined;
  private node: ProseMirrorNode;

  constructor(
    node: ProseMirrorNode,
    document: Document,
    blockId: string,
    private readonly registry: Map<number, AnchoredBlockHost>,
    private readonly publish: () => void
  ) {
    this.node = node;
    const drawn = renderBlockSpec(node, document);
    this.contentDOM = drawn.contentDOM;
    if (node.attrs[BLOCK_ID_ATTR] !== blockId) {
      this.dom = drawn.dom;
      return;
    }
    const slot = document.createElement("div");
    // `not-prose` keeps the editor's Typography off everything React renders into the slot, as
    // the decision shell's own slots do.
    slot.className = "not-prose";
    slot.contentEditable = "false";
    slot.dataset.dispatchThreadSlot = blockId;
    const frame = document.createElement("div");
    frame.dataset.dispatchThreadAnchor = blockId;
    frame.append(drawn.dom, slot);
    this.dom = frame;
    this.slot = slot;
    this.registry.set(this.key, { blockId, key: this.key, slot });
    this.publish();
  }

  update(node: ProseMirrorNode): boolean {
    // The slot stays mounted, and the portal in it with it, while the block's own text changes;
    // a changed id, type or attribute is another block, which ProseMirror redraws.
    if (!node.sameMarkup(this.node)) {
      return false;
    }
    this.node = node;
    return true;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (this.slot?.contains(mutation.target) === true) {
      return true;
    }
    // ProseMirror's own rule for everything else (`NodeViewDesc.ignoreMutation`).
    return this.contentDOM === undefined && mutation.type !== "selection";
  }

  stopEvent(event: Event): boolean {
    return (
      this.slot !== undefined && event.target instanceof Node && this.slot.contains(event.target)
    );
  }

  destroy(): void {
    if (this.slot === undefined) {
      return;
    }
    this.registry.delete(this.key);
    this.publish();
  }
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
 *  the document's owner), or undefined while it reads none. */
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
      for (const reading of next) {
        if (!before.has(reading)) {
          return false;
        }
      }
      return true;
    },
  });
}
