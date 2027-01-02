import { prosePluginsCtx } from "@milkdown/core";
import type { Ctx } from "@milkdown/ctx";
import { closeHistory, isHistoryTransaction, redo, undo } from "@milkdown/kit/prose/history";
import { Fragment, type Node, type ResolvedPos } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  Selection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorProps, EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import type { CollabService } from "@milkdown/plugin-collab";
import {
  defaultDeleteFilter,
  defaultProtectedNodes,
  getRelativeSelection,
  ySyncPluginKey,
  yUndoPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";
import { blockIdOf } from "./editor/schema/block-ids";
import { captureFolds, restoreFolds } from "./outliner-folds";
import {
  moveOutlineRange,
  type OutlineMove,
  type OutlineNode,
  outlineMoveKey,
  stepAfterOutlineMove,
} from "./outliner-structure";
import { readThePage } from "./progressive-build";
import { relocateRows, selectedRows, setRowSelection } from "./row-selection";
import { hasFrozenTables } from "./table-frame-protection";
import { type UndoAction, undoKeyOf } from "./textarea-history";
import { transferOf, withTransfer } from "./transfers";

const liveUndoManagers = new WeakMap<EditorView, EditorUndoManager>();

type UndoItem = Y.UndoManager["undoStack"][number];

interface MovePlace {
  parent: string | null;
  before: string | null;
  after: string | null;
  index: number;
  wrapper?: Node;
}

interface MoveBack {
  blocks: readonly string[];
  place: MovePlace;
}

const moveHistory = Symbol("outline-move-history");

function blockIdsFrom($pos: ResolvedPos, count: number): string[] {
  const blocks: string[] = [];
  for (let index = $pos.index(); index < $pos.index() + count; index++) {
    const id = blockIdOf($pos.parent.child(index));
    if (!id) throw new Error("An outliner move requires stable block IDs");
    blocks.push(id);
  }
  return blocks;
}

function placeBefore(doc: Node, move: OutlineMove): { count: number; place: MovePlace } {
  let $from = doc.resolve(move.from);
  let $to = doc.resolve(move.to);
  const count = $to.index() - $from.index();
  let wrapper: Node | undefined;
  if (move.emptiedList) {
    wrapper = move.emptiedList.copy(Fragment.empty);
    const from = $from.before();
    const to = $from.after();
    $from = doc.resolve(from);
    $to = doc.resolve(to);
  }
  return {
    count,
    place: {
      parent: $from.depth === 0 ? null : blockIdOf($from.parent),
      before: $from.nodeBefore ? blockIdOf($from.nodeBefore) : null,
      after: $to.nodeAfter ? blockIdOf($to.nodeAfter) : null,
      index: $from.index(),
      wrapper,
    },
  };
}

function movePart(
  state: EditorState,
  tr: Transaction,
  index: number,
  localHistory: boolean,
  first: Transaction | undefined
): Transaction {
  const part = state.tr.step(tr.steps[index]).setMeta("addToHistory", localHistory);
  const transfer = transferOf(tr);
  if (transfer !== undefined) withTransfer(part, transfer);
  if (first) part.setMeta("appendedTransaction", first);
  else closeHistory(part);
  if (index === tr.steps.length - 1) {
    part.setSelection(Selection.fromJSON(part.doc, tr.selection.toJSON()));
    // This is ProseMirror's moved-selection scroll, not the page's saved reading place.
    if (tr.scrolledIntoView) part.scrollIntoView();
  }
  return part;
}

function dispatchMove(
  view: EditorView,
  tr: Transaction,
  localHistory: boolean
): MoveBack[] | undefined {
  let probe = view.state;
  let probeFirst: Transaction | undefined;
  for (let index = 0; index < tr.steps.length; index++) {
    const part = movePart(probe, tr, index, localHistory, probeFirst);
    const applied = probe.applyTransaction(part);
    if (applied.transactions.length === 0) return undefined;
    probe = applied.state;
    probeFirst ??= part;
  }
  const moves = tr.getMeta(outlineMoveKey) as readonly OutlineMove[];
  const before = moves.map((move) => placeBefore(tr.docs[move.step], move));
  const folds = captureFolds(view.state);
  closeSharedUndoStep(view);
  const selected = selectedRows(view.state);
  if (
    selected.length &&
    !view.hasFocus() &&
    view.dom.contains(view.dom.ownerDocument.activeElement)
  )
    view.focus();
  const apply = () => {
    let first: Transaction | undefined;
    for (let index = 0; index < tr.steps.length; index++) {
      const part = movePart(view.state, tr, index, localHistory, first);
      if (index === tr.steps.length - 1 && selected.length)
        setRowSelection(part, relocateRows(part.doc, selected));
      view.dispatch(part);
      first ??= part;
    }
  };
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  if (binding && !localHistory) binding.doc.transact(apply, ySyncPluginKey);
  else apply();
  restoreFolds(view, folds);
  const { doc } = view.state;
  return moves
    .map((move, index) => {
      const at = doc.resolve(tr.mapping.slice(stepAfterOutlineMove(move)).map(move.at));
      return { blocks: blockIdsFrom(at, before[index].count), place: before[index].place };
    })
    .reverse();
}

function replayMove(tr: Transaction, back: MoveBack): boolean {
  const { doc } = tr;
  const needed = new Set(back.blocks);
  for (const id of [back.place.parent, back.place.before, back.place.after]) if (id) needed.add(id);
  const found = new Map<string, OutlineNode>();
  doc.descendants((node, pos) => {
    const id = blockIdOf(node);
    if (id && needed.has(id)) found.set(id, { node, pos });
    return found.size < needed.size;
  });
  const blocks: OutlineNode[] = [];
  for (const id of back.blocks) {
    const block = found.get(id);
    if (block) blocks.push(block);
  }
  if (blocks.length === 0) return false;
  blocks.sort((a, b) => a.pos - b.pos);
  for (let index = 1; index < blocks.length; index++) {
    const previous = blocks[index - 1];
    if (blocks[index].pos !== previous.pos + previous.node.nodeSize) return false;
  }
  const first = blocks[0];
  const last = blocks[blocks.length - 1];
  const parent = back.place.parent === null ? { node: doc, pos: -1 } : found.get(back.place.parent);
  if (!parent) return false;
  const after = back.place.after && found.get(back.place.after);
  const before = back.place.before && found.get(back.place.before);
  let destination: number;
  if (after && doc.resolve(after.pos).parent === parent.node) destination = after.pos;
  else if (before && doc.resolve(before.pos).parent === parent.node)
    destination = before.pos + before.node.nodeSize;
  else
    destination = doc
      .resolve(parent.pos + 1)
      .posAtIndex(Math.min(back.place.index, parent.node.childCount));
  return moveOutlineRange(tr, first.pos, last.pos + last.node.nodeSize, destination, {
    wrapper: back.place.wrapper,
    expandSections: false,
  });
}

function moveItem(moves: readonly MoveBack[]): UndoItem {
  return {
    deletions: Y.createDeleteSet(),
    insertions: Y.createDeleteSet(),
    meta: new Map([[moveHistory, moves]]),
  };
}

type SavedCaret = ReturnType<typeof getRelativeSelection>;

interface ListKeyCarets {
  before: SavedCaret;
  after: SavedCaret;
}

const listKeyCarets = Symbol("listKeyCarets");

function sharedManagerOf(view: EditorView): Y.UndoManager | undefined {
  return yUndoPluginKey.getState(view.state)?.undoManager ?? liveUndoManagers.get(view);
}

export function clearSharedUndo(view: EditorView): void {
  sharedManagerOf(view)?.clear();
}

function runSharedUndo(view: EditorView, action: UndoAction): boolean {
  if (hasFrozenTables(view)) return true;
  const manager = sharedManagerOf(view);
  if (!manager) return false;
  runWithSavedCaret(view, manager, action);
  return true;
}

function runWithSavedCaret(view: EditorView, manager: Y.UndoManager, action: UndoAction): void {
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  if (!binding) {
    if (action === "undo") manager.undo();
    else manager.redo();
    return;
  }
  const handOver = (transaction: Y.Transaction) => {
    if (transaction.origin !== manager) return;
    const step = manager.currStackItem;
    if (action === "redo" && !step?.meta.has(listKeyCarets)) return;
    const saved = step?.meta.get(binding);
    if (saved?.type === "text" || saved?.type === "all") binding.beforeTransactionSelection = saved;
  };
  const carryCarets = ({ stackItem }: { stackItem: UndoItem }) => {
    const carets: ListKeyCarets | undefined = manager.currStackItem?.meta.get(listKeyCarets);
    if (carets === undefined) return;
    stackItem.meta.set(listKeyCarets, carets);
    stackItem.meta.set(binding, action === "undo" ? carets.after : carets.before);
  };
  manager.doc.on("beforeObserverCalls", handOver);
  manager.on("stack-item-added", carryCarets);
  try {
    if (action === "undo") manager.undo();
    else manager.redo();
  } finally {
    manager.doc.off("beforeObserverCalls", handOver);
    manager.off("stack-item-added", carryCarets);
  }
}

function runLocalUndo(view: EditorView, action: UndoAction): boolean {
  (action === "undo" ? undo : redo)(view.state, view.dispatch);
  return true;
}

export function undoEditor(view: EditorView): void {
  readThePage(view);
  if (!runSharedUndo(view, "undo")) runLocalUndo(view, "undo");
}

function undoKeyAction(view: EditorView, event: KeyboardEvent): UndoAction | null {
  if (view.isDestroyed || !view.editable || view.composing) return null;
  return undoKeyOf(event);
}

function withUndoKeyDown(
  props: EditorProps,
  run: (view: EditorView, action: UndoAction) => boolean
): EditorProps {
  const handlers = props.handleDOMEvents;
  return {
    ...props,
    handleDOMEvents: {
      ...handlers,
      keydown(view, event) {
        const action = undoKeyAction(view, event);
        if (action !== null) {
          readThePage(view);
          if (run(view, action)) {
            event.preventDefault();
            return true;
          }
        }
        return handlers?.keydown?.(view, event) ?? false;
      },
    },
  };
}

function sharedUndoBeforeInput(view: EditorView, event: InputEvent): boolean {
  if (view.isDestroyed || !view.editable) return false;
  const action =
    event.inputType === "historyUndo" ? "undo" : event.inputType === "historyRedo" ? "redo" : null;
  if (action === null) return false;
  readThePage(view);
  if (!runSharedUndo(view, action)) return false;
  event.preventDefault();
  return true;
}

export function withSharedUndoKeys(props: EditorProps): EditorProps {
  const keyed = withUndoKeyDown(props, runSharedUndo);
  return {
    ...keyed,
    handleDOMEvents: {
      ...keyed.handleDOMEvents,
      beforeinput(view, event) {
        if (sharedUndoBeforeInput(view, event)) return true;
        return props.handleDOMEvents?.beforeinput?.(view, event) ?? false;
      },
    },
  };
}

export function withLocalUndoKeys(props: EditorProps): EditorProps {
  return withUndoKeyDown(props, runLocalUndo);
}

const { destroy: destroyUndoListeners } = Object.getPrototypeOf(Y.UndoManager.prototype) as {
  destroy(this: Y.UndoManager): void;
};

export class EditorUndoManager extends Y.UndoManager {
  constructor(
    private readonly view: EditorView,
    fragment: Y.XmlFragment
  ) {
    super(fragment, {
      trackedOrigins: new Set([ySyncPluginKey]),
      deleteFilter: (item) => defaultDeleteFilter(item, defaultProtectedNodes),
      captureTransaction: (tr) =>
        tr.meta.get("addToHistory") !== false &&
        (tr.origin !== ySyncPluginKey || tr.meta.has("addToHistory")),
    });
    liveUndoManagers.set(view, this);
  }

  closeStep(): void {
    super.stopCapturing();
  }

  override stopCapturing(): void {
    if (this.undoing || this.redoing) super.stopCapturing();
  }

  recordMove(moves: readonly MoveBack[]): void {
    this.clear(false, true);
    const stackItem = moveItem(moves);
    this.undoStack.push(stackItem);
    this.emit("stack-item-added", [
      { stackItem, type: "undo", origin: ySyncPluginKey, changedParentTypes: new Map() },
      this,
    ]);
  }

  private pop(action: "undo" | "redo"): UndoItem | null {
    const stack = action === "undo" ? this.undoStack : this.redoStack;
    const opposite = action === "undo" ? this.redoStack : this.undoStack;
    while (stack.length > 0) {
      const item = stack[stack.length - 1];
      const moves = item.meta.get(moveHistory) as readonly MoveBack[] | undefined;
      if (!moves) {
        stack.pop();
        const one = [item];
        let result: UndoItem | null;
        if (action === "undo") {
          this.undoStack = one;
          try {
            result = super.undo();
          } finally {
            this.undoStack = stack;
          }
        } else {
          this.redoStack = one;
          try {
            result = super.redo();
          } finally {
            this.redoStack = stack;
          }
        }
        if (result) {
          publishStacks(this.view);
          return result;
        }
        continue;
      }
      const tr = this.view.state.tr;
      if (!moves.every((move) => replayMove(tr, move))) {
        stack.pop();
        continue;
      }
      this.undoing = action === "undo";
      this.redoing = action === "redo";
      try {
        const inverse = dispatchMove(this.view, tr, false);
        if (!inverse) break;
        stack.pop();
        const stackItem = moveItem(inverse);
        opposite.push(stackItem);
        this.emit("stack-item-added", [
          {
            stackItem,
            type: action === "undo" ? "redo" : "undo",
            origin: this,
            changedParentTypes: new Map(),
          },
          this,
        ]);
        const binding = ySyncPluginKey.getState(this.view.state)?.binding;
        if (binding) item.meta.delete(binding);
        this.emit("stack-item-popped", [
          { stackItem: item, type: action, origin: this, changedParentTypes: new Map() },
          this,
        ]);
        publishStacks(this.view);
        return item;
      } finally {
        this.undoing = false;
        this.redoing = false;
      }
    }
    publishStacks(this.view);
    return null;
  }

  override undo(): UndoItem | null {
    return this.pop("undo");
  }

  override redo(): UndoItem | null {
    return this.pop("redo");
  }

  override destroy(): void {
    destroyUndoListeners.call(this);
  }

  release(): void {
    liveUndoManagers.delete(this.view);
    super.destroy();
  }
}

export function startSharedUndo(view: EditorView, fragment: Y.XmlFragment): EditorUndoManager {
  return liveUndoManagers.get(view) ?? new EditorUndoManager(view, fragment);
}

export function connectWithSharedUndo(
  view: EditorView,
  ctx: Ctx,
  collabService: CollabService,
  fragment: Y.XmlFragment
): void {
  const beforeConnect = ctx.get(prosePluginsCtx);
  collabService.mergeOptions({ yUndoOpts: { undoManager: startSharedUndo(view, fragment) } });
  collabService.connect();
  const collabPlugins = view.state.plugins.filter((plugin) => !beforeConnect.includes(plugin));
  const plugins = [...collabPlugins, ...beforeConnect];
  ctx.set(prosePluginsCtx, plugins);
  view.updateState(view.state.reconfigure({ plugins }));
}

export function connectWithLocalUndo(collabService: CollabService, fragment: Y.XmlFragment): void {
  const undoManager = new Y.UndoManager(fragment, { captureTransaction: () => false });
  collabService.mergeOptions({ yUndoOpts: { undoManager } });
  collabService.connect();
}

export function releaseSharedUndo(view: EditorView): void {
  liveUndoManagers.get(view)?.release();
}

function closeSharedUndoStep(view: EditorView): void {
  const manager = sharedManagerOf(view);
  if (manager instanceof EditorUndoManager) manager.closeStep();
  else manager?.stopCapturing();
}

export function separateUndoStep(view: EditorView): void {
  if (view.isDestroyed) return;
  view.dispatch(closeHistory(view.state.tr));
  closeSharedUndoStep(view);
}

function publishStacks(view: EditorView): void {
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  const run = () => separateUndoStep(view);
  if (binding) binding.mux(run, run);
  else run();
}

export function dispatchAsOwnUndoStep(view: EditorView, tr: Transaction): void {
  if (view.isDestroyed || !view.editable) return;
  if (tr.getMeta(outlineMoveKey)) {
    const manager = liveUndoManagers.get(view);
    const inverse = dispatchMove(view, tr, !manager);
    if (!inverse) return;
    manager?.recordMove(inverse);
  } else {
    closeSharedUndoStep(view);
    view.dispatch(closeHistory(tr));
  }
  separateUndoStep(view);
}

export function dispatchListKey(view: EditorView, tr: Transaction): void {
  const manager = sharedManagerOf(view);
  if (!(manager instanceof EditorUndoManager)) {
    view.dispatch(tr);
    return;
  }
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  manager.closeStep();
  const before: SavedCaret | null = binding ? getRelativeSelection(binding, view.state) : null;
  const previous = manager.undoStack.at(-1);
  view.dispatch(tr);
  const step = manager.undoStack.at(-1);
  if (before !== null && step !== undefined && step !== previous) {
    const carets: ListKeyCarets = { before, after: getRelativeSelection(binding, view.state) };
    step.meta.set(listKeyCarets, carets);
    step.meta.set(binding, before);
  }
  manager.closeStep();
}

const batchMarker = new PluginKey("sharedUndoBatch");

export const sharedUndoBatchPlugin = $prose(
  () =>
    new Plugin({
      key: batchMarker,
      appendTransaction(transactions, _oldState, state) {
        const last = transactions.at(-1);
        if (!last || last.getMeta(batchMarker)) return;
        const root: Transaction = last.getMeta("appendedTransaction") ?? last;
        if (root.getMeta(ySyncPluginKey) !== undefined) return;
        const edit =
          root.docChanged && root.getMeta("addToHistory") !== false && !isHistoryTransaction(root);
        if (last.getMeta("addToHistory") === false) {
          return edit ? state.tr.setMeta(batchMarker, true) : undefined;
        }
        if (edit || last.docChanged) return;
        return state.tr.setMeta(batchMarker, true).setMeta("addToHistory", false);
      },
    })
);
