import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";

/**
 * Types over a selection that the browser's own edit gets wrong, instead of leaving that to the
 * browser.
 *
 * Replacing the whole last line of a code block leaves the block's text ending in "\n" until the
 * typed text lands. Firefox's native editing puts that text before the newline instead of after
 * it ("const x = 1;hello\n" for "const x = 1;\nhello"), and does so in a plain contenteditable
 * without ProseMirror (LEGION-289). A paragraph's hard break reads as that newline too, and there
 * Firefox deletes the break along with the selection ("first lineX"). Chromium and WebKit get
 * both right.
 *
 * A task item draws each of its paragraphs inline, after its box (`li.proof-task-item > p` in
 * `lib.css`). Over a selection of all of such a paragraph's content, Chromium's native edit merges
 * the block after the paragraph into it: a key typed over a task's words drops the code block
 * under them, puts the code's text after the typed text in a new paragraph, and loses the
 * paragraph's block id. The editor types over every such selection itself, in every browser and
 * whatever block follows the paragraph. A selection that leaves some of the paragraph's content
 * stays the browser's edit.
 *
 * Over those two shapes the text of an `insertText` input, which is what a key sends, goes in
 * through ProseMirror's own typing path: the handleTextInput props first, so input rules still
 * run, then a plain insertText, which replaces the selected content and keeps the block holding it.
 * The browser's edit is prevented. An `insertText` input carries no sign of whether a key sent
 * it, so text another source inserts that way takes this path too. Composition
 * (`view.composing`) and every other input type stay the browser's edit.
 */
export const trailingNewlineInputPlugin = $prose(
  () =>
    new Plugin({
      props: {
        handleDOMEvents: {
          beforeinput(view, event) {
            if (event.inputType !== "insertText" || !event.data || view.composing) return false;
            const { selection } = view.state;
            const { $from, $to, from, to } = selection;
            if (selection.empty || !$from.sameParent($to) || !$from.parent.isTextblock)
              return false;
            if ($to.parentOffset !== $to.parent.content.size) return false;
            const wholeLastLine = $from.parent.textBetween(0, $from.parentOffset).endsWith("\n");
            const item = $from.node(-1);
            const wholeTaskParagraph =
              $from.parentOffset === 0 &&
              $from.parent.type.name === "paragraph" &&
              item.type.name === "list_item" &&
              item.attrs.checked != null;
            if (!wholeLastLine && !wholeTaskParagraph) return false;
            const text = event.data;
            const insert = () => view.state.tr.insertText(text, from, to);
            if (
              !view.someProp("handleTextInput", (handle) => handle(view, from, to, text, insert))
            ) {
              // ProseMirror's own transaction flag: applying this insert scrolls the caret's
              // ancestors to keep it in sight, on the text the reader has just typed - the
              // editor following the reader's own caret, not the page holding their place. The
              // selection it collapses in the document ends every landing correction watching
              // that box, a task later (`selected()`, `features/doc/refocus-when-settled.ts` in
              // Dispatch). This scroll ends one itself only where no correction is under way:
              // inside one, `scrolled()` takes it as that correction's own movement and lets it
              // through until the selection change.
              view.dispatch(insert().scrollIntoView());
            }
            event.preventDefault();
            return true;
          },
        },
      },
    })
);
