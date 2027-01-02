import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import { Mapping } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import { blockIdOf } from "./editor/schema/block-ids";

interface ProtectedTable {
  readonly projected: HTMLTableSectionElement;
  readonly node: ProseMirrorNode;
  getPos(): number | undefined;
}

export interface TableProtectionState {
  readonly base: ProseMirrorNode;
  readonly mapping: Mapping;
  readonly peer: boolean;
}

export type ChangedRanges = readonly (readonly [number, number])[];

export interface TableFramesState {
  readonly changed: ChangedRanges;
  readonly moved: boolean;
  readonly protection: TableProtectionState | null;
}

export const protectionKey = new PluginKey<TableFramesState>("table-frame-protection");

const protections = new WeakMap<EditorView, TableProtection>();
const normalization = new WeakSet<Transaction>();

export function normalizeTableIn(tr: Transaction): Transaction {
  normalization.add(tr);
  return tr;
}

export function fromPeer(tr: Transaction): boolean {
  const sync = tr.getMeta(ySyncPluginKey) as { isChangeOrigin?: boolean } | undefined;
  return sync?.isChangeOrigin === true;
}

function changesTable(tr: Transaction, node: ProseMirrorNode, pos: number): boolean {
  const from = tr.mapping.mapResult(pos, 1);
  const to = tr.mapping.mapResult(pos + node.nodeSize, -1);
  return (
    from.deletedAfter ||
    to.deletedBefore ||
    to.pos - from.pos !== node.nodeSize ||
    tr.doc.nodeAt(from.pos)?.eq(node) !== true
  );
}

function positionOf(doc: ProseMirrorNode, node: ProseMirrorNode): number | undefined {
  const id = blockIdOf(node);
  if (id === null) return undefined;
  let found: number | undefined;
  doc.descendants((child, pos) => {
    if (found !== undefined) return false;
    if (child.type === node.type && blockIdOf(child) === id) found = pos;
    return found === undefined && child.type !== node.type && !child.isTextblock;
  });
  return found;
}

export class TableProtection {
  view: EditorView | undefined;
  readonly frozen = new Set<ProtectedTable>();
  private keyHeld = false;

  holdKey(): void {
    if (this.keyHeld || !this.selectionTouchesTable()) return;
    this.keyHeld = true;
    queueMicrotask(() => {
      this.keyHeld = false;
    });
  }

  bind(view: EditorView): void {
    this.view = view;
    protections.set(view, this);
  }

  through(
    tr: Transaction,
    prior: TableProtectionState | null,
    state: EditorState
  ): TableProtectionState | null {
    const base = this.view?.state.doc;
    if (base === undefined || this.frozen.size === 0) return null;
    if (state.doc === base) return { base, mapping: tr.mapping, peer: fromPeer(tr) };
    if (prior?.base !== base) return null;
    const mapping = new Mapping();
    mapping.appendMapping(prior.mapping);
    mapping.appendMapping(tr.mapping);
    return { ...prior, mapping };
  }

  accepts(tr: Transaction, state: EditorState): boolean {
    if (this.frozen.size === 0) return true;
    if (fromPeer(tr)) return true;
    if (this.keyHeld && tr.docChanged) return false;
    const cells = tr.selectionSet && tr.selection instanceof CellSelection ? tr.selection : null;
    if (!tr.docChanged && cells === null) return true;
    const view = this.view;
    if (view === undefined) return true;
    const through = state === view.state ? null : protectionKey.getState(state)?.protection;
    const sinceView = through?.base === view.state.doc ? through : null;
    if (sinceView?.peer && normalization.has(tr)) return true;
    for (const table of this.frozen) {
      const start = table.getPos();
      if (start === undefined) continue;
      const mapped = sinceView?.mapping.mapResult(start, 1);
      const pos = mapped?.deletedAfter ? positionOf(state.doc, table.node) : (mapped?.pos ?? start);
      if (pos === undefined) continue;
      const node = state.doc.nodeAt(pos);
      if (node?.type !== table.node.type) continue;
      if (tr.docChanged && changesTable(tr, node, pos)) return false;
      if (cells?.$anchorCell.before(-1) === tr.mapping.map(pos)) return false;
    }
    return true;
  }

  selectionTouchesTable(): boolean {
    const view = this.view;
    if (view === undefined) return false;
    const { from, to } = view.state.selection;
    for (const table of this.frozen) {
      const pos = table.getPos();
      if (pos !== undefined && to > pos && from < pos + table.node.nodeSize) return true;
    }
    return this.selectionInProjection();
  }

  selectionInProjection(): boolean {
    if (this.frozen.size === 0) return false;
    const selection = this.view?.dom.ownerDocument.getSelection();
    if (selection == null) return false;
    for (const table of this.frozen) {
      if (
        [selection.anchorNode, selection.focusNode].some((end) => table.projected.contains(end))
      ) {
        return true;
      }
    }
    return false;
  }
}

export function hasFrozenTables(view: EditorView): boolean {
  return (protections.get(view)?.frozen.size ?? 0) > 0;
}

export function frozenTableSelection(view: EditorView): boolean {
  return protections.get(view)?.selectionTouchesTable() ?? false;
}

interface ViewSelectionInternals {
  readonly domObserver: { setCurSelection(): void };
  readonly input: { readonly mouseDown: { delayedSelectionSync: boolean } | null };
}

export function keepPageSelection(view: EditorView): void {
  // The editor's DOM observer would replace a selection drawn over the projected rows.
  const { domObserver, input } = view as unknown as ViewSelectionInternals;
  domObserver.setCurSelection();
  if (input.mouseDown !== null) input.mouseDown.delayedSelectionSync = false;
}
