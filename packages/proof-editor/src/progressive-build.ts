/**
 * Building a document's editor a batch of blocks at a time, in front of the reader, so that no
 * one task of the build freezes the page and the blocks it has built are a document they can
 * read and write before the rest of it arrives.
 *
 * What the one task was. `collabService.connect()` installs y-prosemirror's sync plugin, whose
 * plugin view calls `ProsemirrorBinding._forceRerender()`
 * (`y-prosemirror/src/plugins/sync-plugin.js`): it maps the whole `Y.XmlFragment` through
 * `createNodeFromYElement`, replaces the editor's whole document with the result, and
 * ProseMirror builds every node view of it - all in one continuous call. On a phone at 4x CPU
 * throttling that was 1,600 ms for an 81,294-character document and 4,800 ms for a
 * 406,319-character one, against a target of 500 ms. The trace has no seam to yield at: the
 * work is prosemirror-model, native DOM and prosemirror-view, with almost no layout in it.
 *
 * Why the binding can be fed instead. `ySyncPlugin` takes a prebuilt `mapping`, and skips
 * `_forceRerender` entirely when it is given one (`sync-plugin.js`: `if (mapping == null)`).
 * That option exists for `initProseMirrorDoc` (`y-prosemirror/src/lib.js`), the helper that
 * builds a document and its mapping from a fragment before the editor is created, so that the
 * binding adopts a document already standing rather than drawing one. This module is that
 * helper run in batches: `initProseMirrorDoc` reads the fragment through `toArray()` alone, so
 * a window onto the fragment that answers `toArray()` with a slice of its blocks converts just
 * those blocks, and the mappings of the batches are one mapping for the binding to adopt. Each
 * batch's nodes go into the editor in a transaction of their own, so ProseMirror builds that
 * batch's node views and no more, and each batch is its own task.
 *
 * Why the reader is given each batch. A build hidden until its last batch makes the reader wait
 * eight to thirteen seconds after they asked for a large document before they can read or edit
 * any of it. So the editor's root is shown in the task its first batch lands in, an optional
 * `onBatch` hook lets a host that draws the document itself take its own copies of those blocks
 * off the page in that same task, and from that moment the blocks on the screen are the editor's
 * own: a reader can type in them, split one, join two or paste across several, and every one of
 * those edits reaches the Yjs document before the last batch lands.
 *
 * How an edit reaches the Yjs document before the binding exists. The sync plugin is not
 * installed while the batches run, so there is no binding to write through. The batches build
 * each block against its own element of the real fragment, so the editor's document is the
 * fragment's first `built` blocks, in order, and y-prosemirror's own `updateYFragment` - marked
 * `@private @unstable`, which is why `package.json` pins the version exactly and
 * `tests/progressive-build.test.ts` covers every shape of edit through it - writes the
 * difference between a ProseMirror node and a `Y.XmlFragment`. It is given a window onto the
 * blocks already built: `toArray()` answers the fragment's first `built` children, read at the
 * moment of the write, and `insert` and `delete` pass through to the real fragment at the same
 * index, because that window is a prefix of it. The window may not hold the writes itself - a
 * Yjs insert through an `Object.create` view makes the view the inserted item's parent
 * (`Item.js`), and encoding the update then throws in `findRootTypeKey` (`ID.js`) - and the
 * indices may not be remembered, because another person's insert shifts them while the build
 * runs, which is why they are read from the fragment at write time. No element of a block the
 * batches have not built yet is read or removed: the window ends at `built`.
 *
 * What the batches are not allowed to change. Every block ends in the real DOM, so this is
 * neither a virtual DOM nor a virtualized list. Each batch carries `ySyncPluginKey`'s
 * `isChangeOrigin` exactly as `_forceRerender`'s own transaction does, so every plugin that
 * tells a remote change from a reader's - the block-id stamp (`./editor/schema/block-ids.ts`)
 * and the ask content rule (`./ask-content.ts`) - reads the build as what it is, none of it is
 * undoable, and none of it is written back to the Yjs document. Each batch also carries
 * `DOCUMENT_LOAD_META`, as `loadDocument` (`./document-load.ts`) marks the
 * transaction of `setMarkdown` and `setDocumentJSON`, because the build is a
 * load of the document and not an edit of it: neither prosemirror-tables'
 * `fixTables` (`./table-editing.ts`) nor `./table-repair.ts` repairs a table
 * it brings. So a table with a header row alone keeps its empty body row, as every other reader
 * reads it, or no body row where the room holds none, the shape `relaxTableContentCheck` admits,
 * and the binding, which writes any difference between the editor and the fragment at its first
 * transaction after it adopts, finds no repair to write. Each batch carries `BUILD_BATCH_META`
 * too, since `isChangeOrigin` alone does not tell it from another person's change, so a fold the
 * reader makes while the batches run (`./outliner-folds.ts`) stays closed as the rest of the
 * document arrives. A change another person makes while the batches run is applied to the editor
 * in the task it arrives in, for the block it touched, with the reader's cursor kept, so their
 * next keystroke neither writes over it nor writes at a stale index.
 */
import type {
  Fragment,
  Node as ProseMirrorNode,
  ResolvedPos,
  Schema,
} from "@milkdown/kit/prose/model";
import { Selection, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { initProseMirrorDoc, updateYFragment, ySyncPluginKey } from "y-prosemirror";
import type * as Y from "yjs";

import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { fragmentDiff } from "./fragment-diff";
import { DOCUMENT_LOAD_META } from "./table-editing";

/** What `ySyncPlugin` adopts, and what `initProseMirrorDoc` answers: each Yjs type of the
 *  document against the ProseMirror node, or run of nodes, built from it. y-prosemirror names
 *  this `ProsemirrorMapping` but exports the name from no entry point of its own. The key is
 *  its own `Y.AbstractType<any>`: a document's mapping holds every kind of Yjs type at once,
 *  and `AbstractType` is invariant in the event it emits, so no narrower type names them all. */
// biome-ignore lint/suspicious/noExplicitAny: y-prosemirror's own key type, for the reason above.
export type ProsemirrorMapping = Map<Y.AbstractType<any>, ProseMirrorNode | ProseMirrorNode[]>;

/** What y-prosemirror carries between the calls that read and write one document: the mapping,
 *  and its cache of which mark types may overlap. `BindingMetadata` is the name in
 *  `sync-plugin.js`, which the package exports from no entry point either, so `updateYFragment`
 *  takes this shape structurally. */
interface BindingMetadata {
  // biome-ignore lint/suspicious/noExplicitAny: y-prosemirror's own value type for this cache.
  isOMark: Map<any, boolean>;
  mapping: ProsemirrorMapping;
}

/** A top-level child of the document's fragment: one block of the document. */
type Block = Y.XmlElement | Y.XmlText | Y.XmlHook;

/** What one batch aims to cost. Well under the 500 ms a reader feels as a freeze, so that a
 *  batch whose blocks turn out four times heavier than the batch that sized it is still inside
 *  the target. */
const BATCH_BUDGET_MS = 120;

/** How many blocks the first batch converts, before any batch has been timed. Small enough that
 *  a page of heavy blocks - a wide table, a long code block - cannot overrun on the first try,
 *  and more than a phone's screen holds, so the first batch is a screenful to read. */
const FIRST_BATCH_BLOCKS = 8;

/** The most blocks one batch converts, however cheap the last one was. A batch far larger than
 *  the budget's estimate is the one that overruns when the blocks stop being alike. */
const MAX_BATCH_BLOCKS = 512;

/** The most a batch may grow over the one before it, so one unusually cheap batch - a run of
 *  empty paragraphs - cannot size the next one off a number that says nothing. */
const MAX_BATCH_GROWTH = 4;

/**
 * A read-only window onto `fragment` that holds `blocks` and nothing else.
 *
 * `initProseMirrorDoc` reads the fragment it converts through `toArray()` and nothing else
 * (`y-prosemirror/src/lib.js`), and converts each block through the block itself, so a window
 * whose `toArray()` answers a slice converts that slice of the real fragment - the real blocks,
 * whose types are the keys the binding's mapping needs. Everything else about the window is the
 * fragment's own, through the prototype chain.
 */
function windowOnto(fragment: Y.XmlFragment, blocks: readonly Block[]): Y.XmlFragment {
  const window: Y.XmlFragment = Object.create(fragment);
  window.toArray = () => [...blocks];
  return window;
}

/**
 * A window onto the blocks of `fragment` that the batches have already built - its first
 * `built()` children - which `updateYFragment` may write through.
 *
 * `toArray()` is read at the moment of the write rather than remembered, because another
 * person's insert or delete moves those blocks while the build runs. `insert` and `delete` are
 * the real fragment's, at the same index, since the window is a prefix of it: a Yjs insert
 * through the window itself would make the window the inserted item's parent (`Item.js`) and
 * encoding the update would then throw in `findRootTypeKey` (`ID.js`), and a delete through it
 * would write the new length onto the window rather than onto the fragment. Everything
 * `updateYFragment` reads - `get`, `slice`, the document, the item - is the fragment's own
 * through the prototype chain, and reaches no block past `built()`, because the only indices it
 * is given come from `toArray()`.
 */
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

/** The ids of `blocks`, as `data-block-id` spells them in the DOM: handed to `onBatch` so a host
 *  that draws the document itself can take its own copies of this batch's blocks off the page.
 *  Every identified block carries the document's own id here. */
function idsOf(blocks: readonly Block[]): string[] {
  const ids: string[] = [];
  for (const block of blocks) {
    const id = "getAttribute" in block ? block.getAttribute(BLOCK_ID_ATTR) : undefined;
    if (typeof id === "string" && id !== "") ids.push(id);
  }
  return ids;
}

/** How many blocks the next batch takes, from how long `blocks` of them cost. */
function nextBatch(blocks: number, costMs: number): number {
  const scaled = costMs <= 0 ? blocks * MAX_BATCH_GROWTH : (blocks * BATCH_BUDGET_MS) / costMs;
  return Math.max(1, Math.min(Math.round(scaled), blocks * MAX_BATCH_GROWTH, MAX_BATCH_BLOCKS));
}

/**
 * The end of this task, so what runs next is a task of its own and the browser has the thread
 * back in between: each batch of the build, the binding's adoption after the last of them, and
 * the host's continuation after that, which runs when `createProofEditor` resolves (`./lib.ts`'s
 * `bind`, what `constructProofEditor` answers).
 *
 * A **timer**, so the continuation queues behind everything the page is already waiting on,
 * which is the whole point of handing the thread back. Two other ways were measured in a 2-CPU
 * gVisor pod, Playwright's iPhone profile at 4x CPU throttling, over a 406,319-character document
 * in Dispatch, and each of them starves the page:
 *
 * - `scheduler.yield()` stood here. The browser serves its continuation ahead of every posted
 *   task, so for as long as a build lasted nothing else on the page ran at all: no socket
 *   message, so another person's edit and a reconnect waited; no fetch callback; no timer, so
 *   React, whose scheduler posts one, drew nothing. A `page.evaluate` poll was answered twice
 *   and then not again for 209 s, while the page's own animation frames kept running
 *   throughout.
 * - `scheduler.postTask()` at its default `user-visible` priority lets a socket message
 *   through - the worst one waited 7 ms across a build - and still starves the page's own
 *   clock: Chromium runs a web-scheduling task of that priority ahead of a timer, and the
 *   worst timer handed to the browser during a build waited 19,945 ms.
 *
 * A timer is the one hand-back behind both. Its cost is the 4 ms a nested timer is clamped
 * to, which over the hundred-odd batches of that document is a tenth of a second. What a batch
 * waits for in that time is the page's own work.
 */
export function endOfTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

/** Whether `tr` is one of this module's own writes into the editor, or the binding's: a
 *  transaction marked as `_forceRerender`'s own is, which no plugin and nothing here reads as a
 *  reader's edit. */
export function isTheDocumentsOwn(tr: Transaction): boolean {
  const meta = tr.getMeta(ySyncPluginKey) as { isChangeOrigin?: boolean } | undefined;
  return meta?.isChangeOrigin === true;
}

/** The meta `place` sets, as `true`, on each batch it puts in the editor: the first replaces the
 *  empty document Milkdown created, and each one after it appends the document's next blocks
 *  after the last one built, which moves no position before them. A batch is the document's own
 *  blocks arriving, and no reader's change; `ySyncPluginKey`'s `isChangeOrigin`, which it carries
 *  too, also marks another person's change drawn while the batches run (`redraw`,
 *  `restructure`). */
export const BUILD_BATCH_META = "proof-editor:build-batch";

/** The members of `prosemirror-view`'s `DOMObserver` that `readThePage`, `aDOMChangeIsInFlight`,
 *  `pageSelectionProseMirrorWouldTake` and the folds' drawing of a whole-document selection
 *  (`./outliner-folds`) use. */
interface DOMObserver {
  /** The DOM changes the observer has taken off its `MutationObserver` and not read yet. */
  readonly queue: readonly unknown[];
  /** Whether the observer suppresses its reads of the page's selection for now
   *  (`suppressSelectionUpdates`): `flush` then takes no selection off the page. */
  readonly suppressingSelectionUpdates: boolean;
  /** Reads those changes, the ones its `MutationObserver` holds and has not delivered yet, and
   *  the page's selection where the editor has not read it yet, and dispatches what it finds. */
  flush(): void;
  /** Reads now what its timer would read in 20 ms (`flushSoon`), which `flush` alone waits for;
   *  with `always`, reads the page even when no such read waits (`patches/prosemirror-view`). */
  forceFlush(always?: boolean): void;
  /** Stops and starts its listening to the page's selection, as ProseMirror's own drawing of
   *  the selection does around each write of it. */
  disconnectSelection(): void;
  connectSelection(): void;
  /** Takes the page's selection now as the one the view drew, so the observer reads no change
   *  of the selection from it. */
  setCurSelection(): void;
  /** The page's selection as the observer last took it, as the view drew it or as it read it:
   *  `flush` reads the page's selection only where it is not this one (`eq`). */
  readonly currentSelection: {
    eq(selection: {
      readonly anchorNode: Node | null;
      readonly anchorOffset: number;
      readonly focusNode: Node | null;
      readonly focusOffset: number;
    }): boolean;
  };
}

/** `view`'s DOM observer: ProseMirror's own reader of the page, which reads each DOM change and
 *  each move of the selection the browser reports, and dispatches what it finds. `EditorView`
 *  keeps it in a `domObserver` field its declarations leave out, and prosemirror-view exports
 *  neither the class nor a type for it, so it is read through a cast to the members used here. */
export function domObserverOf(view: EditorView): DOMObserver {
  const observed = view as unknown as { domObserver: DOMObserver };
  return observed.domObserver;
}

/** The members of `prosemirror-view`'s `InputState`, its record of the reader's acts on the
 *  editable, that `pageSelectionProseMirrorWouldTake` reads. */
interface InputState {
  /** When the editable last took the focus (`handlers.focus`), by `Date.now()`. */
  readonly lastFocus: number;
  /** When the reader last touched the editable (`handlers.touchstart`, `handlers.touchmove`),
   *  by `Date.now()`. */
  readonly lastTouch: number;
  /** The reader's last press of a mouse button on the editable (`handlers.mousedown`), by
   *  `Date.now()`. */
  readonly lastClick: { readonly time: number };
}

/** `view`'s `InputState`. `EditorView` keeps it in an `input` field its declarations leave out,
 *  and prosemirror-view exports no type for it, so it is read as `domObserverOf` reads the DOM
 *  observer. */
function inputStateOf(view: EditorView): InputState {
  const observed = view as unknown as { input: InputState };
  return observed.input;
}

/** The members of `prosemirror-view`'s `ViewDesc` - its record of what it drew for one node, mark
 *  or widget - that `pageSelectionProseMirrorWouldTake` reads. */
interface ViewDesc {
  /** The size the desc takes in the document: 0 for a widget. */
  readonly size: number;
  /** Whether ProseMirror leaves `mutation` unread. For a move of the selection (`type:
   *  "selection"`), a node view's own `ignoreMutation` answers where it has one, and a widget's
   *  `ignoreSelection`. */
  ignoreMutation(mutation: { readonly type: "selection"; readonly target: Node | null }): boolean;
}

/** The members of `prosemirror-view`'s `docView` - the view desc of the whole document - that
 *  `pageSelectionProseMirrorWouldTake` and `aDOMChangeIsInFlight` read. */
interface DocView {
  /** The desc that drew `dom`, or else the one that drew its nearest ancestor that has one. */
  nearestDesc(dom: Node): ViewDesc | undefined;
  /** 0 (`NOT_DIRTY`) while the document view draws the editor's document. Two acts raise it,
   *  and the redraw that follows lowers it: `DOMObserver.flush` marking the range a DOM change
   *  touched (`markDirty`), and the end of a composition marking the nodes around it
   *  (`clearComposition`, `markParentsDirty`). */
  readonly dirty: number;
}

/** `view`'s `docView`, which `EditorView` keeps in a field its declarations leave out, read as
 *  `domObserverOf` reads the DOM observer. */
function docViewOf(view: EditorView): DocView {
  const observed = view as unknown as { docView: DocView };
  return observed.docView;
}

/** `node`'s parent as `prosemirror-view` walks the DOM (its `parentNode`): the slot `node` is
 *  assigned to where it has one, and a shadow root's host in the root's place. */
function parentOf(node: Node): Node | null {
  const parent = (node as Partial<Slottable>).assignedSlot ?? node.parentNode;
  return parent?.nodeType === 11 ? ((parent as ShadowRoot).host ?? null) : parent;
}

/**
 * Has ProseMirror read what the page holds that it has not read yet, so that the write of the
 * build's own that follows is made over what the reader did. Each of the four writes calls this
 * once, right before it: each batch, another person's change, the binding's adoption, and the
 * peer cursors' install (`./lib.ts`'s `installCollabCursorsWhenReady`).
 *
 * What the page may hold unread. A key the browser moves the caret with - End, Home, an arrow -
 * and a click move the page's selection at once, and ProseMirror reads the move only when the
 * browser reports it, with a `selectionchange` a task later (`prosemirror-view`'s
 * `DOMObserver.onSelectionChange`). A character the browser puts in is in the DOM before
 * ProseMirror's `MutationObserver` delivers the change, a microtask after it. A write made in
 * between carries the editor's selection from before the act, and a write that redraws the
 * editor has ProseMirror write that selection over the page's (`selectionToDOM`, from
 * `EditorView.updateState`): the caret move is lost, and the page's caret goes back in front of
 * the character, where the reader's next key goes in, while ProseMirror reads the character
 * 20 ms later (`DOMObserver.stop`). The DOM observer's `flush` reads both now, as their reports
 * would have - the change the `MutationObserver` still holds, which it takes with
 * `takeRecords`, and the move - and dispatches what it finds: the move in a transaction that
 * changes no document, the character as the reader's edit it is.
 *
 * In an editable view, the page is not read while a DOM change waits in the observer's `queue`,
 * which ProseMirror leaves there for a timer of its own: when it stops observing before its
 * `MutationObserver` has delivered a change (`DOMObserver.stop`), and when it puts a read off on
 * purpose (`flushSoon`). ProseMirror reads that queued change in a task of its own, as it would
 * without this read, while the write carries the selection the editor holds. Nor is it read while
 * ProseMirror applies a DOM change: `flush` empties the queue, marks the range the change touched
 * in the document view and only then hands the change to `handleDOMChange`, so code that runs in
 * that call, such as an input rule's dispatch, finds the queue empty while the page holds text
 * the document does not. Inside `applyTheirChange` what this read finds is a caret move the
 * browser has not reported yet, and nothing else: another person's change arrives in a task of
 * its own, and by then ProseMirror's `MutationObserver` has delivered each DOM change the reader
 * made, at the end of the task that made it.
 *
 * A read-only view's `flush` reads no DOM change (`view.editable` guards that read), so there the
 * read does not wait for one: `forceFlush` ends a pending 20 ms read, and `flush` empties the
 * queue and reads the page's selection where both its ends lie in the view.
 */
export function readThePage(view: EditorView): void {
  const observer = domObserverOf(view);
  if (!view.editable) {
    observer.forceFlush(true);
    return;
  }
  if (!aDOMChangeIsInFlight(view)) observer.flush();
}

/** Whether a DOM change is in flight in `view`: waiting unread in its DOM observer's `queue`,
 *  where ProseMirror leaves it for a timer of its own (`readThePage` says when), or being applied,
 *  from the moment `flush` takes it off the queue and marks the range it touched in the document
 *  view (`markDirty`) until the redraw that follows. Meanwhile the page holds text the editor's
 *  document does not, so in an editable view neither the page nor a position on it is read. The
 *  end of a composition marks the document view too (`clearComposition`), so this also answers
 *  true from then until that redraw. A read-only view reads no DOM change, so for it neither
 *  `canReadTheCaret` nor `readThePage` asks this. */
function aDOMChangeIsInFlight(view: EditorView): boolean {
  if (domObserverOf(view).queue.length > 0) return true;
  return !view.isDestroyed && docViewOf(view).dirty !== 0;
}

/**
 * Whether a plugin may read the reader's caret off the page into `view` now, with `readThePage`
 * or by reading the page's selection itself.
 *
 * Only while `view` is not destroyed, and no composition is in progress: a transaction
 * dispatched during a composition writes its selection under text the input method still holds,
 * and the composition does not end as it would with no write between (`afterTheComposition`).
 *
 * An editable view holds the reader's caret on the page only while it has the focus, and
 * ProseMirror writes no selection to an unfocused editable view (`editorOwnsSelection`); a read
 * while a DOM change is in flight, waiting in ProseMirror's DOM observer or being applied
 * (`aDOMChangeIsInFlight`), would read a position on page text the document does not hold. A
 * read-only view is different: ProseMirror reads its selection without focus
 * (`hasFocusAndSelection`) and writes it over the page's whenever the focus stands on an ancestor
 * of the view (`editorOwnsSelection`), and its `flush` takes no DOM change, so `readThePage`
 * drains its queue itself.
 */
export function canReadTheCaret(view: EditorView): boolean {
  if (view.isDestroyed || view.composing) return false;
  // ProseMirror reads a read-only view's selection without focus (`hasFocusAndSelection`) and
  // writes it over the page's unfocused too (`editorOwnsSelection`).
  if (!view.editable) return true;
  return view.hasFocus() && !aDOMChangeIsInFlight(view);
}

/**
 * The page's selection where a plugin may read it now (`canReadTheCaret`) and ProseMirror would
 * take it (`pageSelectionProseMirrorWouldTake`), for the plugins that act on a caret ProseMirror
 * has not read: `./caret-before-enter.ts`, `./caret-on-focus.ts`,
 * `./caret-through-their-changes.ts` and `./caret-through-redraws.ts`. Undefined where the page
 * shows no such selection; null where a plugin may not read the caret now, or where the read
 * threw. `pageSelectionProseMirrorWouldTake` calls the `createSelectionBetween` props, which run
 * other plugins' code; prosemirror-gapcursor's throws on a node whose content its type's rule
 * refuses (`contentMatchAt`), which the editor keeps (`relaxTableContentCheck` in
 * `./table-repair.ts`, `relaxAskContentCheck` in `./ask-content.ts`). On a throw this warns,
 * naming `plugin`, and its caller leaves the caret to ProseMirror.
 */
export function readTheUnreadCaret(
  view: EditorView,
  plugin: string
): { anchor: number; head: number } | undefined | null {
  if (!canReadTheCaret(view)) return null;
  try {
    return pageSelectionProseMirrorWouldTake(view);
  } catch (error) {
    console.warn(`${plugin}: could not read the page's selection`, error);
    return null;
  }
}

/** The selection that prosemirror-view's own `selectionBetween`, which it does not export, makes
 *  of two positions read off the page: the one the `createSelectionBetween` props answer, else a
 *  text selection. The props run other plugins' code, which may throw. */
export function selectionBetween(
  view: EditorView,
  $anchor: ResolvedPos,
  $head: ResolvedPos,
  bias?: number
): Selection {
  return (
    view.someProp("createSelectionBetween", (create) => create(view, $anchor, $head)) ??
    TextSelection.between($anchor, $head, bias)
  );
}

/** How long after the editable takes the focus ProseMirror reads a caret at the document's start
 *  as the browser's, put there for the focus (`DOMObserver.flush`). */
const FOCUS_RESET_MS = 200;

/** How long after a click or a touch on the editable ProseMirror reads a caret at the document's
 *  start as the reader's own, put there by that act (`DOMObserver.flush`). */
const POINTER_CARET_MS = 300;

/**
 * The page's selection, its two ends as positions of `view`'s document, where ProseMirror has not
 * read it and would take it as the editor's if it read the page now (`readThePage`) and found no
 * DOM change with it; else undefined. It reads what prosemirror-view's `DOMObserver.flush` reads
 * to decide, and writes nothing, so a plugin that acts on the page's selection before ProseMirror
 * has read it (`./caret-through-their-changes.ts`, `./caret-before-enter.ts`,
 * `./caret-on-focus.ts`, `./caret-through-redraws.ts`) leaves alone each selection ProseMirror
 * leaves alone. Each of those plugins reads it through `readTheUnreadCaret`, which asks
 * `canReadTheCaret` first.
 *
 * The read. Undefined where the view is destroyed, or the page holds no selection with both ends
 * in the editable: ProseMirror then reads none, and a selection elsewhere on the page names no
 * position of the document. Each end is read with the bias ProseMirror's own reading of the page
 * uses (`selectionFromDOM`), so a selection ProseMirror has read compares equal to the one it
 * holds, and a caret's one point is read once, as there. Undefined where an end maps to no
 * position (-1), which ends that reading too, so a caller may resolve both ends. And undefined
 * where the ends are those of `view.state.selection`: ProseMirror has read that selection, and
 * the one it holds is kept, with the kind of selection it is (a node selection, say), which a
 * text selection between the same positions is not.
 *
 * The refusals of `flush`. Undefined where `flush` would leave the page's selection unread, or
 * write the editor's own selection back over it:
 *
 * - Where the page's selection is the one the DOM observer last took (`currentSelection`): the
 *   one the view drew or already read, which `flush` does not read again. A view draws a
 *   selection whose ends are not its positions, as the folds draw a whole-document selection
 *   between the first and the last words (`./outliner-folds`), so the positions alone do not
 *   say that it has read it.
 * - While the DOM observer suppresses its reads of the page's selection
 *   (`suppressingSelectionUpdates`): `flush` then takes no selection off the page, and
 *   `onSelectionChange` answers a reported move by writing the editor's selection back to the
 *   page. `readDOMChange` suppresses them for 50 ms on Android Chrome after it answers a DOM change
 *   that looks like Backspace by calling the `handleKeyDown` props with Backspace.
 * - Where a node view ignores the selection: where the desc nearest the DOM node holding both
 *   ends answers `ignoreMutation` true for a move of the selection there, as a node view does for
 *   a selection inside its own DOM (`ignoreSelectionChange`). That walk is made here again because
 *   `ignoreSelectionChange` itself records the selection as read (`setCurSelection`).
 * - Where the browser looks to have put the caret at the document's start as the editable took
 *   the focus: a caret ProseMirror reads as `Selection.near` the document's start, within
 *   `FOCUS_RESET_MS` of a focus and not within `POINTER_CARET_MS` of a click or a touch, which
 *   `flush` answers by writing the editor's own selection back over the page's. The caret is read
 *   as `selectionFromDOM` reads one, with its bias and through the `createSelectionBetween`
 *   props, but as a text caret on a selectable leaf too, which it reads as a node selection: that
 *   is the document's start only where the document opens with such a leaf. Those props are
 *   other plugins' code, and this lets a throw from one through to its caller
 *   (`readTheUnreadCaret` catches it).
 */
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
    const read = selectionBetween(view, $head, $head, bias);
    if (read.eq(Selection.near(doc.resolve(0), 1))) return undefined;
  }
  return { anchor, head };
}

/** How long `afterTheComposition` waits for a `compositionend` before it reads `composing`
 *  again. ProseMirror also ends a composition with no such event - on Android after 5 s without
 *  input (`timeoutComposition`), and where a transaction brings stored marks
 *  (`clearComposition`) - and a view destroyed while the reader composes hears no more of it,
 *  so the wait reads both again at this pace rather than wait on an event that may not come. */
const COMPOSITION_RECHECK_MS = 100;

/**
 * Resolves once `view` holds no composition - the text an input method puts together, which
 * the reader has not finished - or is destroyed: at once where it holds none, and otherwise in
 * the task after the composition ends, since ProseMirror reads the composed text in its own
 * `compositionend` handler or a microtask after it (`prosemirror-view`'s `editHandlers`). It
 * reads `composing` again before it resolves, so a write that follows it in the same task finds
 * the reader composing nothing.
 *
 * Three of the four writes wait for this first: each batch, the binding's adoption, and the
 * peer cursors' install. A write that redraws the editor or writes its selection to the page is
 * made under text the input method still holds, and the composition the reader is in the middle
 * of does not end as it would with no write between. Another person's change
 * (`applyTheirChange`) is the one write that does not wait for a composition: it reaches the
 * editor in the same task it arrives in, before any local write, so the reader's next edit
 * neither writes over it nor writes at a stale index.
 */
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

/** Where the editor's top-level block `index` starts. */
function startOf(doc: ProseMirrorNode, index: number): number {
  return doc.resolve(0).posAtIndex(index);
}

export interface ProgressiveBuild {
  /**
   * Hands the mapping the batches made to `ySyncPlugin`
   * (`collabService.mergeOptions({ ySyncOpts: { mapping } })`, then `connect()`), in a task of
   * its own after the last batch's.
   *
   * The binding adopts in this call rather than after this function resolves, because the live
   * write path above has to end in the same task the binding begins in: an edit that arrived
   * between them would be in neither. Not called at all for a view destroyed while the batches
   * ran, which belongs to nothing and must not be connected.
   */
  adopt(mapping: ProsemirrorMapping): void;
  /**
   * What the build awaits between two batches, called with how many batches it has placed so
   * far, and no batch is placed until what it answers settles: `endOfTask` unless the host
   * passes its own. The task between the last batch and the adoption is the build's own, and
   * never this.
   */
  betweenBatches?: (batchesDone: number) => Promise<void>;
  /** The document's own fragment, the one the binding will adopt. */
  fragment: Y.XmlFragment;
  /**
   * The editor is the reader's from here: its first batch's blocks are in it, its root is to be
   * shown, and an edit in those blocks reaches the Yjs document. Called once, in the task that
   * first batch lands in, and not at all for a document of no blocks, which has nothing to show
   * and nothing to write.
   */
  live(): void;
  /**
   * Optional hook that hands a host each batch as it lands, so a host that draws the document
   * itself can let its own draw give way block by block: called in the batch's own task with the
   * ids of the blocks it is about to build, and what it answers is called in that same task once
   * they are in the editor and `live` has shown its root. Nothing is painted between the two, so
   * no frame holds one of those blocks twice and none holds it nowhere - and a host whose answer
   * tells the rest of its page that the editor has arrived says so after the batch rather than
   * before it.
   */
  onBatch?: (building: readonly string[]) => (() => void) | undefined;
  schema: Schema;
  view: EditorView;
}

/**
 * Builds `view`'s document from `fragment` a batch of blocks at a time, showing each batch to
 * the reader as it lands and writing their edits in it back to `fragment`, and has `adopt` hand
 * the binding the mapping those batches made. Every block of the fragment is in the editor's
 * document, and in the real DOM, when this resolves.
 *
 * Each batch and the adoption are made over what the reader did on the page that ProseMirror has
 * not read yet (`readThePage`), and none of them while the reader composes
 * (`afterTheComposition`), so a caret move, a key, a click or a composition during the build
 * ends as it would with no batch between.
 *
 * The last batch, the adoption, the peer cursors and the host's continuation (which runs when
 * `createProofEditor` resolves) are four tasks, not one: together they were 1,370 ms on a phone
 * at 4x CPU throttling, over the 500 ms a reader feels as a freeze. The task between the last
 * batch and the adoption is this function's; the two after it are `bind`'s (`./lib.ts`, what
 * `constructProofEditor` answers), which installs the peer cursors a task after the adoption and
 * answers its handle a task after that, so the host's continuation joins neither.
 */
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
  /** How many of the fragment's leading blocks are in the editor, in order: the editor's
   *  document is those blocks and nothing else, which is what makes the window below a prefix
   *  of the fragment and its indices the fragment's own. */
  let built = 0;
  /** Whether a write of this module's own is running - the reader's edit going through the
   *  window, or another person's change going into the editor - so the transactions it causes
   *  are not read as the reader's and written through the window. */
  let writing = false;
  const liveWindow = writableWindowOnto(fragment, () => built);

  /** Converts `blocks`, adds what it learned to the mapping, and answers the nodes it built.
   *  The batches' blocks are disjoint; a block converted again on purpose - one another person
   *  changed - replaces the stale entries with its own. */
  const convert = (blocks: readonly Block[]): Fragment =>
    ydoc.transact(() => {
      // Match native repairs: ySyncPluginKey origin without addToHistory metadata.
      const made = initProseMirrorDoc(windowOnto(fragment, blocks), schema);
      for (const [type, node] of made.mapping) meta.mapping.set(type, node);
      return made.doc.content;
    }, ySyncPluginKey);

  /**
   * Puts a change of the document's own in the editor: never undoable, marked as
   * `_forceRerender`'s own transaction is, so no plugin reads it as a reader's edit and
   * nothing writes it back to the Yjs document it came from, with the reader's selection kept
   * exactly where they left it. Its caller reads the page first (`readThePage`).
   *
   * Why the selection is carried by hand. A transaction maps the selection through its own
   * steps with a forward bias (`Transaction.selection`, `StepMap.map` with `assoc` 1), which
   * is right for a person's own typing - the caret follows what they just wrote - and wrong
   * for every write this module makes, because none of them is theirs: content put in at the
   * caret is the rest of their own document arriving, and it belongs after them. Under the
   * forward bias the first batch left the editor's selection at the end of the batch rather
   * than at the document's start, each batch after it carried a caret standing at the end of
   * the built run to the end of the blocks just appended, and ProseMirror wrote that
   * selection over the reader's own caret the moment it changed (`selectionToDOM`, run from
   * `EditorView.updateState`). The reader's next keystroke then landed against a caret they
   * had not put there: typed into the block the build had just finished instead of the one
   * they had clicked in, or one character behind their own word, which the editor then wrote
   * to the Yjs document and the server kept.
   *
   * A caret and a selected range are carried this way; a node selection is left to the
   * transaction's own mapping, which keeps it a node selection.
   */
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

  /** Puts `content` in the editor, marked as a batch (`BUILD_BATCH_META`): the first batch
   *  replaces the empty document Milkdown created, and every batch after it is appended at the
   *  end. */
  const place = (content: Fragment, first: boolean): void => {
    change((tr) => {
      // A batch is a load, not an edit, so it repairs no table (./table-editing.ts).
      tr.setMeta(DOCUMENT_LOAD_META, true);
      if (first) {
        tr.replaceWith(0, tr.doc.content.size, content);
      } else {
        tr.insert(tr.doc.content.size, content);
      }
      tr.setMeta(BUILD_BATCH_META, true);
    });
  };

  /** Writes the reader's edits in the built blocks into the fragment, through the window onto
   *  those blocks. The editor's document is that prefix, so what `updateYFragment` reads as the
   *  fragment's children are the blocks the batches built and what it writes lands at their
   *  real indices; the fragment itself is left out of the mapping the binding will adopt, since
   *  the window is not the type that binding draws.
   *
   *  The write carries `tr`'s own `addToHistory` as the Yjs transaction's meta, as
   *  y-prosemirror's typed path does (`sync-plugin.js`, the plugin view's `update`); the
   *  `transact` inside `updateYFragment` joins this one, so meta and origin are one transaction.
   *  The pending-edit store (`./pending-sync.ts`) and y-prosemirror's undo manager read that
   *  meta: without it a reader's edit made during the build reads as the editor's repair, and
   *  the pending store does not keep it. */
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
  /** Reads every transaction the editor applies, and writes the reader's own through the window
   *  in the task they made it. The write path has to end in the task the binding starts in
   *  (`adopt`), and wrapping `dispatch` ends it there: `stopWatching` puts the view's own
   *  `dispatch` back just before the adoption. A plugin added here would not end there, since
   *  `adopt` (`./lib.ts`'s `bind`) carries every plugin on the view that `prosePluginsCtx`
   *  lacks into the binding's plugin set, and it would go on writing through the window beside
   *  the binding. */
  const installTheWritePath = (): void => {
    view.dispatch = (tr) => {
      if (writing || !tr.docChanged || isTheDocumentsOwn(tr)) {
        dispatch(tr);
        return;
      }
      writing = true;
      try {
        // Include appended marks and nested derived writes in the initiating edit's diff.
        // A heading-ID view update must not write the typed text first as non-history.
        dispatch(tr);
        writeTheReadersEdits(tr);
      } finally {
        writing = false;
      }
    };
  };

  /**
   * Draws the block at `index` again, for a block another person changed, and answers how many
   * blocks the editor lost by it: one for a block the schema refuses, none otherwise.
   *
   * What goes into the editor is the smallest range of that block that differs (`fragmentDiff`,
   * over ProseMirror's own `Fragment.findDiffStart` and `findDiffEnd`), never the whole block, so
   * the reader's cursor is carried over that range by `change`: a caret after another
   * person's insert moves along with their words, and one before it, or standing exactly
   * where they began writing, does not move at all. A block whose node type has changed under
   * them is the one case with nothing to map through, and it is replaced whole.
   *
   * That range goes in as an open `Slice` of the drawn block, which is what ProseMirror's own
   * comparison of two documents puts in (`prosemirror-view`'s `readDOMChange`), and never as
   * the fragment `Fragment.cut` answers. A block whose content is blocks - a list item, a
   * quote, a table cell, a typed block holding paragraphs - differs at a position inside one
   * of its own children, and `cut` keeps every ancestor of a cut that ends inside a child: the
   * cut of a list at a position two levels down is `list_item(paragraph("X"))`, and a closed
   * fragment of blocks put at a position inside a text node is fitted by splitting the
   * paragraph and the item around it. Another person typing one character into `- item zero`
   * made three list items of the one, all three under its one `blockId`, and the binding's
   * first write after the adoption carried that split into the Yjs document. A slice carries the
   * depths it is open to, so the same range goes in as the characters it is.
   */
  const redraw = (index: number): number => {
    const block = fragment.get(index) as Block | undefined;
    if (block === undefined || index >= view.state.doc.childCount) return 0;
    const drawn = convert([block]).firstChild;
    // A block `createNodeFromYElement` refused answers no node, and it deleted the Yjs type as
    // it refused - inside a transaction carrying y-prosemirror's own origin, which
    // `applyTheirChange` returns early for, so that deletion never comes back here. The
    // editor's copy of the block goes with it, and the frontier with that: a frontier still
    // counting it would leave the window one block wider than the editor, and the first block
    // the batches have not reached would be read and then deleted through it.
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

  /** Applies another person's insert or delete of a whole block inside the built run. The delta
   *  is walked over the fragment as it now stands, so `at` is the index each change lands at;
   *  a block added at or past the frontier is left to the batch that reaches it, which is why
   *  the loop below runs once more, synchronously, after its last `await`. The frontier and
   *  the cursor both move by what the conversion made, not by what the insert held: a block
   *  the schema refuses makes no node, and `createNodeFromYElement` has deleted it from the
   *  fragment as it refused it, so counting it would take the window past the editor and read
   *  every op of the delta after it one index high. */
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
          // The converting branch moves the cursor by the blocks the conversion made, since a
          // refusal has taken the rest out of the fragment this cursor walks; the branch past
          // the frontier converts nothing, so there the insert's own blocks are all still
          // there to walk over.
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

  /** Everything another person changed while the batches run, in the task it arrives in: the
   *  blocks they added or removed inside the built run first, so the indices the changed blocks
   *  are read at are the ones the fragment now holds. A deep event's `path` is read from the
   *  fragment, so its first step is the index of the block the change is in. */
  const applyTheirChange = (
    events: Y.YEvent<Y.AbstractType<unknown>>[],
    transaction: Y.Transaction
  ): void => {
    // The window's own writes come back through here; they are already in the editor.
    if (transaction.origin === ySyncPluginKey || view.isDestroyed) return;
    // Nothing the editor writes while their change goes in is the reader's edit. A plugin view
    // writes inside the dispatch that brings it - Milkdown's `syncHeadingIdPlugin` gives a
    // heading its `id` there - while the frontier does not yet match the editor, and through a
    // window of that width `updateYFragment` wrote blocks twice or deleted ones the batches had
    // still to reach. That write is the editor's own, and the next diff of the editor's blocks
    // against the fragment carries it - the reader's next edit, or the binding's first write once
    // it has adopted - as y-prosemirror carries a plugin's write made while it applies a remote
    // change.
    writing = true;
    try {
      // Made over what the reader did on the page (`readThePage`), with no wait for a
      // composition: another person's change reaches the editor in the same task it arrives in,
      // before any local write, so the reader's next edit neither writes over it nor writes at a
      // stale index.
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
      // A block the schema refuses is gone from the fragment and from the editor by the redraw
      // that found it, so every index read before that redraw has moved down by one.
      let shift = 0;
      for (const index of [...changed].sort((left, right) => left - right)) {
        shift += redraw(index - shift);
      }
    } finally {
      writing = false;
    }
  };

  /** The live path - the fragment's observer and the write wrapper - taken down once, in the
   *  task the binding goes up in, or when the build gives up on a destroyed view. */
  let watching = true;
  const stopWatching = (): void => {
    if (!watching) return;
    watching = false;
    fragment.unobserveDeep(applyTheirChange);
    view.dispatch = dispatch;
  };

  fragment.observeDeep(applyTheirChange);
  try {
    let take = FIRST_BATCH_BLOCKS;
    /** Whether the reader has the editor: its first batch is in it and its blocks take edits
     *  that reach the Yjs document. */
    let open = false;
    /** How many batches the loop below has placed, which is what `betweenBatches` is told. */
    let batchesDone = 0;
    /** One batch: the fragment's next `take` unbuilt blocks into the editor, in this task. */
    const batchOfBlocks = (): void => {
      // The page is read before the frontier moves, not in `place` after it: a reader's edit
      // read there goes through the window while it is still the editor's own run of blocks,
      // where in `place` the window is a batch wider than the editor and the write would
      // delete that batch's blocks from the fragment.
      readThePage(view);
      const began = performance.now();
      const batch = fragment.slice(built, built + take) as Block[];
      const landed = onBatch?.(idsOf(batch));
      const content = convert(batch);
      // The frontier moves before the dispatch that puts the batch on the screen, never after
      // it. `place` is where the editor's own plugins first see those blocks, and one of them
      // writes in that same call: the heading-id plugin is a plugin view, so ProseMirror runs
      // its `update` inside `place`'s `view.dispatch`, and it dispatches an `id` for each new
      // heading that needs one. That dispatch is a reader's edit as far as the write path
      // above can tell, and the window it writes through is `built` blocks wide
      // (`writableWindowOnto`), so a frontier still naming the batch before meant the window
      // and the editor disagreed by exactly this batch: `updateYFragment` wrote the
      // difference into the Yjs document, inserting the batch's blocks a second time, and
      // `writeTheReadersEdits` then left `built` at the editor's own count for this loop to
      // add the batch to a second time, which took the window past the editor on the next
      // batch and had the same call delete the blocks the batches had still to reach. The
      // document the reader opened came out of it with blocks of its own missing and others
      // under ids nothing had indexed.
      //
      // It counts what the conversion made rather than what the batch held, which is the same
      // number except for a block `initProseMirrorDoc` refused: it deletes such a block from
      // the fragment as it refuses it, so the editor holds this many of the fragment's
      // leading blocks either way and the window stays the editor's own run of them.
      built += content.childCount;
      place(content, batchesDone === 0);
      if (batch.length > 0 && !open) {
        open = true;
        installTheWritePath();
        live();
      }
      landed?.();
      take = nextBatch(batch.length, performance.now() - began);
    };
    // At least one pass, so a fragment holding nothing still replaces the empty document
    // Milkdown created with the empty document the fragment says, exactly as `_forceRerender`
    // would have: otherwise the binding would adopt a document holding a paragraph the
    // fragment does not, and write that paragraph to the Yjs document at the reader's first
    // keystroke.
    do {
      if (view.composing && !view.isDestroyed) await afterTheComposition(view);
      if (view.isDestroyed) return;
      batchOfBlocks();
      batchesDone += 1;
      if (built < fragment.length) await betweenBatches(batchesDone);
    } while (built < fragment.length);
    // The last batch ends here, and the adoption is a task of its own; the live write path ends
    // in the task the binding starts in, so no edit falls between the two and anything that
    // arrives afterwards is the binding's, which is what it is for. A composition the reader is
    // in is waited out before that task, and `composing` is read again in it, before the
    // synchronous run below begins.
    await endOfTask();
    if (view.composing && !view.isDestroyed) await afterTheComposition(view);
    if (view.isDestroyed) return;
    // What another person appended while that await waited, in this task, before the live path
    // comes down. `restructure` leaves a block added at or past the frontier to the batch that
    // reaches it, and the loop above had already ended: nothing drew the block, so the editor
    // stood one block short of the fragment and the binding's first write over the whole
    // fragment deleted it from the Yjs document - a reader pressing Enter at the end of the
    // document in that one task lost the block they had just made.
    // Synchronously, because no socket message can arrive inside this loop, so it ends.
    while (built < fragment.length) batchOfBlocks();
    // The adoption is made over what the reader did (`readThePage`), read while the live write
    // path still stands, so an edit it reads reaches the fragment through the window as every
    // edit before the adoption does.
    readThePage(view);
    stopWatching();
    adopt(meta.mapping);
  } finally {
    stopWatching();
  }
}
