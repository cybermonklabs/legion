import { prosePluginsCtx } from "@milkdown/core";
import type { Ctx } from "@milkdown/ctx";
import { closeHistory, isHistoryTransaction, redo, undo } from "@milkdown/kit/prose/history";
import { Fragment, type Node } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  Selection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { AttrStep } from "@milkdown/kit/prose/transform";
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
import { type AtomTransfer, atomTransfersOf, recordAtomTransfer } from "./html-atom-facts";
import { captureFolds, restoreFolds } from "./outliner-folds";
import { hasMod } from "./outliner-keys";
import {
  moveOutlineRange,
  type OutlineMove,
  type OutlineNode,
  outlineMoveKey,
} from "./outliner-structure";
import { readThePage } from "./progressive-build";
import {
  forgetSharedHistoryItems,
  notifySharedHistoryItem,
  type SharedHistoryNotice,
} from "./shared-history-items";
import { foldIntoStackItem } from "./stack-item-fold";

const liveUndoManagers = new WeakMap<EditorView, EditorUndoManager>();

type UndoItem = Y.UndoManager["undoStack"][number];

const pendingHistoryCorrections = new WeakSet<EditorView>();

export function queueHistoryCorrection(view: EditorView): void {
  pendingHistoryCorrections.add(view);
}

function clearHistoryCorrection(view: EditorView): void {
  pendingHistoryCorrections.delete(view);
}

function flushHistoryCorrection(
  view: EditorView,
  manager: Y.UndoManager,
  inverse?: UndoItem
): void {
  if (!pendingHistoryCorrections.delete(view) || view.isDestroyed) return;
  const release = inverse ? foldIntoStackItem(manager, inverse) : undefined;
  try {
    view.dispatch(view.state.tr.setMeta("addToHistory", false));
  } finally {
    release?.();
  }
}

interface MovePlace {
  parent: string | null;
  before: string | null;
  after: string | null;
  index: number;
  /** Only the attributes of a list emptied by this move, never its old text. */
  wrapper?: Node;
}

interface MoveBack {
  blocks: readonly string[];
  place: MovePlace;
}

const moveHistory = Symbol("outline-move-history");

function inverseMove(doc: Node, move: OutlineMove): MoveBack {
  let $from = doc.resolve(move.from);
  let $to = doc.resolve(move.to);
  const blocks: string[] = [];
  for (let index = $from.index(); index < $to.index(); index++) {
    const id = blockIdOf($from.parent.child(index));
    if (!id) throw new Error("An outliner move requires stable block IDs");
    blocks.push(id);
  }
  let wrapper: Node | undefined;
  if (move.emptiedList) {
    wrapper = move.emptiedList.copy(Fragment.empty);
    const from = $from.before();
    const to = $from.after();
    $from = doc.resolve(from);
    $to = doc.resolve(to);
  }
  return {
    blocks,
    place: {
      parent: $from.depth === 0 ? null : blockIdOf($from.parent),
      before: $from.nodeBefore ? blockIdOf($from.nodeBefore) : null,
      after: $to.nodeAfter ? blockIdOf($to.nodeAfter) : null,
      index: $from.index(),
      wrapper,
    },
  };
}

/** Step `index` of the move `tr` as a transaction of its own on `state`. */
function movePart(
  state: EditorState,
  tr: Transaction,
  index: number,
  localHistory: boolean,
  first: Transaction | undefined,
  tokens: ReadonlyMap<AtomTransfer, object>
): Transaction {
  const part = state.tr.step(tr.steps[index]).setMeta("addToHistory", localHistory);
  if (first) part.setMeta("appendedTransaction", first);
  else closeHistory(part);
  for (const [transfer, token] of tokens) {
    const sourceHere = "step" in transfer.source && transfer.source.step === index;
    const destinationHere = "step" in transfer.destination && transfer.destination.step === index;
    if (sourceHere && destinationHere) {
      recordAtomTransfer(part, {
        ...transfer,
        source: { ...(transfer.source as { step: number; from: number; to: number }), step: 0 },
        destination: {
          ...(transfer.destination as { step: number; from: number; to: number }),
          step: 0,
        },
      });
    } else {
      if (sourceHere)
        recordAtomTransfer(part, {
          source: { ...(transfer.source as { step: number; from: number; to: number }), step: 0 },
          destination: { token },
        });
      if (destinationHere)
        recordAtomTransfer(part, {
          source: { token },
          destination: {
            ...(transfer.destination as { step: number; from: number; to: number }),
            step: 0,
          },
        });
    }
  }
  if (index === tr.steps.length - 1) {
    part.setSelection(Selection.fromJSON(part.doc, tr.selection.toJSON()));
    // This is ProseMirror's moved-selection scroll, not the page's saved reading place.
    if (tr.scrolledIntoView) part.scrollIntoView();
  }
  return part;
}

/** Cut and paste must reach Yjs separately. Its same-name diff otherwise rewrites the
 * paragraphs a move passes, giving their live text types to different block IDs.
 * The intermediate state never paints: both writes run in this same synchronous command.
 * A cut creates new Yjs types: concurrent edits to the not-yet-delivered old moved types do
 * not follow it. Undo/Redo instead read the moved blocks' current, post-delivery content.
 * A host's filter, such as the issue page's row hold, may refuse any part. A refused cut makes
 * the paste throw, and a refused paste loses the moved blocks, so every part first goes through
 * a probe state; where one is refused, nothing is dispatched and the result is undefined. */
function dispatchMove(
  view: EditorView,
  tr: Transaction,
  localHistory: boolean
): MoveBack[] | undefined {
  const transfers = atomTransfersOf(tr);
  const tokens = new Map(transfers.map((transfer) => [transfer, {}]));
  let probe = view.state;
  let probeFirst: Transaction | undefined;
  for (let index = 0; index < tr.steps.length; index++) {
    const part = movePart(probe, tr, index, localHistory, probeFirst, tokens);
    const applied = probe.applyTransaction(part);
    if (applied.transactions.length === 0) return undefined;
    probe = applied.state;
    probeFirst ??= part;
  }
  const moves = tr.getMeta(outlineMoveKey) as readonly OutlineMove[];
  const inverse = moves.map((move) => inverseMove(tr.docs[move.step], move)).reverse();
  const folds = captureFolds(view.state);
  // Only a move that applies closes the shared typing group before its writes.
  closeSharedUndoStep(view);
  // Each part is built again on the editor's own state: a plugin view, such as the derived
  // heading IDs, can dispatch between the cut and the paste.
  let first: Transaction | undefined;
  for (let index = 0; index < tr.steps.length; index++) {
    const part = movePart(view.state, tr, index, localHistory, first, tokens);
    view.dispatch(part);
    first ??= part;
  }
  // A cut temporarily removes its fold anchors. Restore this reader's folds only after the paste.
  restoreFolds(view, folds);
  return inverse;
}

/** Add the inverse to `tr`, resolved against its current blocks, not saved paragraph contents.
 * Neighbour IDs keep its insertion point through peer typing and insertions; a deleted parent
 * stays deleted. False where the moved blocks are gone or no longer one run of siblings. */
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
  // A peer may have reordered the blocks or put another block between them. The range from
  // the first to the last then holds a block this move never moved, or runs backwards.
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
    // Passed paragraphs can now follow this heading. They were not part of the original cut.
    expandSections: false,
  });
}

function moveItem(moves: readonly MoveBack[]): UndoItem {
  // UndoManager's public stack entries hold delete sets plus extensible metadata. A move's
  // history is operational metadata, not Yjs's deletion of its stale pre-cut text types.
  return {
    deletions: Y.createDeleteSet(),
    insertions: Y.createDeleteSet(),
    meta: new Map([[moveHistory, moves]]),
  };
}

/** A caret as y-prosemirror saves it on a step (`getRelativeSelection`): the selection's kind and
 *  its two ends as relative positions in the Yjs document. */
interface SavedCaret {
  type: string;
  anchor: Y.RelativePosition;
  head: Y.RelativePosition;
}

/** Where a list key found the caret and where it left it (`dispatchListKey`). */
interface ListKeyCarets {
  before: SavedCaret;
  after: SavedCaret;
}

/** The meta key of a list key's carets, on the key's own step and on each step its Undo and Redo
 *  push. */
const listKeyCarets = Symbol("listKeyCarets");

type UndoAction = "undo" | "redo";

/** `view`'s shared manager: yUndoPlugin's once the binding has adopted the build, and before that
 *  the live one `startSharedUndo` made as the first editable batch went live. */
function sharedManagerOf(view: EditorView): Y.UndoManager | undefined {
  return yUndoPluginKey.getState(view.state)?.undoManager ?? liveUndoManagers.get(view);
}

function runSharedUndo(view: EditorView, action: UndoAction): boolean {
  const manager = sharedManagerOf(view);
  if (!manager) return false;
  runWithSavedCaret(view, manager, action);
  // A shared editor never falls back to ProseMirror history, even with an empty stack.
  return true;
}

/** `manager`'s Undo or Redo. An Undo, and a list key's Redo, put the caret back where the step
 *  saved it.
 *  y-prosemirror puts the caret where a step saved it before its edit, read from
 *  `beforeTransactionSelection`, which its `stack-item-popped` listener sets. Yjs emits that
 *  event only after the undo has redrawn the editor, which then keeps the caret from before the
 *  undo: on another item, or another offset, once the undo removes the item that held it. So set
 *  it as the undo's observers start, from the step Yjs applied: it skips a step a peer's edits
 *  left with nothing to undo. Not a node selection: it can name a node a peer has deleted, which
 *  the restore then fails to select, so the undo keeps the caret it maps.
 *  A redo sets the caret only for a list key's step, where the key left it (`dispatchListKey`).
 *  Any other redo keeps the caret y-prosemirror gives it: the caret y-prosemirror saves on a redo
 *  step is read against the document the undo had already changed (`tests/shared-undo.test.ts`
 *  U18). While the first batches build, the editor has no binding and no step holds a caret, so
 *  the action keeps the caret it maps. An outliner move's step is replayed by `EditorUndoManager`
 *  through ProseMirror, whose Yjs writes have the sync plugin, not `manager`, as their origin, so
 *  it carries its own selection and takes nothing here. */
function runWithSavedCaret(
  view: EditorView,
  manager: Y.UndoManager,
  action: UndoAction,
  replay?: () => void
): void {
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  if (!binding) {
    if (replay) replay();
    else if (action === "undo") manager.undo();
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
  // The step this action pushes on the other stack keeps the list key's carets, and saves the one
  // its own Undo or Redo puts back. y-prosemirror's own `stack-item-added` listener, which its
  // plugin view added before this one, saved its caret on that step first; this overwrites it.
  const carryCarets = ({ stackItem }: { stackItem: UndoItem }) => {
    const carets: ListKeyCarets | undefined = manager.currStackItem?.meta.get(listKeyCarets);
    if (carets === undefined) return;
    stackItem.meta.set(listKeyCarets, carets);
    stackItem.meta.set(binding, action === "undo" ? carets.after : carets.before);
  };
  manager.doc.on("beforeObserverCalls", handOver);
  manager.on("stack-item-added", carryCarets);
  try {
    if (replay) replay();
    else if (action === "undo") manager.undo();
    else manager.redo();
  } finally {
    manager.doc.off("beforeObserverCalls", handOver);
    manager.off("stack-item-added", carryCarets);
  }
}

function runLocalUndo(view: EditorView, action: UndoAction): boolean {
  (action === "undo" ? undo : redo)(view.state, view.dispatch);
  // Answered with nothing to do too: offered on, a Mod-Shift-z whose key is `z` (Caps Lock) would
  // be read again by prosemirror-keymap, once Redo declined it, without Shift, as Mod-z's Undo.
  return true;
}

/** What a key asks of an editable view: Undo for Mod-z, and Redo for Mod-y and for Mod-Shift-z,
 *  whose key reads `Z`, or `z` with Caps Lock on. Alt, Mod-Shift-y and a key during a
 *  composition ask for neither. Any other one-character key but a space, such as `я` or `н` on a
 *  Cyrillic layout, is read by its key code, `z` for 90 and `y` for 89, as prosemirror-keymap
 *  reads it, so that no keymap's Undo or Redo takes it first. */
function undoKeyAction(view: EditorView, event: KeyboardEvent): UndoAction | null {
  if (view.isDestroyed || !view.editable || event.isComposing || view.composing || event.altKey)
    return null;
  if (!hasMod(event)) return null;
  let key = event.key.toLowerCase();
  if (key !== "z" && key !== "y" && event.key.length === 1 && event.key !== " ") {
    if (event.keyCode === 90) key = "z";
    else if (event.keyCode === 89) key = "y";
  }
  if ((key !== "z" && key !== "y") || (key === "y" && event.shiftKey)) return null;
  return event.shiftKey || key === "y" ? "redo" : "undo";
}

/** `props` with an Undo or Redo key offered first in its `keydown` to `run`, which says whether
 *  it took the key. A key taken is prevented and goes no further; every other key goes on to
 *  `props`' own handler. */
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

/** `props` with shared Undo and Redo answered first in its `keydown` and `beforeinput`. What
 *  either answers goes no further; every other event goes on to `props`' own handler. */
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

/** `props` with ProseMirror history's Undo and Redo answered first in its `keydown`, for an
 *  editor whose Undo and Redo are that history's alone (`undo: 'local'`): each Undo or Redo key
 *  (`undoKeyAction`) runs its own action alone, and is prevented, even with nothing to do. Every
 *  other key goes on to `props`' own handler, and the browser's `historyUndo` and `historyRedo`
 *  input to prosemirror-history's own. */
export function withLocalUndoKeys(props: EditorProps): EditorProps {
  return withUndoKeyDown(props, runLocalUndo);
}

const { destroy: destroyUndoListeners } = Object.getPrototypeOf(Y.UndoManager.prototype) as {
  destroy(this: Y.UndoManager): void;
};

export interface CompositionCapture {
  release(): void;
  cancelEmpty(keepSpread: boolean, keepCaret: boolean): void;
}

interface SpreadRevision {
  owner: Y.XmlElement;
  inserted: Y.ID;
  displaced: Y.ID | undefined;
}

interface HeldCapture extends CompositionCapture {
  readonly compositionId: number;
  readonly timeout: number;
  readonly previous: readonly UndoItem[];
  readonly caret: SavedCaret | null;
  readonly spreadOwner?: Y.XmlElement;
  readonly displaced?: Y.Item;
  dispatching: boolean;
  item?: UndoItem;
  revision?: SpreadRevision;
}

type SpreadSource = { readonly owner: Y.XmlElement } | null;

function eachStoredItem(
  doc: Y.Doc,
  set: ReturnType<typeof Y.createDeleteSet>,
  visit: (item: Y.Item, clock: number, length: number) => boolean
): boolean {
  for (const [client, ranges] of set.clients) {
    for (const range of ranges) {
      const end = range.clock + range.len;
      for (let clock = range.clock; clock < end; ) {
        const item = Y.getItem(doc.store, Y.createID(client, clock));
        if (!(item instanceof Y.Item)) return false;
        const length = Math.min(end, item.id.clock + item.length) - clock;
        if (!visit(item, clock, length)) return false;
        clock += length;
      }
    }
  }
  return true;
}

function spreadItemOwner(manager: Y.UndoManager, item: UndoItem): Y.XmlElement | undefined {
  let owner: Y.XmlElement | undefined;
  const valid = (struct: Y.Item) => {
    if (
      !(struct.parent instanceof Y.XmlElement) ||
      struct.parent.nodeName !== "list_item" ||
      struct.parentSub !== "spread" ||
      (owner && struct.parent !== owner)
    )
      return false;
    owner = struct.parent;
    return true;
  };
  return eachStoredItem(manager.doc, item.insertions, valid) &&
    eachStoredItem(manager.doc, item.deletions, valid)
    ? owner
    : undefined;
}

function ownsNativeRevision(manager: Y.UndoManager, item: UndoItem, revision: Y.ID): boolean {
  if (Y.isDeleted(item.insertions, revision)) return true;
  let owns = false;
  eachStoredItem(manager.doc, item.insertions, (initial, clock, length) => {
    let struct = initial;
    let offset = clock - struct.id.clock;
    for (;;) {
      if (
        struct.id.client === revision.client &&
        revision.clock >= struct.id.clock + offset &&
        revision.clock < struct.id.clock + offset + length
      )
        owns = true;
      if (!struct.redone || owns) break;
      const next = Y.createID(struct.redone.client, struct.redone.clock + offset);
      const redone = Y.getItem(manager.doc.store, next);
      if (!(redone instanceof Y.Item)) break;
      offset = next.clock - redone.id.clock;
      struct = redone;
    }
    return !owns;
  });
  return owns;
}

function withoutRevision(
  set: ReturnType<typeof Y.createDeleteSet>,
  id: Y.ID | undefined
): ReturnType<typeof Y.createDeleteSet> {
  if (!id) return set;
  const masked = Y.createDeleteSet();
  for (const [client, ranges] of set.clients) {
    const remaining = [];
    for (const range of ranges) {
      const end = range.clock + range.len;
      if (client !== id.client || id.clock < range.clock || id.clock >= end) remaining.push(range);
      else {
        if (range.clock < id.clock)
          remaining.push({ clock: range.clock, len: id.clock - range.clock });
        if (id.clock + 1 < end) remaining.push({ clock: id.clock + 1, len: end - id.clock - 1 });
      }
    }
    if (remaining.length) masked.clients.set(client, remaining);
  }
  return masked;
}

export function holdCapturedStep(
  view: EditorView,
  compositionId: number,
  dispatchPreparation: () => void,
  spreadOwner?: Y.XmlElement
): CompositionCapture | undefined {
  const manager = sharedManagerOf(view);
  if (!(manager instanceof EditorUndoManager)) {
    dispatchPreparation();
    return;
  }
  return manager.holdComposition(compositionId, dispatchPreparation, spreadOwner);
}

export class EditorUndoManager extends Y.UndoManager {
  private replaySource: UndoItem | null = null;
  private capture: HeldCapture | undefined;
  private capturedTransaction: Y.Transaction | undefined;
  private readonly spreadSources = new Map<UndoItem, SpreadSource>();
  private replayStacks: readonly (readonly UndoItem[])[] | undefined;

  private pruneSpreadSources(): void {
    const live = new Set([...this.undoStack, ...this.redoStack]);
    for (const stack of this.replayStacks ?? []) for (const item of stack) live.add(item);
    if (this.currStackItem) live.add(this.currStackItem);
    for (const item of this.spreadSources.keys())
      if (!live.has(item)) this.spreadSources.delete(item);
  }

  holdComposition(
    compositionId: number,
    dispatchPreparation: () => void,
    spreadOwner?: Y.XmlElement
  ): CompositionCapture | undefined {
    this.capture?.release();
    this.closeStep();
    const binding = ySyncPluginKey.getState(this.view.state)?.binding;
    const capture: HeldCapture = {
      compositionId,
      timeout: this.captureTimeout,
      previous: [...this.undoStack],
      caret: binding ? getRelativeSelection(binding, this.view.state) : null,
      spreadOwner,
      displaced: spreadOwner?._map.get("spread"),
      dispatching: true,
      release: () => {
        if (this.capture !== capture) return;
        this.capture = undefined;
        this.captureTimeout = capture.timeout;
        this.closeStep();
      },
      cancelEmpty: (keepSpread, keepCaret) => {
        if (this.capture !== capture) return;
        this.cancelComposition(capture, keepSpread, keepCaret);
      },
    };
    this.capture = capture;
    this.captureTimeout = Number.POSITIVE_INFINITY;
    try {
      dispatchPreparation();
    } catch (error) {
      capture.release();
      throw error;
    } finally {
      capture.dispatching = false;
    }
    if (!capture.item) {
      capture.release();
      return;
    }
    return capture;
  }

  private classifySpread(notice: SharedHistoryNotice, source: UndoItem | null): void {
    const owner = spreadItemOwner(this, notice.stackItem);
    let proved = false;
    if (owner && notice.origin === this && source) {
      proved = this.spreadSources.get(source)?.owner === owner;
    } else if (owner && notice.origin === ySyncPluginKey) {
      const root = batchMarker.getState(this.view.state) as Transaction | undefined;
      const previous = this.spreadSources.get(notice.stackItem);
      const steps = root?.steps ?? [];
      const first = steps[0];
      proved =
        first instanceof AttrStep &&
        first.attr === "spread" &&
        root!.before.nodeAt(first.pos)?.type.name === "list_item" &&
        steps.every(
          (step) => step instanceof AttrStep && step.attr === "spread" && step.pos === first.pos
        ) &&
        (previous === undefined || previous?.owner === owner);
    }
    this.spreadSources.set(notice.stackItem, proved && owner ? { owner } : null);
  }

  private cancelComposition(capture: HeldCapture, keepSpread: boolean, keepCaret: boolean): void {
    const owned = capture.item;
    if (!owned || !this.undoStack.includes(owned)) {
      capture.release();
      return;
    }
    const revision = capture.revision;
    const current = revision?.owner._map.get("spread");
    const retains =
      keepSpread &&
      revision !== undefined &&
      current !== undefined &&
      current.id.client === revision.inserted.client &&
      current.id.clock === revision.inserted.clock;
    const owners =
      retains && revision.displaced
        ? capture.previous.filter(
            (item) =>
              this.undoStack.includes(item) && ownsNativeRevision(this, item, revision.displaced!)
          )
        : [];
    const owner =
      revision &&
      owners.length === 1 &&
      this.spreadSources.get(owners[0]!)?.owner === revision.owner &&
      spreadItemOwner(this, owners[0]!) === revision.owner
        ? owners[0]
        : undefined;
    const undo = this.undoStack;
    const redo = this.redoStack;
    const insertions = owned.insertions;
    const deletions = owned.deletions;
    capture.release();
    const replayStacks = this.replayStacks;
    this.replayStacks = [undo, redo];
    this.undoStack = [owned];
    this.redoStack = [];
    let inverse: UndoItem | undefined;
    try {
      if (retains) {
        owned.insertions = withoutRevision(insertions, revision.inserted);
        owned.deletions = withoutRevision(deletions, revision.displaced);
      }
      if (keepCaret) {
        const binding = ySyncPluginKey.getState(this.view.state)?.binding;
        // The owned step saved the caret from before the preparation; a later local caret
        // outside the preparation replaces it, so this cancellation keeps that caret.
        if (binding) owned.meta.set(binding, getRelativeSelection(binding, this.view.state));
      }
      runWithSavedCaret(this.view, this, "undo", () => {
        super.undo();
      });
      inverse = this.redoStack.at(-1);
      flushHistoryCorrection(this.view, this, inverse);
      if (inverse) {
        this.redoStack = [inverse];
        this.clear(false, true);
      }
    } finally {
      owned.insertions = insertions;
      owned.deletions = deletions;
      this.undoStack = undo.filter((item) => item !== owned);
      this.redoStack = redo;
      this.replayStacks = replayStacks;
      if (owner && revision) {
        const kept = Y.createDeleteSet();
        kept.clients.set(revision.inserted.client, [{ clock: revision.inserted.clock, len: 1 }]);
        owner.insertions = Y.mergeDeleteSets([owner.insertions, kept]);
      }
      this.spreadSources.delete(owned);
      if (inverse) this.spreadSources.delete(inverse);
      this.pruneSpreadSources();
      publishStacks(this.view);
    }
  }
  constructor(
    private readonly view: EditorView,
    fragment: Y.XmlFragment
  ) {
    super(fragment, {
      trackedOrigins: new Set([ySyncPluginKey]),
      deleteFilter: (item) => defaultDeleteFilter(item, defaultProtectedNodes),
      // Unmarked sync writes are repairs. Native Undo/Redo use this manager as their origin.
      captureTransaction: (tr) =>
        tr.meta.get("addToHistory") !== false &&
        (tr.origin !== ySyncPluginKey || tr.meta.has("addToHistory")),
    });
    // The progressive write path is live before yUndoPlugin can use the complete mapping.
    liveUndoManagers.set(view, this);
    const captureTransaction = this.captureTransaction;
    this.captureTransaction = (transaction) => {
      const root = batchMarker.getState(this.view.state) as Transaction | undefined;
      if (
        this.capture &&
        !this.capture.dispatching &&
        transaction.origin === ySyncPluginKey &&
        transaction.meta.get("addToHistory") !== false &&
        root?.getMeta("composition") !== this.capture.compositionId
      ) {
        this.capture.release();
      }
      this.capturedTransaction = transaction;
      return captureTransaction(transaction);
    };
  }

  override emit(...[name, args]: Parameters<Y.UndoManager["emit"]>): void {
    const source = this.currStackItem ?? this.replaySource;
    const notice =
      name === "stack-item-added" || name === "stack-item-updated"
        ? (args[0] as SharedHistoryNotice)
        : undefined;
    if (notice) {
      this.classifySpread(notice, source);
      notifySharedHistoryItem(this.view, notice, source);
    }
    super.emit(name, args);
    const capture = this.capture;
    if (notice && capture && notice.origin === ySyncPluginKey && notice.type === "undo") {
      if (!capture.item && capture.dispatching && !capture.previous.includes(notice.stackItem)) {
        capture.item = notice.stackItem;
        const current = capture.spreadOwner?._map.get("spread");
        const transaction = this.capturedTransaction;
        if (
          current &&
          transaction &&
          Y.isDeleted(notice.stackItem.insertions, current.id) &&
          (!capture.displaced || Y.isDeleted(transaction.deleteSet, capture.displaced.id))
        ) {
          capture.revision = {
            owner: capture.spreadOwner!,
            inserted: current.id,
            displaced: capture.displaced?.id,
          };
        }
      }
      const binding = ySyncPluginKey.getState(this.view.state)?.binding;
      if (capture.item === notice.stackItem && capture.caret && binding) {
        notice.stackItem.meta.set(binding, capture.caret);
      }
    }
    this.pruneSpreadSources();
  }

  closeStep(): void {
    super.stopCapturing();
  }

  override stopCapturing(): void {
    // y-prosemirror calls this for derived non-history writes, including heading IDs.
    // Those writes must not split consecutive typing. Undo and Redo still need their boundary.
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
    this.capture?.release();
    const stack = action === "undo" ? this.undoStack : this.redoStack;
    const opposite = action === "undo" ? this.redoStack : this.undoStack;
    while (stack.length > 0) {
      const item = stack[stack.length - 1];
      const moves = item.meta.get(moveHistory) as readonly MoveBack[] | undefined;
      if (!moves) {
        // Native UndoManager skips empty entries internally. Isolate one entry so an earlier
        // text edit invalidated by a cut cannot also skip our next operational move entry.
        stack.pop();
        const one = [item];
        let result: UndoItem | null;
        const previousInverse = opposite.at(-1);
        const replayStacks = this.replayStacks;
        this.replayStacks = [stack, opposite];
        if (action === "undo") {
          this.undoStack = one;
          try {
            result = super.undo();
          } finally {
            this.undoStack = stack;
            this.replayStacks = replayStacks;
            this.pruneSpreadSources();
          }
        } else {
          this.redoStack = one;
          try {
            result = super.redo();
          } finally {
            this.redoStack = stack;
            this.replayStacks = replayStacks;
            this.pruneSpreadSources();
          }
        }
        const inverse = opposite.at(-1);
        flushHistoryCorrection(this.view, this, inverse !== previousInverse ? inverse : undefined);
        if (result) {
          // Plugin state read the isolated native stack during its Yjs transaction. Publish
          // the restored stack's availability before another command or menu reads it.
          publishStacks(this.view);
          return result;
        }
        continue;
      }
      const tr = this.view.state.tr;
      // An entry whose blocks a peer removed or scattered is stale. Yjs skips an entry it
      // cannot apply too. Every move of the entry goes in one transaction, or none does.
      if (!moves.every((move) => replayMove(tr, move))) {
        stack.pop();
        continue;
      }
      this.undoing = action === "undo";
      this.redoing = action === "redo";
      try {
        this.replaySource = item;
        const inverse = dispatchMove(this.view, tr, false);
        // A host's filter refused the replay. That is the host's policy, not a stale entry:
        // the entry stays on its stack, and this Undo or Redo does nothing.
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
        // yUndoPlugin stores a relative selection under its binding key. This operation has
        // already carried the current selection with the current text, so do not restore one
        // captured before the cut on a subsequent native Yjs transaction.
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
        this.replaySource = null;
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
    // Plugin reconfiguration replaces the yUndo view, not its state. Remove its old stack
    // listeners without detaching the manager's document observers.
    destroyUndoListeners.call(this);
  }

  release(): void {
    this.capture?.release();
    clearHistoryCorrection(this.view);
    this.spreadSources.clear();
    liveUndoManagers.delete(this.view);
    forgetSharedHistoryItems(this.view);
    super.destroy();
  }
}

/** `view`'s manager over `fragment`, made at the first ask and the same one at every later ask.
 *  The editor asks as its first editable batch goes live, so the manager captures the reader's
 *  edits from then on, while more batches load, and again at the adoption
 *  (`connectWithSharedUndo`), where it is made for a document that had no batch. */
export function startSharedUndo(view: EditorView, fragment: Y.XmlFragment): EditorUndoManager {
  return liveUndoManagers.get(view) ?? new EditorUndoManager(view, fragment);
}

/** Connects `collabService` with `view`'s manager (`startSharedUndo`) as yUndoPlugin's, then
 *  puts the collab plugins before every plugin `ctx` held before the connection, the host's
 *  plugins among them, in the order they had. ySync then writes a local edit to the shared
 *  document before a plugin view dispatches a derived non-history write after it. */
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

/** Connects `collabService` for an editor whose Undo and Redo are ProseMirror history's alone
 *  (`undo: 'local'`): yUndoPlugin's manager over `fragment` captures nothing. `withLocalUndoKeys`
 *  answers Mod-z, Mod-y and Mod-Shift-z before any keymap, and where another key reaches the
 *  collab keymap's `undo` or `redo` once Milkdown's history has declined it, as Mod-Shift-y read
 *  as `y` does, y-prosemirror's `undo` and `redo` answer false on an empty stack, so the key
 *  changes nothing there.
 *  yUndoPlugin's default manager would record the editor's writes, its history's Undo among
 *  them, and would bring what it takes back from the room, as the collaboration's change, which
 *  a host's filter of the reader's own edits lets through. */
export function connectWithLocalUndo(collabService: CollabService, fragment: Y.XmlFragment): void {
  const undoManager = new Y.UndoManager(fragment, { captureTransaction: () => false });
  collabService.mergeOptions({ yUndoOpts: { undoManager } });
  collabService.connect();
}

/** Releases `view`'s manager, where it has one, as the editor is torn down. */
export function releaseSharedUndo(view: EditorView): void {
  liveUndoManagers.get(view)?.release();
}

/** Close the Yjs typing group without dispatching an editor transaction. A document's shared
 *  manager ignores `stopCapturing` outside an undo (`EditorUndoManager`), so this closes its
 *  step instead. */
function closeSharedUndoStep(view: EditorView): void {
  const manager = sharedManagerOf(view);
  if (manager instanceof EditorUndoManager) manager.closeStep();
  else manager?.stopCapturing();
}

/** Close both typing groups before or after a discrete editor action. */
export function separateUndoStep(view: EditorView): void {
  if (view.isDestroyed) return;
  view.dispatch(closeHistory(view.state.tr));
  closeSharedUndoStep(view);
}

/** `separateUndoStep` with the binding's mux held, so that ySync's view update writes nothing to
 *  the shared document. After an Undo or Redo the editor can hold a local repair Yjs has not seen,
 *  such as the cells a table repair appends while ySync applies the step under that mux; written
 *  now, it would be a change no stack holds, and the next Redo would replay over it. The mux
 *  keeps the repair out of this step's publish only; how and when a table repair reaches Yjs is
 *  `./table-repair.ts`'s rule. Where the mux is already held, lib0's mutex runs the fallback,
 *  the same function, so the step still closes. */
function publishStacks(view: EditorView): void {
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  const run = () => separateUndoStep(view);
  if (binding) binding.mux(run, run);
  else run();
}

/** Record the action apart from typing on either side in both histories. A move a host's
 * filter refuses changes nothing: no document, no undo entry, no redo stack, no history step. */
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

/**
 * Record a list key's edit as its own step of the shared history, with where the key found the
 * caret and where it left it: Undo puts the caret back where the key found it, and Redo where the
 * key left it. y-prosemirror saves on a step the caret from before the last transaction of the
 * batch, read against the Yjs document from before the batch. A block id or an item number the
 * editor appends to the key makes that the caret after the key, read in the wrong document.
 * While the first batches build, before the adoption, the manager is live and the editor has no
 * binding to read a caret against (`startSharedUndo`): the key is still a step of its own, whose
 * Undo and Redo keep the caret they map, as every Undo there does (`runWithSavedCaret`).
 */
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

// y-prosemirror records a batch in the shared history by the addToHistory of its last
// transaction. Its view update also writes, with the next batch, a derived write it could not
// write when it was made, such as the heading id Milkdown sets while ySync applies a change of
// its own. A no-step marker at the end of the batch sets that decision without adding a
// ProseMirror history step. After a local edit whose appended writes say addToHistory: false, it
// records the batch, so those writes do not hide the edit. After a batch that made no edit and
// ends in no change, such as a caret move, it records nothing, so the derived write it carries is
// no step and leaves the Redo stack as it was. Each transaction before the marker keeps its own
// meta: Milkdown's `syncListOrderPlugin`, which comes before this plugin, numbers a list on a
// caret move only where no transaction of the batch says `addToHistory: false`.
export const sharedUndoBatchPlugin = $prose(
  () =>
    new Plugin({
      key: batchMarker,
      state: {
        init: () => undefined as Transaction | undefined,
        apply(tr, previous) {
          if (tr.docChanged) return tr.getMeta("appendedTransaction") ?? tr;
          return tr.getMeta("appendedTransaction") ? previous : undefined;
        },
      },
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
