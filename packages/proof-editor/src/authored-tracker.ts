import type { MarkType, Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { Mapping } from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";
import { getCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import { isTheDocumentsOwn } from "./progressive-build";
import { DOCUMENT_LOAD_META } from "./table-editing";

/** One keystroke's text as `handleTextInput` was given it: the document it was typed into, the
 *  range it replaces there (empty for a caret), what was typed and who typed it. */
interface TypedText {
  by: string;
  doc: ProseMirrorNode;
  from: number;
  text: string;
  to: number;
}

/** A composition that began over a selection, as its `compositionstart` found it: who composes,
 *  and the range of `doc` the composition replaces, the selection's, mapped through each change of
 *  the document since, all of them the composition's own reads (`composingAfter`). `id` is the
 *  `"composition"` meta prosemirror-view puts on each read of one composition, once a read has
 *  carried it. */
interface ComposingOver {
  by: string;
  doc: ProseMirrorNode;
  from: number;
  id?: unknown;
  to: number;
}

/** The range of a document the tracker marks, and the author the mark names. */
interface Marked {
  by: string;
  from: number;
  to: number;
}

/** A line break as a composition's text holds it: CR or LF. */
const LINE_BREAK = /[\r\n]/;

/** Whether `tr` is a change nobody typed here: another reader's, which the binding applies, or
 *  the progressive build's (`isTheDocumentsOwn`), or a document load (`DOCUMENT_LOAD_META`). */
function notTypedHere(tr: Transaction): boolean {
  return isTheDocumentsOwn(tr) || tr.getMeta(DOCUMENT_LOAD_META) === true;
}

function holdsMark(slice: Slice, type: MarkType): boolean {
  let found = false;
  slice.content.descendants((node) => {
    if (node.isText && type.isInSet(node.marks)) found = true;
    return !found;
  });
  return found;
}

/**
 * The range of `newState.doc` that holds `input` as it was typed, after `transactions`, which take
 * the document it was typed into to `newState`; null where they are not the reader's own edit, or
 * leave no such range inside one text block, as where an input rule took the keystroke.
 */
function typedRange(
  input: TypedText,
  transactions: readonly Transaction[],
  newState: EditorState
): Marked | null {
  if (!transactions.some((tr) => tr.docChanged) || transactions.some(notTypedHere)) return null;
  const mapping = new Mapping();
  for (const tr of transactions) mapping.appendMapping(tr.mapping);
  const from = mapping.map(input.from, -1);
  const to = mapping.map(input.to, 1);
  const $from = newState.doc.resolve(from);
  if (to - from !== input.text.length || !$from.parent.inlineContent || to > $from.end()) {
    return null;
  }
  if (newState.doc.textBetween(from, to) !== input.text) return null;
  return { by: input.by, from, to };
}

/**
 * `over` after `transactions`, which take `oldState` to `newState`: its range mapped through them,
 * where each of them that changes the document is a read of the composition, a transaction
 * prosemirror-view makes of a change it reads off the page and gives the composition's
 * `"composition"` meta, or a transaction a plugin appended (`"appendedTransaction"`). Any other
 * change ends the composition's record (undefined): a write of the page, another reader's change,
 * a document load, a key typed after the composition, an input rule's run at its end, or
 * ProseMirror's own deletion of the selection at its start, after which the composition goes on at
 * a caret, where each read reaches `handleTextInput`. So does a read of another composition.
 */
function composingAfter(
  over: ComposingOver | undefined,
  transactions: readonly Transaction[],
  oldState: EditorState,
  newState: EditorState
): ComposingOver | undefined {
  if (over === undefined || oldState.doc !== over.doc) return undefined;
  if (newState.doc === over.doc) return over;
  let { id } = over;
  const mapping = new Mapping();
  for (const tr of transactions) {
    if (tr.docChanged) {
      const read: unknown = tr.getMeta("composition");
      if (notTypedHere(tr)) return undefined;
      if (read === undefined) {
        if (tr.getMeta("appendedTransaction") === undefined) return undefined;
      } else {
        if (id !== undefined && read !== id) return undefined;
        id = read;
      }
    }
    mapping.appendMapping(tr.mapping);
  }
  const from = mapping.map(over.from, -1);
  const to = mapping.map(over.to, 1);
  return { by: over.by, doc: newState.doc, from, id, to };
}

/**
 * The range of `newState.doc` that holds the text the first of `transactions` put in, a read of the
 * composition `over` that no `handleTextInput` was offered, with the transactions plugins appended
 * to it after it: null unless the read replaced, with one step, a range inside `over`'s, and put in
 * text inside one text block that holds no line break, and nothing else. What it put in may run
 * past that text block's end, as where the blocks after it went with the selection, but holds no
 * other block's content.
 */
function composedRange(
  over: ComposingOver,
  transactions: readonly Transaction[],
  newState: EditorState
): Marked | null {
  const [read, ...appended] = transactions;
  if (read?.getMeta("composition") === undefined || read.steps.length !== 1) return null;
  const replaced: [number, number, number, number][] = [];
  read.steps[0].getMap().forEach((oldStart, oldEnd, newStart, newEnd) => {
    replaced.push([oldStart, oldEnd, newStart, newEnd]);
  });
  if (replaced.length !== 1) return null;
  const [[oldStart, oldEnd, newStart, newEnd]] = replaced;
  if (oldStart < over.from || oldEnd > over.to) return null;
  const mapping = new Mapping();
  for (const tr of appended) mapping.appendMapping(tr.mapping);
  const from = mapping.map(newStart, 1);
  const to = mapping.map(newEnd, -1);
  const $from = newState.doc.resolve(from);
  if (!$from.parent.inlineContent) return null;
  const end = Math.min(to, $from.end());
  if (end <= from || newState.doc.textBetween(end, to, "\n", "\uFFFC") !== "") return null;
  let text = true;
  $from.parent.nodesBetween($from.parentOffset, end - $from.start(), (node) => {
    if (!node.isText || LINE_BREAK.test(node.text ?? "")) text = false;
    return false;
  });
  return text ? { by: over.by, from, to: end } : null;
}

/** The key of `authoredTrackerPlugin`, which an editor holds only where it records authorship. */
const authoredTrackerKey = new PluginKey("authored-tracker");

/**
 * Marks `from` to `to` of `tr`'s document as typed by this editor's person (`proofAuthored`, by
 * `getCurrentActor()`), where `state`'s editor records authorship, that is, holds
 * `authoredTrackerPlugin`. It is for new text a command of the editor writes from what the person
 * entered outside the document, such as the address the link box puts in at a caret, which reaches
 * neither of that plugin's handlers.
 */
export function markAsTyped(state: EditorState, tr: Transaction, from: number, to: number): void {
  const authored = state.schema.marks.proofAuthored;
  if (authored === undefined || authoredTrackerKey.get(state) === undefined) return;
  tr.addMark(from, to, authored.create({ by: getCurrentActor() }));
}

/**
 * Marks the text a person types with their authorship (`proofAuthored`, by `getCurrentActor()`),
 * and text pasted without any authorship as `unknown:pasted`, in place of the fork's
 * `authoredTrackerPlugin`.
 *
 * The fork's plugin recorded each keystroke as the range `from` to `from + text.length` of the
 * document before it, and marked that range in the document after it. An input rule takes the
 * keystroke and never inserts it: typed on an empty line, `## `, three backticks and a space, or
 * `> ` delete the marker and turn the line into a heading, a code block or a quote. The recorded
 * range then lies on the next paragraph, whose first character (`## `) or second (three
 * backticks) took the typist's mark, over another author's mark or none, and the shared document
 * data kept it.
 *
 * Here a keystroke's range is mapped through the transactions that keystroke made: its start
 * before anything inserted there, its end after. That is exactly the text the keystroke put in
 * the document, and it is marked only where it holds what was typed, inside one text block. A
 * keystroke an input rule took maps to an empty range and marks nothing, and no mark outside
 * the typed text is added, removed or changed.
 *
 * A keystroke is read once, by the `appendTransaction` of the next transaction, which is the
 * keystroke's own: `handleTextInput` hands the text to the input rules and the other handlers,
 * and ProseMirror inserts it when none takes it, before the event ends. That transaction must
 * start from the document the keystroke was typed into, change it, and be the reader's own
 * edit; a keystroke no edit followed is dropped there, so it never marks a later change's text.
 *
 * A composition is read back from the page as it goes (`readDOMChange`, prosemirror-view), and
 * ProseMirror offers `handleTextInput` only a read that changes the text of one text node. Where a
 * composition starts over a selection across blocks, ProseMirror deletes the selection itself, and
 * the composition goes on at a caret, but only where the page's selection reads back as the
 * editor's: the whole document (`AllSelection`) reads back as a text selection, which ProseMirror
 * takes and leaves to the browser. The browser's deletion of the blocks and the composition's first
 * text then come back as one read that replaces the selection across blocks, which reaches no
 * `handleTextInput`. So the plugin also follows a composition that begins over a selection from its
 * `compositionstart` (`ComposingOver`) and marks, as typed by the person composing, the text a read
 * of it puts in where that read reached no `handleTextInput`, replaced part of the selection and
 * put in text inside one text block holding no line break (`composedRange`). It stops following
 * the composition at a `compositionupdate` whose text holds a line break, at a `compositionstart`
 * while ProseMirror still composes, as when Chromium starts a composition again, at a
 * `compositionupdate` ProseMirror is not composing at, which it starts composing again at after a
 * write of the page ended its composition, and at any other change of the document
 * (`composingAfter`): those compositions are marked through `handleTextInput` alone, and a read
 * the plugin marked while the composition's text was one line keeps its mark. A composition at a
 * caret is never followed.
 */
export const authoredTrackerPlugin = $prose(() => {
  let typed: TypedText | undefined;
  let composing: ComposingOver | undefined;
  return new Plugin({
    key: authoredTrackerKey,
    appendTransaction(transactions, oldState, newState) {
      const input = typed;
      typed = undefined;
      const over = composing;
      composing = composingAfter(over, transactions, oldState, newState);
      const authored = newState.schema.marks.proofAuthored;
      if (authored === undefined) return null;
      let marked: Marked | null = null;
      if (input !== undefined && oldState.doc === input.doc) {
        marked = typedRange(input, transactions, newState);
      } else if (over !== undefined && composing !== undefined) {
        marked = composedRange(over, transactions, newState);
      }
      if (marked === null) return null;
      const tr = newState.tr.addMark(marked.from, marked.to, authored.create({ by: marked.by }));
      if (!tr.docChanged) return null;
      // A mark moves no position: the composition goes on from the document the mark leaves.
      if (composing !== undefined) composing = { ...composing, doc: tr.doc };
      return tr;
    },
    props: {
      handleTextInput(view, from, to, text) {
        typed =
          text === "" ? undefined : { by: getCurrentActor(), doc: view.state.doc, from, text, to };
        return false;
      },
      handleDOMEvents: {
        // These run before ProseMirror's own handlers of the same events.
        compositionstart(view) {
          const { selection } = view.state;
          composing =
            view.composing || selection.empty
              ? undefined
              : {
                  by: getCurrentActor(),
                  doc: view.state.doc,
                  from: selection.from,
                  to: selection.to,
                };
          return false;
        },
        compositionupdate(view, event) {
          if (!view.composing || LINE_BREAK.test(event.data)) composing = undefined;
          return false;
        },
      },
      handlePaste(view, _event, slice) {
        const authored = view.state.schema.marks.proofAuthored;
        if (authored === undefined || holdsMark(slice, authored)) return false;
        const { from, to } = view.state.selection;
        const tr = view.state.tr.replaceSelection(slice);
        const start = tr.mapping.map(from, -1);
        const end = tr.mapping.map(to, 1);
        if (end > start) tr.addMark(start, end, authored.create({ by: "unknown:pasted" }));
        view.dispatch(tr);
        return true;
      },
    },
  });
});
