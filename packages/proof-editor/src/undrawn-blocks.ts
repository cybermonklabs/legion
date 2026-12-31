import type { EditorView } from "@milkdown/kit/prose/view";
import { blockIdOfAttrs } from "./editor/schema/block-ids";

export interface UndrawnNode {
  attrs?: Record<string, unknown>;
  content?: UndrawnNode[];
  marks?: { attrs?: Record<string, unknown>; type: string }[];
  text?: string;
  type: string;
}

interface Undrawn {
  readonly read: () => UndrawnNode;
  ids: ReadonlySet<string> | null;
}

const published = new WeakMap<EditorView, Undrawn>();

const NO_IDS: ReadonlySet<string> = new Set();

export function publishUndrawnBlocks(view: EditorView, read: (() => UndrawnNode) | null): void {
  if (read === null) published.delete(view);
  else published.set(view, { read, ids: null });
}

export function undrawnBlocksChanged(view: EditorView): void {
  const undrawn = published.get(view);
  if (undrawn !== undefined) undrawn.ids = null;
}

export function undrawnOf(view: EditorView): (() => UndrawnNode) | undefined {
  return published.get(view)?.read;
}

export function undrawnBlockIds(view: EditorView): ReadonlySet<string> {
  const undrawn = published.get(view);
  if (undrawn === undefined) return NO_IDS;
  if (undrawn.ids === null) {
    const ids = new Set<string>();
    const { nodes } = view.state.schema;
    const walk = (node: UndrawnNode): void => {
      const type = nodes[node.type];
      const id = type === undefined ? null : blockIdOfAttrs(type, node.attrs);
      if (id !== null) ids.add(id);
      for (const child of node.content ?? []) walk(child);
    };
    walk(undrawn.read());
    undrawn.ids = ids;
  }
  return undrawn.ids;
}
