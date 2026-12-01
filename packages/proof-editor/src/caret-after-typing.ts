import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";

/** The text the reader has just typed, as `handleTextInput` was given it: where it goes and what
 *  it is, read once by the `appendTransaction` of that same keystroke. */
interface TypedText {
  from: number;
  text: string;
}

/**
 * Leaves the caret after the character the reader just typed, where the browser put their caret
 * before it.
 *
 * ProseMirror reads a keystroke back from the DOM: the browser inserts the character, its
 * MutationObserver reads the change, and the selection the editor takes is the one the browser
 * is left holding (`readDOMChange`, prosemirror-view). Chromium does not always leave that
 * caret after the character. The first character typed into an empty block is the case: an
 * empty text block is drawn with a placeholder `<br class="ProseMirror-trailingBreak">`, and
 * since the block holds no text yet, the caret there is a position on the block element rather
 * than in a text node. Typing usually replaces the placeholder with a text node and leaves the
 * caret in it; with no frame between the Enter that made the block and the character - a
 * reader typing straight on, on a machine with none to spare - Chromium instead inserts the
 * text node *before* the placeholder it keeps, and leaves the caret where it was: on the
 * block, at offset 0, in front of the character. Measured in Chromium 156 in a 2-CPU gVisor
 * pod: the keystroke that works reports `<p>s</p>` with the caret in the text node at offset 1,
 * the one that does not `<p>s<br class="ProseMirror-trailingBreak"></p>` with the caret on the
 * `<p>` at offset 0.
 *
 * The editor then takes that caret as the reader's own, and every character after it goes in
 * ahead of the first: a word typed into a fresh block was stored as `urvives a read-only
 * admissions` rather than `survives a read-only admission`, and the editor wrote that to the
 * Yjs document, where the server kept it (`e2e/offline-edits.e2e.ts`'s read-only admission row
 * in Dispatch).
 *
 * So a character the reader typed is held to what typing means: the caret ends after it. Only
 * their own typing is corrected - `handleTextInput` is the editor's own typing path and runs
 * for nothing else, neither another person's change arriving through the binding, nor the
 * build's own writes, nor an undo - and only where the keystroke landed exactly as it was
 * reported: the text stands where it was typed and the caret is in front of it. Anything else
 * is left alone, because a caret that did not end up in either of those two places was put
 * somewhere by a plugin that meant it (an input rule rewriting what was typed, say).
 *
 * This plugin is a workaround, to be deleted once a `prosemirror-view` release names the fix, or
 * once Chromium stops leaving the caret there. No release from 1.42.4 to 1.42.9 names it; the
 * nearest entries are 1.42.9's two about the selection around focus. With this plugin
 * unregistered on 1.42.9, the row "a word typed into a block the reader has just made is stored
 * as typed" of `packages/dispatch/e2e/build-typing.e2e.ts` was red three times of three in one
 * run, which installed 1.42.9 through a `prosemirror-view` override in the root manifest, and
 * green thirteen times of thirteen in a later run, which installed 1.42.9 through the lockfile.
 * Chromium leaves the caret in front of the character only when no frame falls between the
 * Enter and the character, so that row is no control for this fault:
 * `tests/caret-after-typing.test.ts` is.
 */
export const caretAfterTypingPlugin = $prose(() => {
  let typed: TypedText | undefined;
  return new Plugin({
    appendTransaction: (_transactions, _oldState, newState) => {
      const input = typed;
      typed = undefined;
      if (input === undefined) return null;
      const after = input.from + input.text.length;
      const { selection } = newState;
      if (!(selection instanceof TextSelection) || !selection.empty) return null;
      if (selection.from !== input.from || after > newState.doc.content.size) return null;
      if (newState.doc.textBetween(input.from, after, "", "") !== input.text) return null;
      return newState.tr.setSelection(TextSelection.create(newState.doc, after));
    },
    props: {
      handleTextInput: (_view, from, _to, text) => {
        typed = { from, text };
        return false;
      },
    },
  });
});
