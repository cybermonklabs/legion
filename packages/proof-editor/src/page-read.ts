/**
 * Reading what the page holds that ProseMirror has not read yet: a DOM change its
 * `MutationObserver` has not delivered, and a move of the selection the browser has not reported.
 * A write of the editor's own made before ProseMirror reads them writes over them. `readThePage`
 * has ProseMirror read them first, before the build's writes (`./progressive-build.ts`) and before
 * each plugin's write that would; the plugins that act on a caret ProseMirror has not read
 * (`./caret-before-enter.ts`, `./caret-on-focus.ts`, `./caret-through-their-changes.ts` and
 * `./caret-through-redraws.ts`) read it through `readTheUnreadCaret`. prosemirror-view keeps what
 * these read - its DOM observer, its record of the reader's acts and its document view - in
 * fields its declarations leave out, so this module reads each through a cast to the members it
 * uses.
 */
import type { ResolvedPos } from "@milkdown/kit/prose/model";
import { Selection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";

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
 * editor's own that follows is made over what the reader did. Each of the build's four writes
 * (`./progressive-build.ts`) calls this once, right before it: each batch, another person's
 * change, the binding's adoption, and the peer cursors' install (`./lib.ts`'s
 * `installCollabCursorsWhenReady`).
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
 * the document does not. Inside the build's `applyTheirChange` what this read finds is a caret
 * move the browser has not reported yet, and nothing else: another person's change arrives in a
 * task of its own, and by then ProseMirror's `MutationObserver` has delivered each DOM change the
 * reader made, at the end of the task that made it.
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
