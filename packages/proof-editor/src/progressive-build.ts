import type { Fragment, Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
import { Selection, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  initProseMirrorDoc,
  updateYFragment,
  ySyncPluginKey,
  yXmlFragmentToProsemirrorJSON,
} from "y-prosemirror";
import type * as Y from "yjs";

import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { fragmentDiff } from "./fragment-diff";
import { DOCUMENT_LOAD_META } from "./table-editing";
import { publishUndrawnBlocks, type UndrawnNode, undrawnBlocksChanged } from "./undrawn-blocks";

// biome-ignore lint/suspicious/noExplicitAny: y-prosemirror's own key type.
export type ProsemirrorMapping = Map<Y.AbstractType<any>, ProseMirrorNode | ProseMirrorNode[]>;

export interface TextBinding {
  readonly doc: Y.Doc;
  readonly mapping: ProsemirrorMapping;
  readonly type: Y.XmlFragment;
}

interface BindingMetadata {
  // biome-ignore lint/suspicious/noExplicitAny: y-prosemirror's own value type for this cache.
  isOMark: Map<any, boolean>;
  mapping: ProsemirrorMapping;
}

type Block = Y.XmlElement | Y.XmlText | Y.XmlHook;

const BATCH_BUDGET_MS = 120;

const FIRST_BATCH_BLOCKS = 8;

const MAX_BATCH_BLOCKS = 512;

const MAX_BATCH_GROWTH = 4;

const RECENT_BATCHES = 8;

function windowOnto(fragment: Y.XmlFragment, blocks: readonly Block[]): Y.XmlFragment {
  const window: Y.XmlFragment = Object.create(fragment);
  window.toArray = () => [...blocks];
  return window;
}

function writableWindowOnto(fragment: Y.XmlFragment, built: () => number): Y.XmlFragment {
  const window: Y.XmlFragment = Object.create(fragment);
  window.toArray = () => fragment.slice(0, built());
  window.insert = (index, content) => {
    fragment.insert(index, content);
  };
  window.delete = (index, length) => {
    fragment.delete(index, length);
  };
  return window;
}

function idsOf(blocks: readonly Block[]): string[] {
  const ids: string[] = [];
  for (const block of blocks) {
    const id = "getAttribute" in block ? block.getAttribute(BLOCK_ID_ATTR) : undefined;
    if (typeof id === "string" && id !== "") ids.push(id);
  }
  return ids;
}

interface Placed {
  readonly blocks: number;
  readonly ms: number;
}

/**
 * Part of what a batch costs is the plugins' work over the whole document, which a smaller batch
 * pays again and does not shorten. Two batches of clearly different sizes tell that part from the
 * cost of the blocks. Where that part leaves the blocks less than half of the budget, they may take
 * as long as it does, or a long document on a slow computer would end at one block for each batch.
 */
function nextBatch(placed: readonly Placed[]): number {
  const last = placed.at(-1);
  if (last === undefined || last.blocks === 0) return FIRST_BATCH_BLOCKS;
  const { blocks, ms } = last;
  const within = (size: number): number =>
    Math.max(
      1,
      Math.round(blocks / MAX_BATCH_GROWTH),
      Math.min(Math.round(size), blocks * MAX_BATCH_GROWTH, MAX_BATCH_BLOCKS)
    );
  const tellsApart = (size: number): boolean => size >= 2 * blocks || 2 * size <= blocks;
  const byMean = within((BATCH_BUDGET_MS * blocks) / ms);
  const other = placed
    .slice(-RECENT_BATCHES)
    .reverse()
    .find((batch) => tellsApart(batch.blocks));
  if (other === undefined) {
    if (tellsApart(byMean)) return byMean;
    return blocks === 1 ? 2 : Math.floor(blocks / 2);
  }
  const slope = (ms - other.ms) / (blocks - other.blocks);
  if (slope < 0) return byMean;
  // The slope of two equal costs can be -0.
  const perBlock = Math.max(0, Math.min(ms / blocks, slope));
  const standing = ms - perBlock * blocks;
  return within(Math.max(BATCH_BUDGET_MS - standing, standing) / perBlock);
}

export function endOfTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

export function isTheDocumentsOwn(tr: Transaction): boolean {
  const meta = tr.getMeta(ySyncPluginKey) as { isChangeOrigin?: boolean } | undefined;
  return meta?.isChangeOrigin === true;
}

export const BUILD_BATCH_META = "proof-editor:build-batch";

interface DOMObserver {
  readonly queue: readonly unknown[];
  readonly suppressingSelectionUpdates: boolean;
  flush(): void;
  forceFlush(always?: boolean): void;
  disconnectSelection(): void;
  connectSelection(): void;
  setCurSelection(): void;
  readonly currentSelection: {
    eq(selection: {
      readonly anchorNode: Node | null;
      readonly anchorOffset: number;
      readonly focusNode: Node | null;
      readonly focusOffset: number;
    }): boolean;
  };
}

export function domObserverOf(view: EditorView): DOMObserver {
  const observed = view as unknown as { domObserver: DOMObserver };
  return observed.domObserver;
}

interface InputState {
  readonly lastFocus: number;
  readonly lastTouch: number;
  readonly lastClick: { readonly time: number };
}

function inputStateOf(view: EditorView): InputState {
  const observed = view as unknown as { input: InputState };
  return observed.input;
}

interface ViewDesc {
  readonly size: number;
  ignoreMutation(mutation: { readonly type: "selection"; readonly target: Node | null }): boolean;
}

interface DocView {
  nearestDesc(dom: Node): ViewDesc | undefined;
}

function docViewOf(view: EditorView): DocView {
  const observed = view as unknown as { docView: DocView };
  return observed.docView;
}

function parentOf(node: Node): Node | null {
  const parent = (node as Partial<Slottable>).assignedSlot ?? node.parentNode;
  return parent?.nodeType === 11 ? ((parent as ShadowRoot).host ?? null) : parent;
}

export function readThePage(view: EditorView): void {
  const observer = domObserverOf(view);
  if (!view.editable) {
    observer.forceFlush(true);
    return;
  }
  if (!aDOMChangeWaits(view)) observer.flush();
}

function aDOMChangeWaits(view: EditorView): boolean {
  return domObserverOf(view).queue.length > 0;
}

export function canReadTheCaret(view: EditorView): boolean {
  if (view.isDestroyed || view.composing) return false;
  if (!view.editable) return true;
  return view.hasFocus() && !aDOMChangeWaits(view);
}

const FOCUS_RESET_MS = 200;

const POINTER_CARET_MS = 300;

export function pageSelectionProseMirrorWouldTake(
  view: EditorView
): { anchor: number; head: number } | undefined {
  if (view.isDestroyed) return undefined;
  const page = view.dom.ownerDocument.getSelection();
  if (page === null) return undefined;
  const { anchorNode, anchorOffset, focusNode, focusOffset } = page;
  if (anchorNode === null || !view.dom.contains(anchorNode)) return undefined;
  if (focusNode === null || !view.dom.contains(focusNode)) return undefined;
  const anchor = view.posAtDOM(anchorNode, anchorOffset, 1);
  const head =
    anchorNode === focusNode && anchorOffset === focusOffset
      ? anchor
      : view.posAtDOM(focusNode, focusOffset, 1);
  if (anchor < 0 || head < 0) return undefined;
  const { doc, selection } = view.state;
  if (anchor === selection.anchor && head === selection.head) return undefined;

  if (domObserverOf(view).currentSelection.eq(page)) return undefined;
  if (domObserverOf(view).suppressingSelectionUpdates) return undefined;

  const docView = docViewOf(view);
  const focusAncestors = new Set<Node>();
  for (let scan: Node | null = focusNode; scan !== null; scan = parentOf(scan)) {
    focusAncestors.add(scan);
  }
  let container: Node | null = anchorNode;
  while (container !== null && !focusAncestors.has(container)) container = parentOf(container);
  if (container !== null) {
    const target = container.nodeType === 3 ? container.parentNode : container;
    if (docView.nearestDesc(container)?.ignoreMutation({ type: "selection", target })) {
      return undefined;
    }
  }

  const input = inputStateOf(view);
  const now = Date.now();
  if (
    input.lastFocus > now - FOCUS_RESET_MS &&
    Math.max(input.lastTouch, input.lastClick.time) < now - POINTER_CARET_MS &&
    anchor === head
  ) {
    const $head = doc.resolve(head);
    const inWidget = docView.nearestDesc(focusNode)?.size === 0;
    const bias = selection.head < head && !inWidget ? 1 : -1;
    const read =
      view.someProp("createSelectionBetween", (create) => create(view, $head, $head)) ??
      TextSelection.between($head, $head, bias);
    if (read.eq(Selection.near(doc.resolve(0), 1))) return undefined;
  }
  return { anchor, head };
}

const COMPOSITION_RECHECK_MS = 100;

export async function afterTheComposition(view: EditorView): Promise<void> {
  while (view.composing && !view.isDestroyed) {
    const { promise, resolve } = Promise.withResolvers<void>();
    const ended = (): void => resolve();
    const recheck = setTimeout(ended, COMPOSITION_RECHECK_MS);
    view.dom.addEventListener("compositionend", ended);
    await promise;
    clearTimeout(recheck);
    view.dom.removeEventListener("compositionend", ended);
    await endOfTask();
  }
}

function startOf(doc: ProseMirrorNode, index: number): number {
  return doc.resolve(0).posAtIndex(index);
}

const building = new WeakMap<EditorView, TextBinding>();

export function bindingOfTheBuild(view: EditorView): TextBinding | undefined {
  return building.get(view);
}

export interface ProgressiveBuild {
  adopt(mapping: ProsemirrorMapping): void;
  betweenBatches?: (batchesDone: number) => Promise<void>;
  fragment: Y.XmlFragment;
  live(): void;
  onBatch?: (building: readonly string[]) => (() => void) | undefined;
  schema: Schema;
  view: EditorView;
}

export async function buildTheDocumentInBatches({
  adopt,
  betweenBatches = endOfTask,
  fragment,
  live,
  onBatch,
  schema,
  view,
}: ProgressiveBuild): Promise<void> {
  const ydoc = fragment.doc;
  if (ydoc === null) throw new Error("the document's fragment belongs to no Y.Doc");
  const meta: BindingMetadata = { isOMark: new Map(), mapping: new Map() };
  let built = 0;
  let writing = false;
  const liveWindow = writableWindowOnto(fragment, () => built);

  const convert = (blocks: readonly Block[]): Fragment =>
    ydoc.transact(() => {
      const made = initProseMirrorDoc(windowOnto(fragment, blocks), schema);
      for (const [type, node] of made.mapping) meta.mapping.set(type, node);
      return made.doc.content;
    }, ySyncPluginKey);

  const change = (edit: (tr: Transaction) => void): void => {
    const tr = view.state.tr;
    const kept = view.state.selection;
    edit(tr);
    if (tr.docChanged && kept instanceof TextSelection) {
      const $anchor = tr.doc.resolve(tr.mapping.map(kept.anchor, -1));
      const $head = tr.doc.resolve(tr.mapping.map(kept.head, -1));
      tr.setSelection(TextSelection.between($anchor, $head, -1));
    }
    view.dispatch(
      tr.setMeta("addToHistory", false).setMeta(ySyncPluginKey, { isChangeOrigin: true })
    );
  };

  const place = (content: Fragment, first: boolean): void => {
    change((tr) => {
      tr.setMeta(DOCUMENT_LOAD_META, true);
      if (first) {
        tr.replaceWith(0, tr.doc.content.size, content);
      } else {
        tr.insert(tr.doc.content.size, content);
      }
      tr.setMeta(BUILD_BATCH_META, true);
    });
  };

  const writeTheReadersEdits = (tr: Transaction): void => {
    const { doc } = view.state;
    ydoc.transact((ytr) => {
      ytr.meta.set("addToHistory", tr.getMeta("addToHistory") !== false);
      updateYFragment(ydoc, liveWindow, doc, meta);
    }, ySyncPluginKey);
    meta.mapping.delete(liveWindow);
    built = doc.childCount;
  };

  const dispatch = view.dispatch;
  const installTheWritePath = (): void => {
    view.dispatch = (tr) => {
      if (writing || !tr.docChanged || isTheDocumentsOwn(tr)) {
        dispatch(tr);
        return;
      }
      writing = true;
      try {
        dispatch(tr);
        writeTheReadersEdits(tr);
      } finally {
        writing = false;
      }
    };
  };

  const redraw = (index: number): number => {
    const block = fragment.get(index) as Block | undefined;
    if (block === undefined || index >= view.state.doc.childCount) return 0;
    const drawn = convert([block]).firstChild;
    if (drawn === null) {
      change((tr) => {
        const from = startOf(tr.doc, index);
        tr.delete(from, from + tr.doc.child(index).nodeSize);
      });
      built -= 1;
      return 1;
    }
    change((tr) => {
      const from = startOf(tr.doc, index);
      const current = tr.doc.child(index);
      if (current.type !== drawn.type) {
        tr.replaceWith(from, from + current.nodeSize, drawn);
        return;
      }
      if (!current.sameMarkup(drawn)) tr.setNodeMarkup(from, drawn.type, drawn.attrs, drawn.marks);
      const diff = fragmentDiff(current.content, drawn.content);
      if (diff === null) return;
      const inside = from + 1;
      tr.replace(inside + diff.start, inside + diff.endA, drawn.slice(diff.start, diff.endB));
    });
    return 0;
  };

  const restructure = (delta: Y.YEvent<Y.XmlFragment>["changes"]["delta"]): void => {
    let at = 0;
    for (const op of delta) {
      if (op.retain !== undefined) {
        at += op.retain;
      } else if (op.insert !== undefined) {
        const added = op.insert as Block[];
        if (at < built) {
          const content = convert(added);
          change((tr) => tr.insert(startOf(tr.doc, at), content));
          built += content.childCount;
          at += content.childCount;
        } else {
          at += added.length;
        }
      } else if (op.delete !== undefined) {
        const gone = Math.min(op.delete, Math.max(built - at, 0));
        if (gone === 0) continue;
        change((tr) => {
          const from = startOf(tr.doc, at);
          let to = from;
          for (let which = at; which < at + gone; which += 1) to += tr.doc.child(which).nodeSize;
          tr.delete(from, to);
        });
        built -= gone;
      }
    }
  };

  const applyTheirChange = (
    events: Y.YEvent<Y.AbstractType<unknown>>[],
    transaction: Y.Transaction
  ): void => {
    if (transaction.origin === ySyncPluginKey || view.isDestroyed) return;
    undrawnBlocksChanged(view);
    writing = true;
    try {
      readThePage(view);
      for (const event of events) {
        if (event.target === fragment) {
          restructure((event as Y.YEvent<Y.XmlFragment>).changes.delta);
        }
      }
      const changed = new Set<number>();
      for (const event of events) {
        const [index] = event.path;
        if (typeof index === "number" && index < built) changed.add(index);
      }
      let shift = 0;
      for (const index of [...changed].sort((left, right) => left - right)) {
        shift += redraw(index - shift);
      }
    } finally {
      writing = false;
    }
  };

  let watching = true;
  const stopWatching = (): void => {
    if (!watching) return;
    watching = false;
    fragment.unobserveDeep(applyTheirChange);
    publishUndrawnBlocks(view, null);
    building.delete(view);
    view.dispatch = dispatch;
  };

  publishUndrawnBlocks(
    view,
    () =>
      yXmlFragmentToProsemirrorJSON(
        windowOnto(fragment, fragment.slice(built) as Block[])
      ) as UndrawnNode
  );
  building.set(view, { doc: ydoc, mapping: meta.mapping, type: fragment });
  fragment.observeDeep(applyTheirChange);
  try {
    const placed: Placed[] = [];
    let open = false;
    let batchesDone = 0;
    const batchOfBlocks = (): void => {
      readThePage(view);
      const began = performance.now();
      const batch = fragment.slice(built, built + nextBatch(placed)) as Block[];
      const landed = onBatch?.(idsOf(batch));
      const content = convert(batch);
      built += content.childCount;
      place(content, batchesDone === 0);
      undrawnBlocksChanged(view);
      if (batch.length > 0 && !open) {
        open = true;
        installTheWritePath();
        live();
      }
      landed?.();
      placed.push({ blocks: batch.length, ms: performance.now() - began });
    };
    do {
      if (view.composing && !view.isDestroyed) await afterTheComposition(view);
      if (view.isDestroyed) return;
      batchOfBlocks();
      batchesDone += 1;
      if (built < fragment.length) await betweenBatches(batchesDone);
    } while (built < fragment.length);
    await endOfTask();
    if (view.composing && !view.isDestroyed) await afterTheComposition(view);
    if (view.isDestroyed) return;
    while (built < fragment.length) batchOfBlocks();
    readThePage(view);
    stopWatching();
    adopt(meta.mapping);
  } finally {
    stopWatching();
  }
}
