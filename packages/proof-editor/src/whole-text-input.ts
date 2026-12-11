import { customInputRulesKey } from "@milkdown/kit/prose";
import { baseKeymap, chainCommands } from "@milkdown/kit/prose/commands";
import { Mark } from "@milkdown/kit/prose/model";
import { splitListItem } from "@milkdown/kit/prose/schema-list";
import {
  AllSelection,
  EditorState,
  Plugin,
  type Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { cellAround } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { markAsTyped } from "./authored-tracker";
import { lineFeedText } from "./line-feeds";

/**
 * Puts in, itself, a text that arrives in one piece and holds a line break, so that every
 * character of it stays and each engine stores the same document; `putWholeText` and
 * `putLineBreak` say what each line break becomes where it lands: a hard break in a paragraph
 * where words of that paragraph follow it, a line feed in a code block, a space in a table cell,
 * and what Enter does where Markdown holds no line break, in a heading and at the end of a
 * paragraph.
 *
 * An input method's commit, autocorrect, dictation or a browser's insert hands the editor such a
 * text as one `beforeinput` of `insertText`. Left to the browser, each engine edits the page its
 * own way, and ProseMirror reads back what the engine made: Firefox makes the line break a space,
 * WebKit drops a leading one, and Chromium splits the block. So the plugin takes that event, as
 * `./trailing-newline-input.ts` takes another: it offers the text to the `handleTextInput` props,
 * as ProseMirror's own typing does, all but the input rules', since no rule runs on a text that
 * holds a line break (the patch of `@milkdown/prose`, `docs/upstream.md`); when none takes it, it
 * dispatches one transaction that puts the text in, and it prevents the browser's edit. Over a
 * selection that runs across text blocks, or over the whole document, that transaction deletes the
 * selection first and puts the text in where the deletion leaves the caret. Each character it puts
 * in carries the authorship mark a typed character carries (`markAsTyped`), and a hard break none:
 * `./authored-tracker.ts` marks a keystroke's text only where that text stands as it was typed, in
 * one text block, and a line break that does what Enter does splits the text across blocks.
 *
 * A text of one line inserted over a selection that runs across text blocks, or over the whole
 * document, the plugin puts in as ProseMirror's keypress handler puts a typed key there
 * (`typeOver`), and it prevents the browser's edit: left to the browser, the edit reads back as a
 * replace across blocks, which ProseMirror offers no `handleTextInput` (prosemirror-view's
 * `readDOMChange`), so neither the authorship tracker nor the input rules would see the text. A
 * text of one line at a caret, or over a selection inside one text block, it leaves to the browser.
 *
 * A composition that starts over the whole document while ProseMirror composes nothing starts at a
 * caret too: the plugin deletes the document at `compositionstart`, before ProseMirror's own
 * handler, which deletes a selection across text blocks there but takes the page's reading of the
 * whole document, a text selection, in its place and deletes nothing. The composition then goes on
 * in the one empty paragraph the deletion leaves, as it goes on at the caret ProseMirror's deletion
 * leaves across text blocks, and the deletion stands whatever the composition does next: one
 * cancelled after it leaves that paragraph empty. `./authored-tracker.ts` begins following the
 * selection at the same `compositionstart`, and the deletion, no read of the composition, ends that
 * record; each read after it that changes the text of one text node reaches `handleTextInput` and
 * is marked as typed text.
 */

/** A line break as a text holds it: CR LF, CR or LF. Each is one line break. */
const LINE_BREAK = /\r\n|\r|\n/;

/**
 * Enter at `pos`, a position in a text block of `tr`'s document, as the editor's own Enter there
 * makes it: in a block whose parent is a list item, `splitListItem`, which `./list-tab.ts` runs for
 * Enter there, and where it declines, as on an empty last item, the keymap's Enter after it; elsewhere
 * that Enter, the base keymap's (`baseKeymap.Enter`, which Milkdown installs unchanged). The base
 * Enter lifts an empty block out of its list item or quote (`liftEmptyBlock`) and otherwise splits
 * the block, so a heading split in its middle stays two headings and a block's end starts a
 * paragraph. Appends its steps to `tr` and answers the caret after it, or null where it declines.
 */
function enterAt(tr: Transaction, pos: number): number | null {
  const state = EditorState.create({ doc: tr.doc, selection: TextSelection.create(tr.doc, pos) });
  const $pos = state.selection.$from;
  const itemType = state.schema.nodes.list_item;
  const inItem = itemType !== undefined && $pos.depth > 0 && $pos.node(-1).type === itemType;
  const enter = inItem
    ? chainCommands(splitListItem(itemType), baseKeymap.Enter)
    : baseKeymap.Enter;
  let made: Transaction | null = null;
  if (!enter(state, (entered) => (made = entered)) || made === null) return null;
  const { steps, selection } = made as Transaction;
  for (const step of steps) tr.step(step);
  return selection.from;
}

/**
 * Puts one line break at `pos`, a position in a text block of `tr`'s document, as that place can
 * hold one, and answers the caret after it. `wordsFollow` says whether more words of the text come
 * after this line break.
 * - In a text block inside a table cell, a space, since a cell holds one line.
 * - In a heading, Enter, since Markdown holds no line break in a heading.
 * - In any other text block, a hard break (`isInline: false`) where words of the block follow it,
 *   from the text or after `pos`; a hard break carries no mark, as no inline leaf does
 *   (`./editor/schema/leaf-marks.ts`). Where nothing of the block follows it, Enter, since
 *   CommonMark reads a hard break at the end of a paragraph as no break. Where the block holds no
 *   hard break, a space.
 * A space stands for a character the person put in, so it takes `marks` and the authorship mark a
 * typed character carries in `state`'s editor (`markAsTyped`), as the text's words do.
 */
function putLineBreak(
  state: EditorState,
  tr: Transaction,
  pos: number,
  wordsFollow: boolean,
  marks: readonly Mark[]
): number {
  const $pos = tr.doc.resolve(pos);
  const block = $pos.parent;
  const { hardbreak } = tr.doc.type.schema.nodes;
  const space = (): number => {
    tr.insert(pos, tr.doc.type.schema.text(" ", marks));
    markAsTyped(state, tr, pos, pos + 1);
    return pos + 1;
  };
  if (cellAround($pos) !== null) return space();
  const follows = wordsFollow || $pos.parentOffset < block.content.size;
  if (block.type.name !== "heading" && follows) {
    const index = $pos.index();
    if (!block.canReplaceWith(index, index, hardbreak)) return space();
    tr.insert(pos, hardbreak.create({ isInline: false }));
    return pos + 1;
  }
  return enterAt(tr, pos) ?? space();
}

/**
 * Replaces `from`-`to` of `tr`'s document, two positions in one text block, with `text`, and puts
 * the caret after it. `text` holds each line break as one LF, as `lineFeedText` gives it, so a code
 * block takes `text` as it is, each LF a line feed of the code text; elsewhere each LF is what
 * `putLineBreak` makes of it where it lands. Its words take the marks an insert there gives a text:
 * `state`'s stored marks, else the marks at `from`, or those across the range. Each of its
 * characters also carries the authorship mark a typed character carries in `state`'s editor, the
 * editor `tr` starts from (`markAsTyped`): `./authored-tracker.ts` marks a keystroke's text only
 * where it stands in one text block as it was typed, and a line break that becomes a space, or does
 * what Enter does, leaves it standing otherwise.
 */
function putWholeText(
  state: EditorState,
  tr: Transaction,
  from: number,
  to: number,
  text: string
): Transaction {
  const { doc } = tr;
  const { schema } = doc.type;
  const $from = doc.resolve(from);
  const marks =
    state.storedMarks ??
    (from === to ? $from.marks() : $from.marksAcross(doc.resolve(to))) ??
    Mark.none;
  if ($from.parent.type.spec.code) {
    tr.insertText(text, from, to);
    markAsTyped(state, tr, from, from + text.length);
    return tr.setSelection(TextSelection.create(tr.doc, from + text.length));
  }
  const [first, ...rest] = text.split("\n");
  tr.replaceWith(from, to, first ? schema.text(first, marks) : []);
  if (first) markAsTyped(state, tr, from, from + first.length);
  let caret = from + first.length;
  // The index in `rest` of the last line that holds words, -1 where none does: words follow each
  // line break up to the one before that line.
  let lastWords = rest.length - 1;
  while (lastWords >= 0 && !rest[lastWords]) lastWords -= 1;
  rest.forEach((line, index) => {
    caret = putLineBreak(state, tr, caret, index <= lastWords, marks);
    if (!line) return;
    tr.insert(caret, schema.text(line, marks));
    markAsTyped(state, tr, caret, caret + line.length);
    caret += line.length;
  });
  return tr.setSelection(TextSelection.create(tr.doc, caret));
}

/**
 * Whether `putOver` takes the place of `selection`: one inside a text block, a text selection that
 * runs across text blocks, or the whole document (`AllSelection`, the editor's select-all).
 */
function canPutOver(selection: Selection): boolean {
  const { $from, $to } = selection;
  if (selection instanceof AllSelection) return true;
  if ($from.sameParent($to)) return $from.parent.isTextblock;
  return selection instanceof TextSelection;
}

/**
 * Puts `text` in place of `selection` in a transaction of `state`, as `putWholeText` does in
 * `state`'s editor. A selection that runs across text blocks, or over the whole document
 * (`AllSelection`), is deleted first, as the browser's own edit deletes a selection, and the text
 * goes in where the deletion leaves the caret: the blocks the selection ran across become one,
 * which holds the text.
 */
function putOver(state: EditorState, selection: Selection, text: string): Transaction {
  const { tr } = state;
  const { from, to } = selection;
  const all = selection instanceof AllSelection;
  if (!all && tr.doc.resolve(from).sameParent(tr.doc.resolve(to)))
    return putWholeText(state, tr, from, to, text);
  tr.setSelection(all ? new AllSelection(tr.doc) : TextSelection.create(tr.doc, from, to));
  tr.deleteSelection();
  const at = tr.selection.from;
  return putWholeText(state, tr, at, at, text);
}

/**
 * Whether ProseMirror's keypress handler, not the browser, puts a typed key in place of
 * `selection` among the selections `canPutOver` takes: a text selection whose ends stand in
 * different text blocks, or the whole document (`AllSelection`).
 */
function acrossTextBlocks(selection: Selection): boolean {
  if (selection instanceof AllSelection) return true;
  return selection instanceof TextSelection && !selection.$from.sameParent(selection.$to);
}

/**
 * Puts `text`, which holds no line break, in place of `view`'s selection, one `acrossTextBlocks`
 * admits, as ProseMirror's keypress handler puts a typed key there (prosemirror-view's
 * `editHandlers.keypress`): it offers the text to every `handleTextInput`, the input rules' among
 * them, over the selection's range, with the transaction that puts the text in over the selection,
 * and dispatches that transaction where none takes it. So the input rules read the text as typed
 * text there, and the authorship tracker marks each of its characters.
 *
 * The whole document goes first, in a transaction of its own dispatched just before, and the text
 * goes in at the caret the deletion leaves in the one empty paragraph, as the keys after the first
 * typed over the whole document go in. Offered over the whole document's range, the text would
 * land in a new paragraph, and both the authorship tracker and the input rules would map that
 * range's end to the paragraph's end rather than the text's: no character would carry the mark,
 * and no rule would run at the text's end. Undo takes both transactions back as one step, as it
 * groups adjacent edits made together.
 */
function typeOver(view: EditorView, text: string): void {
  if (view.state.selection instanceof AllSelection) view.dispatch(view.state.tr.deleteSelection());
  const { from, to } = view.state.selection;
  // ProseMirror's transaction flag keeps the caret in sight on the text just inserted, as its own
  // keypress handler sets it for a typed key.
  const insert = () => view.state.tr.insertText(text).scrollIntoView();
  if (!view.someProp("handleTextInput", (handle) => handle(view, from, to, text, insert)))
    view.dispatch(insert());
}

export const wholeTextInputPlugin = $prose(
  () =>
    new Plugin({
      props: {
        handleDOMEvents: {
          beforeinput(view, event) {
            // Custom DOM handlers run even when the view is not editable.
            if (!view.editable) return false;
            const { data } = event;
            if (view.composing || event.inputType !== "insertText" || !data) return false;
            const { selection } = view.state;
            if (!LINE_BREAK.test(data)) {
              if (!acrossTextBlocks(selection)) return false;
              typeOver(view, data);
              event.preventDefault();
              return true;
            }
            if (!canPutOver(selection)) return false;
            const { from, to } = selection;
            const { text } = lineFeedText(data);
            const insert = () => putOver(view.state, selection, text);
            // No rule runs on a text that holds a line break.
            const inputRules = customInputRulesKey.get(view.state)?.props.handleTextInput;
            const handled = view.someProp("handleTextInput", (handle) =>
              handle === inputRules ? undefined : handle(view, from, to, text, insert)
            );
            // ProseMirror's transaction flag keeps the caret in sight on the text just inserted.
            if (!handled) view.dispatch(insert().scrollIntoView());
            event.preventDefault();
            return true;
          },
          // ProseMirror's own `compositionstart` handler, which runs after this one, deletes a
          // selection across text blocks, so the composition goes on at a caret, but takes the
          // page's reading of the whole document, a text selection, in place of deleting it.
          // Deleting the whole document here first starts that composition at a caret too.
          compositionstart(view) {
            // Custom DOM handlers run even when the view is not editable.
            if (!view.editable) return false;
            if (!view.composing && view.state.selection instanceof AllSelection)
              view.dispatch(view.state.tr.deleteSelection());
            return false;
          },
        },
      },
    })
);
