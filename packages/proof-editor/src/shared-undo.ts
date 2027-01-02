import { prosePluginsCtx } from "@milkdown/core";
import type { Ctx } from "@milkdown/ctx";
import { closeHistory, isHistoryTransaction, redo, undo } from "@milkdown/kit/prose/history";
import { Fragment, Node, type ResolvedPos, type Schema } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  Selection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { ReplaceStep } from "@milkdown/kit/prose/transform";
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
import {
  observeSharedUndoHistory,
  type SavedUndoCaret,
  type SavedUndoItem,
  sharedUndoHistoryOf,
  type UndoHistoryPort,
  type UndoHistorySnapshot,
} from "./durable-undo-history";
import {
  currentHistoryRanges,
  followPreparedUndo,
  type HistoryTranslation,
  historyRanges,
  type PreparedUndo,
  rebaseCaretPosition,
  retainedDeletionSet,
  type TranslateUndoRange,
  translateRanges,
  UndoDeletionArchive,
  undoDeleteSet,
  undoTargetState,
} from "./durable-y-undo";
import { blockIdOf } from "./editor/schema/block-ids";
import { captureOutlineMove, capturingOutlineMove } from "./move-capture";
import { captureFolds, restoreFolds } from "./outliner-folds";
import {
  isOutlineContainer,
  moveOutlineRange,
  type OutlineMove,
  type OutlineNode,
  outlineMoveKey,
  stepAfterOutlineMove,
} from "./outliner-structure";
import { readThePage } from "./progressive-build";
import { hasFrozenTables } from "./table-frame-protection";
import { type UndoAction, undoKeyOf } from "./textarea-history";
import { arrivingIn, setNativeDropHistory, transferOf, withTransfer } from "./transfers";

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

function placeBefore(
  doc: Node,
  move: Pick<OutlineMove, "from" | "to" | "emptiedList">
): { count: number; place: MovePlace } {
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

function nativeMoveBack(
  source: Selection,
  after: Node,
  blocks: readonly string[]
): MoveBack | undefined {
  const { $from, from, to } = source;
  const original = $from.doc;
  const list = $from.parent;
  const parent = $from.depth === 0 ? null : blockIdOf(list);
  const wanted = new Set(blocks);
  if (parent !== null) wanted.add(parent);
  const positions = new Map<string, number>();
  let duplicate = false;
  after.descendants((node, pos) => {
    const id = blockIdOf(node);
    if (id === null || !wanted.has(id)) return;
    duplicate ||= positions.has(id);
    positions.set(id, pos);
  });
  const first = positions.get(blocks[0]);
  if (first === undefined || duplicate) return undefined;
  const $first = after.resolve(first);
  const nextParent = $first.depth === 0 ? null : blockIdOf($first.parent);
  if (!isOutlineContainer($first.parent) || ($first.depth > 0 && nextParent === null)) {
    return undefined;
  }
  for (let index = 0, pos = first; index < blocks.length; index++) {
    if (positions.get(blocks[index]) !== pos) return undefined;
    const node = after.nodeAt(pos);
    if (node === null || after.resolve(pos).parent !== $first.parent) return undefined;
    pos += node.nodeSize;
  }
  const wholeList =
    (list.type.name === "bullet_list" || list.type.name === "ordered_list") &&
    from === $from.start() &&
    to === $from.end();
  const parentPos = parent === null ? undefined : positions.get(parent);
  if (parent !== null && wholeList && parentPos !== undefined && parent === nextParent) {
    const $oldList = original.resolve($from.before());
    const $newList = after.resolve(parentPos);
    if (
      blockIdOf($oldList.parent) === blockIdOf($newList.parent) &&
      $oldList.index() === $newList.index()
    )
      return undefined;
    return {
      blocks: [parent],
      place: placeBefore(original, { from: $from.before(), to: $from.after() }).place,
    };
  }
  if (parent === nextParent && $from.index() === $first.index()) return undefined;
  const emptiedList = wholeList && parentPos === undefined ? list : undefined;
  return { blocks, place: placeBefore(original, { from, to, emptiedList }).place };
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
    const uiEvent = tr.getMeta("uiEvent");
    if (uiEvent !== undefined) part.setMeta("uiEvent", uiEvent);
    // This is ProseMirror's moved-selection scroll, not the page's saved reading place.
    if (tr.scrolledIntoView) part.scrollIntoView();
  }
  return part;
}

function dispatchMoveSteps(
  view: EditorView,
  tr: Transaction,
  localHistory: boolean,
  expected?: EditorState
): boolean {
  let probe = view.state;
  let probeFirst: Transaction | undefined;
  for (let index = 0; index < tr.steps.length; index++) {
    if (expected !== undefined && !probe.doc.eq(tr.docs[index])) return false;
    const part = movePart(probe, tr, index, localHistory, probeFirst);
    const applied = probe.applyTransaction(part);
    if (applied.transactions.length === 0) return false;
    probe = applied.state;
    probeFirst ??= part;
  }
  if (
    expected !== undefined &&
    (!probe.doc.eq(expected.doc) || !probe.selection.eq(expected.selection))
  ) {
    return false;
  }
  const folds = captureFolds(view.state);
  closeSharedUndoStep(view);
  let first: Transaction | undefined;
  for (let index = 0; index < tr.steps.length; index++) {
    const part = movePart(view.state, tr, index, localHistory, first);
    view.dispatch(part);
    first ??= part;
  }
  restoreFolds(view, folds);
  return true;
}

function dispatchMove(
  view: EditorView,
  tr: Transaction,
  localHistory: boolean
): MoveBack[] | undefined {
  const moves = tr.getMeta(outlineMoveKey) as readonly OutlineMove[];
  const before = moves.map((move) => placeBefore(tr.docs[move.step], move));
  if (!dispatchMoveSteps(view, tr, localHistory)) return undefined;
  const { doc } = view.state;
  return moves
    .map((move, index) => {
      const at = doc.resolve(tr.mapping.slice(stepAfterOutlineMove(move)).map(move.at));
      return { blocks: blockIdsFrom(at, before[index].count), place: before[index].place };
    })
    .reverse();
}

function dispatchNativeMove(
  view: EditorView,
  source: Selection,
  blocks: readonly string[],
  tr: Transaction
): boolean {
  const { state } = view;
  const deletion = tr.steps[0];
  if (
    tr.before !== source.$from.doc ||
    tr.before !== state.doc ||
    tr.steps.length !== 2 ||
    !(deletion instanceof ReplaceStep) ||
    deletion.slice.size !== 0 ||
    deletion.from > source.from ||
    deletion.to < source.to ||
    nativeMoveBack(source, tr.doc, blocks) === undefined
  ) {
    return false;
  }
  const arrival = arrivingIn(view);
  if (arrival === null) return false;
  withTransfer(tr, arrival);
  const expected = state.applyTransaction(tr);
  if (expected.transactions.length === 0) return false;
  withTransfer(tr, { ...arrival, handle: true });
  try {
    return dispatchMoveSteps(view, tr, false, expected.state);
  } finally {
    withTransfer(tr, arrival);
  }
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

interface SavedCaret {
  type: string;
  anchor: Y.RelativePosition;
  head: Y.RelativePosition;
  anchorBlock?: string | null;
  headBlock?: string | null;
  node?: Node;
  unheld?: SavedCaret;
}

interface ListKeyCarets {
  before: SavedCaret;
  after: SavedCaret;
}

const listKeyCarets = Symbol("listKeyCarets");
const storedCaret = Symbol("storedCaret");

function saveCaret(caret: SavedCaret | null | undefined): SavedUndoCaret | undefined {
  if (caret == null) return undefined;
  return { ...caret, node: caret.node?.toJSON(), unheld: saveCaret(caret.unheld) };
}

function loadCaret(caret: SavedUndoCaret | undefined, schema: Schema): SavedCaret | undefined {
  if (!caret?.anchor || !caret.head) return undefined;
  return {
    ...caret,
    anchor: Y.createRelativePositionFromJSON(caret.anchor),
    head: Y.createRelativePositionFromJSON(caret.head),
    node: caret.node === undefined ? undefined : Node.fromJSON(schema, caret.node),
    unheld: loadCaret(caret.unheld, schema),
  };
}

function translateCaret(
  caret: SavedCaret | undefined,
  doc: Y.Doc,
  local: readonly (readonly HistoryTranslation[])[],
  translate: TranslateUndoRange | undefined
): SavedCaret | undefined {
  if (caret === undefined) return undefined;
  const anchor = rebaseCaretPosition(doc, caret.anchor, local, translate);
  const head = rebaseCaretPosition(doc, caret.head, local, translate);
  if (!anchor || !head) return undefined;
  return { ...caret, anchor, head, unheld: translateCaret(caret.unheld, doc, local, translate) };
}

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
  if (!view.isDestroyed && view.editable) runWithSavedCaret(view, manager, action);
  return true;
}

function runWithSavedCaret(
  view: EditorView,
  manager: Y.UndoManager,
  action: UndoAction,
  run: () => void = () => manager[action]()
): void {
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  if (!binding) {
    run();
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
    run();
  } finally {
    manager.doc.off("beforeObserverCalls", handOver);
    manager.off("stack-item-added", carryCarets);
  }
}

function runLocalUndo(view: EditorView, action: UndoAction): boolean {
  (action === "undo" ? undo : redo)(view.state, view.dispatch);
  return true;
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

interface UndoRetry {
  item: UndoItem;
  history: UndoHistoryPort;
  current: boolean;
}

export class EditorUndoManager extends Y.UndoManager {
  private history: UndoHistoryPort | undefined;
  private archive = new UndoDeletionArchive(undefined);
  private readonly stopWatchingHistory: () => void;
  private readonly localTranslations: HistoryTranslation[][] = [];

  constructor(
    private readonly view: EditorView,
    private readonly fragment: Y.XmlFragment
  ) {
    super(fragment, {
      trackedOrigins: new Set([ySyncPluginKey]),
      deleteFilter: (item) => defaultDeleteFilter(item, defaultProtectedNodes),
      captureTransaction: (tr) =>
        tr.meta.get("addToHistory") !== false &&
        (tr.origin !== ySyncPluginKey || tr.meta.has("addToHistory")),
    });
    liveUndoManagers.set(view, this);
    this.admitHistory(sharedUndoHistoryOf(this.doc));
    this.stopWatchingHistory = observeSharedUndoHistory(this.doc, (history) => {
      this.admitHistory(history);
      if (history !== undefined) publishStacks(view);
    });
    setNativeDropHistory(view, (source, dispatch) => this.recordNativeDrop(source, dispatch));
  }

  private admitHistory(history: UndoHistoryPort | undefined): void {
    if (this.history === history) return;
    this.history?.setSnapshotReader(undefined);
    this.history = history;
    const restored = history?.takeRestored();
    if (restored?.version === 1) {
      if (this.undoStack.length === 0 && this.redoStack.length === 0) {
        this.redoStack = restored.redo.map((item) => this.loadItem(item));
      }
      this.undoStack = [...restored.undo.map((item) => this.loadItem(item)), ...this.undoStack];
      this.archive = new UndoDeletionArchive(restored.deletedContent);
    }
    history?.setSnapshotReader(() => this.snapshot());
  }

  private loadItem(saved: SavedUndoItem): UndoItem {
    const schema = this.view.state.schema;
    const item =
      saved.kind === "move"
        ? moveItem(
            saved.moves.map(({ blocks, place }) => ({
              blocks,
              place: {
                ...place,
                wrapper:
                  place.wrapper === undefined ? undefined : Node.fromJSON(schema, place.wrapper),
              },
            }))
          )
        : {
            insertions: undoDeleteSet(saved.insertions),
            deletions: undoDeleteSet(saved.deletions),
            meta: new Map(),
          };
    const caret = loadCaret(saved.caret, schema);
    if (caret !== undefined) item.meta.set(storedCaret, caret);
    const before = loadCaret(saved.carets?.before, schema);
    const after = loadCaret(saved.carets?.after, schema);
    if (before !== undefined && after !== undefined)
      item.meta.set(listKeyCarets, { before, after });
    return item;
  }

  private snapshot(): UndoHistorySnapshot {
    const binding = ySyncPluginKey.getState(this.view.state)?.binding;
    const translate = this.history?.translate;
    const saveCurrentCaret = (caret: SavedCaret | null | undefined) =>
      saveCaret(translateCaret(caret ?? undefined, this.doc, this.localTranslations, translate));
    const save = (item: UndoItem): SavedUndoItem => {
      const caret = saveCurrentCaret(item.meta.get(binding) ?? item.meta.get(storedCaret));
      const list: ListKeyCarets | undefined = item.meta.get(listKeyCarets);
      const before = saveCurrentCaret(list?.before);
      const after = saveCurrentCaret(list?.after);
      const meta = { caret, carets: before && after ? { before, after } : undefined };
      const moves: readonly MoveBack[] | undefined = item.meta.get(moveHistory);
      if (moves !== undefined) {
        return {
          ...meta,
          kind: "move",
          moves: moves.map(({ blocks, place }) => ({
            blocks,
            place: { ...place, wrapper: place.wrapper?.toJSON() },
          })),
        };
      }
      return {
        ...meta,
        kind: "yjs",
        insertions: this.currentInsertions(item),
        deletions: currentHistoryRanges(
          this.doc,
          historyRanges(item.deletions),
          this.localTranslations
        ),
      };
    };
    const undo = this.undoStack.map(save);
    const redo = this.redoStack.map(save);
    const native = [...this.undoStack, ...this.redoStack].filter(
      (item) => !item.meta.has(moveHistory)
    );
    const deletedContent = this.archive.capture(this.doc, native);
    return { version: 1, undo, redo, deletedContent };
  }

  private currentInsertions(item: UndoItem) {
    const local = currentHistoryRanges(
      this.doc,
      historyRanges(item.insertions),
      this.localTranslations
    );
    const translate = this.history?.translate;
    const moved = translateRanges(local, translate && ((range) => translate(range, "insertion")));
    return currentHistoryRanges(this.doc, moved, this.localTranslations);
  }

  private prepareItem(item: UndoItem): UndoItem {
    if (this.history === undefined) return item;
    const meta = new Map(item.meta);
    const translate = this.history.translate;
    const binding = ySyncPluginKey.getState(this.view.state)?.binding;
    if (binding) {
      const caret: SavedCaret | undefined = meta.get(binding) ?? meta.get(storedCaret);
      const mapped = translateCaret(caret, this.doc, this.localTranslations, translate);
      if (mapped !== undefined) meta.set(binding, mapped);
      else meta.delete(binding);
      const list: ListKeyCarets | undefined = meta.get(listKeyCarets);
      if (list !== undefined) {
        const before = translateCaret(list.before, this.doc, this.localTranslations, translate);
        const after = translateCaret(list.after, this.doc, this.localTranslations, translate);
        if (before !== undefined && after !== undefined) meta.set(listKeyCarets, { before, after });
        else meta.delete(listKeyCarets);
      }
    }
    return {
      ...item,
      meta,
      insertions: undoDeleteSet(this.currentInsertions(item)),
      deletions: undoDeleteSet(
        currentHistoryRanges(this.doc, historyRanges(item.deletions), this.localTranslations)
      ),
    };
  }

  private applyArchived(item: UndoItem, action: "undo" | "redo", prepared: PreparedUndo): UndoItem {
    this.undoing = action === "undo";
    this.redoing = action === "redo";
    this.currStackItem = item;
    try {
      let changedParentTypes: Y.Transaction["changedParentTypes"] = new Map();
      this.doc.transact((tr) => {
        changedParentTypes = tr.changedParentTypes;
        Y.applyUpdate(this.doc, prepared.update, this);
        tr.local = true;
        followPreparedUndo(tr, prepared.redone);
        const binding = ySyncPluginKey.getState(this.view.state)?.binding;
        if (binding) {
          const local = [prepared.redone];
          const caret = translateCaret(item.meta.get(binding), this.doc, local, undefined);
          if (caret !== undefined) item.meta.set(binding, caret);
          const list: ListKeyCarets | undefined = item.meta.get(listKeyCarets);
          if (list !== undefined) {
            const before = translateCaret(list.before, this.doc, local, undefined);
            const after = translateCaret(list.after, this.doc, local, undefined);
            if (before !== undefined && after !== undefined)
              item.meta.set(listKeyCarets, { before, after });
          }
        }
      }, this);
      this.localTranslations.push([...prepared.redone]);
      this.emit("stack-item-popped", [
        { stackItem: item, type: action, origin: this, changedParentTypes },
        this,
      ]);
      return item;
    } finally {
      this.currStackItem = null;
      this.undoing = false;
      this.redoing = false;
    }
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
    this.history?.historyChanged();
  }

  captureMove<T>(perform: () => T): T {
    this.history?.beforeMove?.();
    return captureOutlineMove(this.view.state, perform);
  }

  private recordNativeDrop(source: Selection, dispatch: () => void): void {
    this.history?.beforeMove?.();
    const { $from, $to } = source;
    if (
      $from.doc !== this.view.state.doc ||
      source.empty ||
      $from.textOffset ||
      $to.textOffset ||
      !$from.sameParent($to) ||
      !isOutlineContainer($from.parent) ||
      ($from.depth > 0 && !blockIdOf($from.parent))
    ) {
      dispatch();
      return;
    }
    const blocks: string[] = [];
    for (let index = $from.index(); index < $to.index(); index++) {
      const id = blockIdOf($from.parent.child(index));
      if (id === null) {
        dispatch();
        return;
      }
      blocks.push(id);
    }
    if (blocks.length === 0) {
      dispatch();
      return;
    }
    this.closeStep();
    const start = this.undoStack.length;
    const { view } = this;
    const apply = view.dispatch;
    const applyDrop = (tr: Transaction) => {
      if (tr.getMeta("uiEvent") === "drop") {
        view.dispatch = apply;
        if (dispatchNativeMove(view, source, blocks, tr)) return;
      }
      apply(tr);
    };
    if (capturingOutlineMove(this.doc)) view.dispatch = applyDrop;
    try {
      dispatch();
    } finally {
      if (view.dispatch === applyDrop) view.dispatch = apply;
    }
    this.closeStep();
    const back = nativeMoveBack(source, this.view.state.doc, blocks);
    if (back === undefined) return;
    const captured = this.undoStack.splice(start);
    const [item] = captured;
    if (item === undefined) {
      this.recordMove([back]);
    } else {
      item.meta.set(moveHistory, [back]);
      item.insertions = Y.mergeDeleteSets(captured.map((step) => step.insertions));
      item.deletions = Y.mergeDeleteSets(captured.map((step) => step.deletions));
      this.undoStack.push(item);
      this.history?.historyChanged();
    }
    publishStacks(this.view);
  }

  private deferAction(
    action: UndoAction,
    item: UndoItem,
    history: UndoHistoryPort,
    refresh: Promise<boolean>
  ): void {
    this.closeStep();
    void refresh
      .then((current) => {
        const { view } = this;
        if (view.isDestroyed || !view.editable || hasFrozenTables(view)) return;
        if (sharedManagerOf(view) !== this) return;
        runWithSavedCaret(view, this, action, () => {
          this.applyAction(action, { item, history, current });
        });
      })
      .catch((error: unknown) => {
        console.error("Could not read current document Undo history", error);
      });
  }

  private pop(action: UndoAction, retry?: UndoRetry): UndoItem | null {
    const stack = action === "undo" ? this.undoStack : this.redoStack;
    const opposite = action === "undo" ? this.redoStack : this.undoStack;
    if (retry !== undefined && (stack.at(-1) !== retry.item || this.history !== retry.history)) {
      return null;
    }
    while (stack.length > 0 && (retry === undefined || stack.at(-1) === retry.item)) {
      const item = stack[stack.length - 1];
      const moves = item.meta.get(moveHistory) as readonly MoveBack[] | undefined;
      if (!moves) {
        const prepared = this.prepareItem(item);
        const history = this.history;
        const targets =
          history?.prepareAction === undefined
            ? "local"
            : undoTargetState(this.fragment, prepared, history.translate);
        if (history !== undefined && targets !== "local") {
          if (retry !== undefined && (!retry.current || targets === "missing")) break;
          if (retry === undefined) {
            const refresh = history.prepareAction?.(targets === "missing");
            if (refresh !== undefined) {
              this.deferAction(action, item, history, refresh);
              return null;
            }
            if (targets === "missing") break;
          }
        }
        const archived =
          this.history === undefined
            ? undefined
            : this.archive.prepare(this.doc, this.fragment, action, prepared, this.deleteFilter);
        stack.pop();
        const one = [prepared];
        let result = archived === undefined ? null : this.applyArchived(prepared, action, archived);
        if (result) {
          publishStacks(this.view);
          return result;
        }
        if (this.history !== undefined)
          prepared.deletions = retainedDeletionSet(this.doc, prepared.deletions);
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
        if (history !== undefined && targets === "detached") {
          stack.push(item);
          if (retry === undefined) {
            const refresh = history.prepareAction?.(true);
            if (refresh !== undefined) this.deferAction(action, item, history, refresh);
          }
          break;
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
        const moved = this.captureMove(() => {
          const inverse = dispatchMove(this.view, tr, false);
          if (!inverse) return false;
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
          return true;
        });
        if (!moved) break;
        return item;
      } finally {
        this.undoing = false;
        this.redoing = false;
      }
    }
    publishStacks(this.view);
    return null;
  }

  private applyAction(action: UndoAction, retry?: UndoRetry): UndoItem | null {
    try {
      return this.pop(action, retry);
    } finally {
      this.history?.historyChanged();
    }
  }

  override undo(): UndoItem | null {
    return this.applyAction("undo");
  }

  override redo(): UndoItem | null {
    return this.applyAction("redo");
  }

  override clear(clearUndoStack = true, clearRedoStack = true): void {
    const changed = (clearUndoStack && this.canUndo()) || (clearRedoStack && this.canRedo());
    super.clear(clearUndoStack, clearRedoStack);
    if (changed) this.history?.historyChanged();
  }

  override destroy(): void {
    destroyUndoListeners.call(this);
  }

  release(): void {
    setNativeDropHistory(this.view, undefined);
    this.stopWatchingHistory();
    this.history?.setSnapshotReader(undefined);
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
    const perform = () => {
      const inverse = dispatchMove(view, tr, !manager);
      if (!inverse) return;
      manager?.recordMove(inverse);
      separateUndoStep(view);
    };
    if (manager) manager.captureMove(perform);
    else captureOutlineMove(view.state, perform);
    return;
  }
  closeSharedUndoStep(view);
  view.dispatch(closeHistory(tr));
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
