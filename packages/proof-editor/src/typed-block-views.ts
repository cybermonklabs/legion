/**
 * The node views and plugins a host installs over the document's typed blocks that need nothing of
 * the host's own: the node view a block with slots for React takes (`SlottedBlockView`) and each
 * of its slots (`portalSlot`), the view of a plain block drawn by its own schema spec
 * (`SchemaBlockView`), the slot under the block a thread is anchored to (`AnchoredNodeView`), the
 * mark on the decision block the caret is inside (`askBlockEditingPlugin`), and the refusal of a
 * reading in an ask the server reads open (`readingsInOpenAsksPlugin`). Dispatch installs them
 * with its own decision-block, requirement and typed-block views (`features/doc/ask-block.ts`).
 */

import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type {
  Decoration,
  EditorView,
  NodeView,
  ViewMutationRecord,
} from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { framedTableName, tableBoxOf } from "./scroller-names";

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
 * A node view with host-owned chrome and optional slots a React portal fills and ProseMirror never
 * reads back: `SchemaBlockView`, and Dispatch's typed-block and requirement views. A slot needs a
 * node view, as Dispatch's decision block's does (`AskBlockView`): ProseMirror reads a DOM change inside
 * a spec-rendered node as a suspect edit and redraws the node from its state, which would wipe a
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

/**
 * The node view of a plain block - a paragraph, a heading, a quote - which has none of its own:
 * it draws the block by its own schema spec, as the default view does, and holds no slot, so
 * `SlottedBlockView`'s rules alone decide which DOM change is an edit. It is the inner view
 * `AnchoredNodeView` wraps for the plain block a thread is anchored to; every other block of the
 * type draws through it unwrapped, since one node view per type is installed.
 */
export class SchemaBlockView extends SlottedBlockView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  protected readonly slots: readonly HTMLElement[] = [];

  constructor(node: ProseMirrorNode, document: Document) {
    super(node);
    const drawn = renderBlockSpec(node, document);
    this.dom = drawn.dom;
    this.contentDOM = drawn.contentDOM;
  }
}

/**
 * Gives the block a thread is anchored to a slot a React portal fills, beside the block's own
 * node view, `inner`: a plugin's view (the editor's math views, its code-block view) or, for a
 * plain block, `SchemaBlockView`. So the thread is drawn inside the document column directly below
 * its block without a line of DOM being injected into the editor's own tree, and the composer's
 * keystrokes stay out of the editor's keymaps. Only the slot belongs to the host; the inner view
 * still owns its DOM, its editing rules and its lifecycle. The slot is published to the registry
 * as the view is made and withdrawn once it is destroyed.
 *
 * Its root is the frame around the inner view's drawing and the slot, so a node decoration's
 * attributes land on the frame. The one this view draws further in is the name the scroller-names
 * plugin hands it, through `decorations`, for a table it frames (`framedTableName`): that name
 * belongs on the table, the box that scrolls, and never on the frame or the slot.
 */
export class AnchoredNodeView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  readonly selectNode: NodeView["selectNode"];
  readonly deselectNode: NodeView["deselectNode"];
  readonly setSelection: NodeView["setSelection"];
  private readonly slot: HTMLElement;
  private readonly key = nextHostKey++;
  /** Whether this view has drawn a table's name (`drawTableName`) that it has not removed. */
  private tableNamed = false;

  constructor(
    private node: ProseMirrorNode,
    private readonly inner: NodeView,
    document: Document,
    private readonly blockId: string,
    private readonly registry: Map<number, AnchoredBlockHost>,
    private readonly publish: () => void,
    decorations: readonly Decoration[]
  ) {
    // A view may give `null` for no content hole, which ProseMirror reads as none: it is
    // `undefined` here, the absence the default rules below test for.
    this.contentDOM = inner.contentDOM ?? undefined;
    // Leaving absent selection hooks undefined keeps ProseMirror's default behavior.
    this.selectNode = inner.selectNode?.bind(inner);
    this.deselectNode = inner.deselectNode?.bind(inner);
    this.setSelection = inner.setSelection?.bind(inner);
    this.slot = portalSlot(document, "dispatchThreadSlot", blockId);
    this.dom = document.createElement("div");
    this.dom.dataset.dispatchThreadAnchor = blockId;
    this.dom.append(inner.dom, this.slot);
    this.drawTableName(decorations);
    this.registry.set(this.key, { blockId, key: this.key, slot: this.slot });
    this.publish();
  }

  update(...args: Parameters<NonNullable<NodeView["update"]>>): boolean {
    const [node, decorations] = args;
    if (node.type !== this.node.type || node.attrs[BLOCK_ID_ATTR] !== this.blockId) {
      return false;
    }
    if (this.inner.update !== undefined) {
      if (!this.inner.update(...args)) return false;
    } else if (!node.sameMarkup(this.node) || (this.contentDOM === undefined && !node.isLeaf)) {
      // Match ProseMirror's update rule for a custom view without its own update hook.
      return false;
    }
    this.node = node;
    this.drawTableName(decorations);
    return true;
  }

  stopEvent(event: Event): boolean {
    if (event.target instanceof Node && this.slot.contains(event.target)) return true;
    return this.inner.stopEvent?.(event) ?? false;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (this.slot.contains(mutation.target)) return true;
    return (
      this.inner.ignoreMutation?.(mutation) ??
      (this.contentDOM === undefined && mutation.type !== "selection")
    );
  }

  destroy(): void {
    this.inner.destroy?.();
    this.registry.delete(this.key);
    this.publish();
  }

  /**
   * Draws the name `decorations` hand this view for the table it frames on that table, the
   * element around its content hole (`tableBoxOf`), and removes the name it drew once they hand
   * none. It writes `aria-label` alone, so the table keeps its native role and takes no Tab stop,
   * and only while ProseMirror draws this view (as it is made, and in `update`), when ProseMirror
   * observes no change of the DOM, so the write reads as no edit and redraws nothing.
   */
  private drawTableName(decorations: readonly Decoration[]): void {
    const name = framedTableName(decorations);
    if (name === undefined && !this.tableNamed) return;
    const table = tableBoxOf(this.contentDOM);
    if (table === null) return;
    if (name === undefined) table.removeAttribute("aria-label");
    else if (table.getAttribute("aria-label") !== name) table.setAttribute("aria-label", name);
    this.tableNamed = name !== undefined;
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
 *  the document's owner and its live text), or undefined while it reads none. */
export type AskStateOf = (blockId: string) => string | undefined;

/** Each reading of `doc` that stands in an ask block whose ask `askStateOf` reads open, by the
 *  ask block's id and the reading's. */
export function readingsInOpenAsks(doc: ProseMirrorNode, askStateOf: AskStateOf): Set<string> {
  const found = new Set<string>();
  doc.descendants((node) => {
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
export function readingsInOpenAsksPlugin(askStateOf: AskStateOf): Plugin {
  return new Plugin({
    key: new PluginKey("dispatch-readings-in-open-asks"),
    filterTransaction: (transaction, state) => {
      if (!transaction.docChanged || transaction.getMeta(ySyncPluginKey) !== undefined) {
        return true;
      }
      const before = readingsInOpenAsks(state.doc, askStateOf);
      for (const reading of readingsInOpenAsks(transaction.doc, askStateOf)) {
        if (!before.has(reading)) {
          return false;
        }
      }
      return true;
    },
  });
}
