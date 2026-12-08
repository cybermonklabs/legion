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
 */
export const authoredTrackerPlugin = $prose(() => {
  let typed: TypedText | undefined;
  return new Plugin({
    key: authoredTrackerKey,
    appendTransaction(transactions, oldState, newState) {
      const input = typed;
      typed = undefined;
      const authored = newState.schema.marks.proofAuthored;
      if (input === undefined || authored === undefined || oldState.doc !== input.doc) return null;
      if (!transactions.some((tr) => tr.docChanged) || transactions.some(notTypedHere)) {
        return null;
      }
      const mapping = new Mapping();
      for (const tr of transactions) mapping.appendMapping(tr.mapping);
      const from = mapping.map(input.from, -1);
      const to = mapping.map(input.to, 1);
      const $from = newState.doc.resolve(from);
      if (to - from !== input.text.length || !$from.parent.inlineContent || to > $from.end()) {
        return null;
      }
      if (newState.doc.textBetween(from, to) !== input.text) return null;
      const tr = newState.tr.addMark(from, to, authored.create({ by: input.by }));
      return tr.docChanged ? tr : null;
    },
    props: {
      handleTextInput(view, from, to, text) {
        typed =
          text === "" ? undefined : { by: getCurrentActor(), doc: view.state.doc, from, text, to };
        return false;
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
