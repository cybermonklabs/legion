import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import {
  Decoration,
  DecorationSet,
  type EditorView,
  type NodeView,
  type NodeViewConstructor,
  type ViewMutationRecord,
} from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

let nextHostKey = 0;

export interface AnchoredBlockHost {
  readonly blockId: string;
  readonly key: number;
  readonly slot: HTMLElement;
}

export interface AnchoredBlock {
  readonly blockId: string | undefined;
  readonly onHostChange: (host: AnchoredBlockHost | undefined) => void;
  readonly onReady?: (setBlockId: (blockId: string | undefined) => void) => void;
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
  return slot;
}

interface AnchoredBlockTarget {
  blockId: string | undefined;
  readonly slot: HTMLElement;
  readonly registry: Map<number, { blockId: string; frame: HTMLElement }>;
  publish(): void;
}

export function createAnchoredBlockViews(
  view: EditorView,
  anchoredBlock: AnchoredBlock
): {
  nodeView: NodeViewConstructor;
  plugin: Plugin;
  wrap: (inner: NodeViewConstructor) => NodeViewConstructor;
} {
  const key = nextHostKey++;
  const slot = portalSlot(view.dom.ownerDocument, "dispatchThreadSlot", "");
  let host: AnchoredBlockHost | undefined;
  const target: AnchoredBlockTarget = {
    blockId: anchoredBlock.blockId,
    slot,
    registry: new Map(),
    publish() {
      let next: { blockId: string; frame: HTMLElement } | undefined;
      for (const candidate of target.registry.values()) {
        if (candidate.blockId === target.blockId) {
          next = candidate;
        }
      }
      if (next === undefined) {
        slot.remove();
        if (host !== undefined) {
          host = undefined;
          anchoredBlock.onHostChange(undefined);
        }
        return;
      }
      if (next.frame.lastChild !== slot) {
        next.frame.append(slot);
      }
      slot.dataset.dispatchThreadSlot = next.blockId;
      if (host?.blockId !== next.blockId) {
        host = { blockId: next.blockId, key, slot };
        anchoredBlock.onHostChange(host);
      }
    },
  };
  let drawnDocument: ProseMirrorNode | undefined;
  let drawnBlock: string | undefined;
  let decorations = DecorationSet.empty;
  const plugin = new Plugin({
    props: {
      decorations(state) {
        if (state.doc === drawnDocument && target.blockId === drawnBlock) {
          return decorations;
        }
        drawnDocument = state.doc;
        drawnBlock = target.blockId;
        const nodes: Decoration[] = [];
        if (target.blockId !== undefined) {
          state.doc.descendants((node, pos) => {
            if (node.isBlock && node.attrs[BLOCK_ID_ATTR] === target.blockId) {
              nodes.push(Decoration.node(pos, pos + node.nodeSize, {}));
            }
          });
        }
        decorations = DecorationSet.create(state.doc, nodes);
        return decorations;
      },
    },
  });
  anchoredBlock.onReady?.((blockId) => {
    if (view.isDestroyed || target.blockId === blockId) {
      return;
    }
    target.blockId = blockId;
    view.setProps({});
    target.publish();
  });
  return {
    nodeView: (node) => new AnchoredBlockView(node, view.dom.ownerDocument, target),
    plugin,
    wrap:
      (inner) =>
      (node, ...rest) =>
        new FramedPluginView(inner(node, ...rest), node, view.dom.ownerDocument, target),
  };
}

class AnchoredBlockView extends SlottedBlockView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  protected readonly slots: readonly HTMLElement[];
  private readonly key = nextHostKey++;

  constructor(
    node: ProseMirrorNode,
    document: Document,
    private readonly target: AnchoredBlockTarget
  ) {
    super(node);
    const drawn = renderBlockSpec(node, document);
    this.contentDOM = drawn.contentDOM;
    const blockId = node.attrs[BLOCK_ID_ATTR];
    if (blockId !== target.blockId || typeof blockId !== "string") {
      this.dom = drawn.dom;
      this.slots = [];
      return;
    }
    const frame = document.createElement("div");
    frame.dataset.dispatchThreadAnchor = blockId;
    frame.append(drawn.dom);
    this.dom = frame;
    this.slots = [target.slot];
    target.registry.set(this.key, { blockId, frame });
    target.publish();
  }

  override update(node: ProseMirrorNode): boolean {
    if (this.slots.length > 0 !== (node.attrs[BLOCK_ID_ATTR] === this.target.blockId)) {
      return false;
    }
    return super.update(node);
  }

  destroy(): void {
    if (this.slots.length === 0) {
      return;
    }
    this.target.registry.delete(this.key);
    this.target.publish();
  }
}

class FramedPluginView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | null | undefined;
  readonly selectNode?: () => void;
  readonly deselectNode?: () => void;
  readonly setSelection?: NodeView["setSelection"];
  private readonly frame: HTMLElement | undefined;
  private readonly key = nextHostKey++;

  constructor(
    private readonly inner: NodeView,
    node: ProseMirrorNode,
    document: Document,
    private readonly target: AnchoredBlockTarget
  ) {
    this.contentDOM = inner.contentDOM;
    if (inner.selectNode) this.selectNode = () => inner.selectNode?.();
    if (inner.deselectNode) this.deselectNode = () => inner.deselectNode?.();
    if (inner.setSelection) {
      this.setSelection = (anchor, head, root) => inner.setSelection?.(anchor, head, root);
    }
    const blockId = node.attrs[BLOCK_ID_ATTR];
    if (blockId !== target.blockId || typeof blockId !== "string") {
      this.dom = inner.dom as HTMLElement;
      return;
    }
    const frame = document.createElement("div");
    frame.dataset.dispatchThreadAnchor = blockId;
    frame.append(inner.dom);
    this.frame = frame;
    this.dom = frame;
    target.registry.set(this.key, { blockId, frame });
    target.publish();
  }

  update(
    node: ProseMirrorNode,
    decorations: readonly Decoration[],
    innerDecorations: Parameters<NonNullable<NodeView["update"]>>[2]
  ): boolean {
    if ((this.frame !== undefined) !== (node.attrs[BLOCK_ID_ATTR] === this.target.blockId)) {
      return false;
    }
    return this.inner.update?.(node, decorations, innerDecorations) ?? false;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (
      this.frame !== undefined &&
      (this.target.slot.contains(mutation.target) ||
        (mutation.target === this.frame && mutation.type !== "selection"))
    ) {
      return true;
    }
    return (
      this.inner.ignoreMutation?.(mutation) ??
      (!this.contentDOM && mutation.type !== "selection")
    );
  }

  stopEvent(event: Event): boolean {
    const { target } = event;
    if (this.frame !== undefined && target instanceof Node && this.target.slot.contains(target)) {
      return true;
    }
    return this.inner.stopEvent?.(event) ?? false;
  }

  destroy(): void {
    this.inner.destroy?.();
    if (this.frame === undefined) {
      return;
    }
    this.target.registry.delete(this.key);
    this.target.publish();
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
