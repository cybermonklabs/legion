import { closeHistory, isHistoryTransaction, undoNoScroll } from "@milkdown/kit/prose/history";
import type { Mark } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  EditorState,
  Plugin,
  PluginKey,
  Selection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { diffSpans } from "./editor/schema/block-ids-plugin";
import { lineFeedText } from "./line-feeds";
import { diffStep } from "./local-composition-step";
import { docViewOf, domObserverOf, isTheDocumentsOwn } from "./progressive-build";
import { type CompositionStep, holdCompositionStep } from "./shared-undo";

/**
 * Puts in, itself, the text of an input method's composition that Chromium no longer holds, so
 * that the document ends with the composed text once, each line break as an inserted text's
 * becomes (`putOver` of `./whole-text-input.ts`). It never changes the document while Chromium
 * holds the composition: a change there makes ProseMirror draw the composition's blocks again,
 * which takes Chromium's composition from it.
 *
 * Which compositions Chromium holds, the plugin reads from their events alone:
 * - A `compositionstart` while ProseMirror does not compose begins a composition Chromium holds.
 * - A `compositionstart` while ProseMirror still composes the composition the plugin follows,
 *   with no `compositionend` for it, is Chromium starting it again: Chromium lost it as
 *   ProseMirror drew its blocks again, as it does in a paragraph after the update whose text first
 *   holds a line break. Each update of the new composition carries the whole text from the first
 *   one's start, which Chromium puts in again at the caret, after what the page already shows.
 *   From that composition's first update on, the plugin writes the update's text over the
 *   composition's reads in the transaction that reads them, so that no document holds Chromium's
 *   doubled reads. ProseMirror then draws the blocks again, and Chromium starts the composition
 *   again at its next update, as it would after ProseMirror's own drawing of the split blocks.
 * - A `compositionend` ends the composition: its text, the commit's, goes in a task later, once
 *   ProseMirror has read the commit's last edit, or right before the reader's next act on the
 *   editable. The commit's end arrives from no trusted source in the measured runs, so the plugin
 *   does not ask whether the event is trusted.
 * - A plain `beforeinput` of `insertText` while ProseMirror still composes, whose text holds a
 *   line break, or that comes after Chromium started the composition again, is Chromium
 *   committing a composition it no longer holds: the plugin prevents the browser's edit, ends
 *   ProseMirror's composing, and puts the text in.
 * Any other composition (an outer list item's, a code block's, or a paragraph's before its first
 * restart) is one Chromium holds, and the document shows Chromium's reads of it, as with no
 * plugin, until its end. Its text goes in at the end only where it held a line break, ended with
 * one, or was started again; any other composition ends as with no plugin.
 *
 * The text goes in place of the selection the composition began over, in the document from
 * before its first change: the plugin writes the one step that turns the document into that one
 * (`diffStep`), which takes back every read of Chromium's, those outside the composed text too,
 * such as an outer list item's sublist its reads took out. That is the composition's own change
 * only while every change since its start is a read of it or one of the plugin's writes. A change
 * of another kind (a collaborator's, a write of the editor's host, an Undo, or an edit after
 * ProseMirror stopped composing) leaves the composition alone from then on: the plugin writes
 * nothing for it.
 *
 * Each composition opens an Undo step of its own, in either history, which takes in its reads and
 * the plugin's writes. A composition that ends with no text and leaves the document as it found
 * it takes ProseMirror history's empty step off again, so the next Undo takes back the edit
 * before it; shared Undo skips such a step itself.
 */

/** The meta key of the plugin's own writes. */
const composedTextKey = new PluginKey("LEGION_COMPOSED_TEXT");

/** Whether `tr` is a write of the composed text by this plugin. */
export function isComposedTextWrite(tr: Transaction): boolean {
  return tr.getMeta(composedTextKey) === true;
}

/** Whether `text` holds a line break: CR or LF. */
const LINE_BREAK = /[\n\r]/;

/** The input types of a `beforeinput` that belongs to a composition. */
const COMPOSITION_INPUT: Readonly<Record<string, true>> = {
  insertCompositionText: true,
  deleteCompositionText: true,
};

/** The events an act of the reader's on the editable begins with, each of which finishes an end
 *  that waits first, so that the act acts on the document with the composed text in. */
const ACTS = ["keydown", "mousedown", "beforeinput", "paste", "cut", "drop"] as const;

/** What the plugin takes from `./whole-text-input.ts`. */
export interface WholeText {
  /** Whether `putOver` takes the place of `selection`. */
  canPutOver(selection: Selection): boolean;
  /** The write of the editor's host in progress (`asTheHost`), or null where none is. */
  hostWrite(): number | null;
  /** Puts in an inserted text that holds a line break, as the plugin does with no composition,
   *  and answers whether it took the event. */
  putInsertedText(view: EditorView, event: InputEvent, data: string): boolean;
  /** Puts `text` in place of `from`-`to` of `tr`'s document, in `state`'s editor. */
  putOver(
    state: EditorState,
    tr: Transaction,
    from: number,
    to: number,
    all: boolean,
    text: string,
    storedMarks: readonly Mark[] | null
  ): Transaction;
}

/** A composition the plugin follows, from its `compositionstart` until its end. */
interface Composition {
  /** The state from before its first change, whose selection its text goes in place of. */
  readonly before: Pick<EditorState, "doc" | "selection" | "storedMarks">;
  /** Its own step of the shared history; null in an editor whose Undo is ProseMirror history's. */
  readonly step: CompositionStep | null;
  /** The text of its last update, the whole text the input method holds. */
  text: string;
  /** Whether the text of one of its updates held a line break. */
  lineBreak: boolean;
  /** Whether Chromium started it again: it holds it no more. */
  restarted: boolean;
  /** Whether an update has come since Chromium started it again: from then on the plugin writes
   *  the update's text over each read. */
  writes: boolean;
  /** Whether ProseMirror has read a change of it. */
  read: boolean;
  /** ProseMirror's `"composition"` meta of its newest read, which the plugin's writes carry, so
   *  that ProseMirror history joins them to its Undo step. */
  meta: unknown;
  /** Whether a change other than its reads and the plugin's writes came in since it started. */
  foreign: boolean;
}

/** Marks what ProseMirror drew of the range Chromium's reads of `composition` changed as needing
 *  to be drawn again: Chromium's edits can take a text node ProseMirror takes as drawn out of the
 *  page, and the composed text written into it would show nowhere. */
function redrawTheReads(view: EditorView, composition: Composition): void {
  const {
    after: [changed],
  } = diffSpans(composition.before.doc, view.state.doc);
  if (changed) docViewOf(view).markDirty(changed.from, changed.to);
}

/**
 * The transaction that turns `state`'s document into the one from before `composition` with
 * `text` in place of the selection it began over, as one step, with the caret after the text, or
 * for no text the selection it began with; null where the two documents are equal, where a change
 * other than its reads came in, or where `putOver` takes no such selection.
 */
function writeOf(
  whole: WholeText,
  state: EditorState,
  composition: Composition,
  text: string
): Transaction | null {
  const { before } = composition;
  if (composition.foreign || !whole.canPutOver(before.selection)) return null;
  const put = EditorState.create({ doc: before.doc, selection: before.selection }).tr;
  if (text) {
    const { from, to } = before.selection;
    const all = before.selection instanceof AllSelection;
    whole.putOver(state, put, from, to, all, lineFeedText(text).text, before.storedMarks);
  }
  const step = diffStep(state.doc, put.doc);
  if (step === null) return null;
  const tr = state.tr;
  if (tr.maybeStep(step).failed || !tr.doc.eq(put.doc)) return null;
  tr.setSelection(Selection.fromJSON(tr.doc, put.selection.toJSON()));
  tr.setMeta(composedTextKey, true);
  if (composition.meta !== undefined) tr.setMeta("composition", composition.meta);
  return tr;
}

/** The plugin, built over `whole`, the line-break handling of `./whole-text-input.ts`. */
export function composedTextPlugin(whole: WholeText): Plugin {
  // The composition the plugin follows, until its end is finished or another one begins.
  let composition: Composition | null = null;
  // A composition that has ended, with the text it ended with, until `finish` puts that text in.
  let ended: { readonly composition: Composition; readonly text: string } | null = null;
  // While the plugin sends ProseMirror a `compositionend` of its own, which its handler skips.
  let endingHere = false;
  // The view the plugin draws in, which `appendTransaction` asks whether ProseMirror composes.
  let current: EditorView | null = null;

  /** Ends `following`'s step of the shared history, and stops following it. */
  const release = (following: Composition): void => {
    if (composition === following) composition = null;
    following.step?.join();
  };

  /**
   * Finishes the end that waits, where one does: puts its text in where it needs the plugin's
   * write and `write` allows it, and ends its Undo step. A composition that ends with no text and
   * leaves the document as it found it leaves no step in ProseMirror history.
   */
  const finish = (view: EditorView, write = true): void => {
    const waiting = ended;
    if (waiting === null) return;
    ended = null;
    const { text } = waiting;
    const done = waiting.composition;
    if (composition === done) composition = null;
    const needs = done.lineBreak || done.restarted || LINE_BREAK.test(text);
    if (write && needs && !view.isDestroyed && !view.composing) {
      const tr = writeOf(whole, view.state, done, text);
      if (tr !== null) {
        redrawTheReads(view, done);
        view.dispatch(tr.scrollIntoView());
      }
    }
    done.step?.join();
    if (done.step !== null || text || !done.read || done.foreign || view.isDestroyed) return;
    if (!view.state.doc.eq(done.before.doc)) return;
    const cancelled = view.state;
    undoNoScroll(cancelled, (undo) => {
      if (!undo.doc.eq(cancelled.doc)) return;
      undo.setSelection(cancelled.selection.getBookmark().resolve(undo.doc));
      view.dispatch(undo.setMeta("addToHistory", false));
    });
  };

  /** Ends `ending` with `text`: its end waits a task for ProseMirror's read of its last edit. */
  const end = (view: EditorView, ending: Composition, text: string): void => {
    finish(view);
    const waiting = { composition: ending, text };
    ended = waiting;
    setTimeout(() => {
      if (ended === waiting) finish(view);
    });
  };

  /** Sends ProseMirror the `compositionend` Chromium did not send, so that it composes no more;
   *  the plugin's own handler skips it. It carries no text, so no input rule runs on it later. */
  const endProseMirrorsComposing = (view: EditorView): void => {
    const Ended = view.dom.ownerDocument.defaultView?.CompositionEvent ?? CompositionEvent;
    endingHere = true;
    try {
      view.dom.dispatchEvent(new Ended("compositionend", { data: "" }));
    } finally {
      endingHere = false;
    }
  };

  return new Plugin({
    key: composedTextKey,
    // The composition's first read opens an Undo event of its own in ProseMirror history. A
    // transaction another plugin appends to that read, such as a block id's stamp on a block the
    // read split off, starts from a later document than the view's, which still holds the read's
    // own starting document throughout the dispatch: it joins the read's event.
    filterTransaction(tr) {
      const following = composition;
      const view = current;
      if (
        following !== null &&
        !following.read &&
        view?.composing === true &&
        tr.before === view.state.doc &&
        tr.docChanged &&
        !isComposedTextWrite(tr) &&
        !isTheDocumentsOwn(tr)
      )
        closeHistory(tr);
      return true;
    },
    appendTransaction(transactions, _before, after) {
      const following = composition;
      const view = current;
      if (following === null || view === null) return null;
      const ending = ended?.composition === following;
      let read = false;
      for (const tr of transactions) {
        if (!tr.docChanged || isComposedTextWrite(tr)) continue;
        if (
          isTheDocumentsOwn(tr) ||
          isHistoryTransaction(tr) ||
          whole.hostWrite() !== null ||
          (!view.composing && !ending)
        ) {
          following.foreign = true;
          continue;
        }
        read = true;
        following.read = true;
        const meta: unknown = tr.getMeta("composition");
        if (meta !== undefined) following.meta = meta;
      }
      if (!read || !following.writes || ending) return null;
      const tr = writeOf(whole, after, following, following.text);
      if (tr !== null) redrawTheReads(view, following);
      return tr;
    },
    view(view) {
      current = view;
      const editable = view.dom;
      // A capture listener on the editable runs before ProseMirror's own handlers of the act.
      const beforeAnAct = (event: Event): void => {
        const { inputType, isComposing } = event as Partial<InputEvent>;
        if (isComposing === true || (inputType !== undefined && COMPOSITION_INPUT[inputType]))
          return;
        if (ended === null || view.composing) return;
        domObserverOf(view).flush();
        finish(view);
      };
      for (const type of ACTS) editable.addEventListener(type, beforeAnAct, { capture: true });
      return {
        destroy: () => {
          for (const type of ACTS)
            editable.removeEventListener(type, beforeAnAct, { capture: true });
          if (current === view) current = null;
        },
      };
    },
    props: {
      handleDOMEvents: {
        beforeinput(view, event) {
          const { data } = event;
          if (event.inputType !== "insertText" || data === null) return false;
          if (view.composing) {
            const following = composition;
            if (following === null || ended?.composition === following || following.foreign)
              return false;
            if (!LINE_BREAK.test(data) && !following.restarted) return false;
            event.preventDefault();
            endProseMirrorsComposing(view);
            finish(view);
            ended = { composition: following, text: data };
            finish(view);
            return true;
          }
          if (!data || !LINE_BREAK.test(data)) return false;
          return whole.putInsertedText(view, event, data);
        },
        compositionstart(view) {
          const following = composition;
          if (following !== null && ended?.composition !== following && view.composing) {
            following.restarted = true;
            return false;
          }
          // A composition of its own, which Chromium holds: it holds none before it. An end that
          // waits is finished with no write, since the write would draw again the blocks where
          // Chromium is about to put the new composition; a composition that never ended is let
          // go as it stands.
          if (!view.composing) domObserverOf(view).flush();
          finish(view, false);
          if (composition !== null) release(composition);
          const { doc, selection, storedMarks } = view.state;
          composition = {
            before: { doc, selection, storedMarks },
            foreign: false,
            lineBreak: false,
            meta: undefined,
            read: false,
            restarted: false,
            step: holdCompositionStep(view, {
              endedTheComposition: () => false,
              write: whole.hostWrite,
            }),
            text: "",
            writes: false,
          };
          return false;
        },
        compositionupdate(_view, event) {
          const following = composition;
          if (following === null || ended?.composition === following) return false;
          following.text = event.data;
          if (LINE_BREAK.test(event.data)) following.lineBreak = true;
          if (following.restarted) following.writes = true;
          return false;
        },
        compositionend(view, event) {
          const following = composition;
          if (endingHere || following === null || ended?.composition === following) return false;
          end(view, following, event.data ?? "");
          return false;
        },
      },
    },
  });
}
