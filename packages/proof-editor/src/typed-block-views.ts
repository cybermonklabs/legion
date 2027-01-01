import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView, NodeView, ViewMutationRecord } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import { blockIdOf } from "./editor/schema/block-ids";

let nextHostKey = 0;

export interface AnchoredBlockHost {
  readonly blockId: string;
  readonly slot: HTMLElement;
}

export interface AnchoredBlock {
  readonly blockId: string;
  readonly onHostChange: (host: AnchoredBlockHost | undefined) => void;
}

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

export abstract class SlottedBlockView implements NodeView {
  abstract readonly dom: HTMLElement;
  abstract readonly contentDOM: HTMLElement | undefined;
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
    if (
      mutation.type === "attributes" &&
      mutation.target !== this.dom &&
      this.dom.contains(mutation.target) &&
      !this.contentDOM?.contains(mutation.target) &&
      !mutation.target.contains(this.contentDOM ?? null)
    ) {
      return true;
    }
    return this.contentDOM === undefined && mutation.type !== "selection";
  }

  stopEvent(event: Event): boolean {
    const { target } = event;
    return target instanceof Node && this.slots.some((slot) => slot.contains(target));
  }
}

export function portalSlot(document: Document, dataKey: string, value: string): HTMLElement {
  const slot = document.createElement("div");
  slot.className = "not-prose";
  slot.contentEditable = "false";
  slot.dataset[dataKey] = value;
  slot.dataset.portalSlot = "";
  return slot;
}

class SpecBlockView extends SlottedBlockView {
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

export class AnchoredBlockView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  private readonly key = nextHostKey++;
  private readonly slot: HTMLElement | undefined;

  constructor(
    node: ProseMirrorNode,
    document: Document,
    private readonly blockId: string,
    private readonly registry: Map<number, AnchoredBlockHost>,
    private readonly publish: () => void,
    private readonly block: NodeView = new SpecBlockView(node, document)
  ) {
    this.contentDOM = block.contentDOM ?? undefined;
    if (blockIdOf(node) !== blockId) {
      this.dom = block.dom as HTMLElement;
      return;
    }
    const slot = portalSlot(document, "dispatchThreadSlot", blockId);
    slot.dataset.quoteSkip = "";
    const frame = document.createElement("div");
    frame.dataset.dispatchThreadAnchor = blockId;
    frame.append(block.dom, slot);
    this.dom = frame;
    this.slot = slot;
    this.registry.set(this.key, { blockId, slot });
    this.publish();
  }

  update(...drawing: Parameters<NonNullable<NodeView["update"]>>): boolean {
    const anchored = blockIdOf(drawing[0]) === this.blockId;
    return anchored === (this.slot !== undefined) && this.block.update?.(...drawing) === true;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    return (
      this.slot?.contains(mutation.target) === true ||
      this.block.ignoreMutation?.(mutation) === true
    );
  }

  stopEvent(event: Event): boolean {
    const { target } = event;
    return (
      (target instanceof Node && this.slot?.contains(target) === true) ||
      this.block.stopEvent?.(event) === true
    );
  }

  destroy(): void {
    this.block.destroy?.();
    if (this.slot === undefined) {
      return;
    }
    this.registry.delete(this.key);
    this.publish();
  }
}

export function editingAskBlockPos(state: EditorState): number | undefined {
  const $from = state.selection.$from;
  for (let depth = $from.depth; depth > 0; depth -= 1) {
    if ($from.node(depth).type.name === "ask") {
      return $from.before(depth);
    }
  }
  return undefined;
}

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

export type AskStateOf = (blockId: string) => string | undefined;

export function readingsInOpenAsks(doc: ProseMirrorNode, askStateOf: AskStateOf): Set<string> {
  const found = new Set<string>();
  doc.descendants((node) => {
    if (node.type.name !== "ask") {
      return true;
    }
    const ask = blockIdOf(node);
    if (ask !== null && askStateOf(ask) === "open") {
      node.forEach((child) => {
        if (child.type.name === "reading") {
          found.add(`${ask}/${blockIdOf(child)}`);
        }
      });
    }
    return false;
  });
  return found;
}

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
