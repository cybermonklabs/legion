import { isPendingPictureAddress } from "@legion/contracts/dispatch-text-rules";
import { editorViewOptionsCtx } from "@milkdown/core";
import { $prose } from "@milkdown/kit/utils";
import { isHistoryTransaction } from "@milkdown/prose/history";
import { type ResolvedPos, Slice } from "@milkdown/prose/model";
import { type EditorState, Plugin, TextSelection, type Transaction } from "@milkdown/prose/state";
import { dropPoint } from "@milkdown/prose/transform";
import type { EditorProps, EditorView } from "@milkdown/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import { heldShape, offRuleAncestor } from "./content-shapes";
import {
  declinedEditOf,
  declinesWidenedBlockEdit,
  inlineContentOf,
  reportDeclinedEdit,
} from "./declined-edits";
import { PENDING_PICTURE_SETTLE_META } from "./file-insertion";
import { isADocumentLoad } from "./table-editing";

/** Whether `$from` or `$to` lies inside a node off its own content rule (`offRuleAncestor`). */
function offRule($from: ResolvedPos, $to: ResolvedPos): boolean {
  return offRuleAncestor($from) !== undefined || offRuleAncestor($to) !== undefined;
}

/**
 * A `handleKeyDown` view prop that keeps a key command from throwing out of a keystroke inside
 * a node off its own content rule (`offRuleAncestor` in `./content-shapes.ts`): an ask two
 * collaborators left with two option lists, or a block holding a content shape. Commands such as
 * Enter on an empty list item or Backspace across blocks read the node's content rule
 * (`contentMatchAt`, `canReplace`) and throw there. ProseMirror's keydown listener does not catch,
 * so the event's default is never prevented and the browser applies its own edit to the
 * document's DOM. It offers the keystroke to every other `handleKeyDown` in their order and
 * declines it (handled: no edit, default prevented) when one throws. Outside such a node it does
 * nothing.
 */
function guardBrokenAskKeys(view: EditorView, event: KeyboardEvent): boolean {
  const { $from, $to } = view.state.selection;
  if (!offRule($from, $to)) return false;
  try {
    return (
      view.someProp("handleKeyDown", (handleKeyDown) =>
        handleKeyDown === view.props.handleKeyDown ? undefined : handleKeyDown(view, event)
      ) ?? false
    );
  } catch {
    return true;
  }
}

/**
 * A `handleTextInput` view prop that keeps typed text from throwing out of its input event
 * inside a node off its own content rule. Typing over a selection that runs from one block into
 * another has no key command: ProseMirror's keypress listener builds `insertText` over the
 * selection, which reads the node's content rule and throws there before the event's default is
 * prevented, so the browser's own edit lands. It offers the text to every other `handleTextInput`
 * (input rules among them) in their order and, when none takes it, dispatches ProseMirror's
 * default edit itself. When any of that throws (an edit, or a plugin's appended transaction such
 * as a block id set on a node the rule refuses, which fails before the view's state changes), it
 * declines the text (handled: no edit, default prevented). Inside a block holding a content shape
 * it may not create (`heldShape`), an input rule that throws or whose edit is declined there
 * (`- `, `1. `, `# ` or `> ` wrapping or retyping a line of a list) leaves the typed text as text:
 * the text goes in as ProseMirror's default edit. Outside such a node it does nothing.
 */
function guardBrokenAskTextInput(
  view: EditorView,
  from: number,
  to: number,
  text: string,
  deflt: () => Transaction
): boolean {
  const { doc } = view.state;
  const offRuleNode = offRuleAncestor(doc.resolve(from)) ?? offRuleAncestor(doc.resolve(to));
  if (offRuleNode === undefined) return false;
  const textStays = heldShape(offRuleNode) !== undefined;
  const before = view.state.doc;
  let declined = false;
  try {
    const handled = view.someProp("handleTextInput", (handleTextInput) =>
      handleTextInput === guardBrokenAskTextInput
        ? undefined
        : handleTextInput(view, from, to, text, deflt)
    );
    if (!handled) view.dispatch(deflt());
    else declined = view.state.doc === before;
  } catch {
    declined = true;
  }
  if (declined && textStays) {
    try {
      view.dispatch(deflt());
    } catch {
      // Declined: nothing applied.
    }
  }
  return true;
}

/** Whether the deletion of the selection would not apply: it throws, or the editor declines it
 *  (`declinesWidenedBlockEdit`). */
function deletionFails(view: EditorView): boolean {
  const trial = view.state.tr;
  try {
    view.state.apply(trial.deleteSelection());
  } catch {
    return true;
  }
  return declinedEditOf(trial) !== undefined;
}

/**
 * The view props that keep user input inside a node off its own content rule from throwing, and
 * from letting the browser apply its own edit: `guardBrokenAskKeys` and `guardBrokenAskTextInput`
 * above, and the handlers below. Installed as direct view props (`view.setProps`), which
 * ProseMirror consults before every plugin's. An editor installs them through `withSharedUndoKeys`
 * or `withLocalUndoKeys` (`./shared-undo.ts`), whose `keydown`, and the shared one's
 * `beforeinput`, answer Undo and Redo first and hand every other event to these. The editor's
 * direct `handleKeyDown` offers a key to its menus (`./editor-menu.ts`) first and calls
 * `guardBrokenAskKeys` last; it sets no other direct `handleTextInput`, `handleDrop` or
 * `handleDOMEvents`, so none is replaced. The paste guard is `keepHeldAndAskBlocks`' below.
 *
 * - `cut`: ProseMirror's cut handler fills the clipboard, then dispatches the selection's
 *   deletion. Wherever the selection's ends lie, the deletion is tried on the state first; when
 *   the editor declines it (`declinesWidenedBlockEdit`), the cut is cancelled before that handler
 *   runs, so the clipboard is untouched and no later paste adds a changed copy beside the kept
 *   block, and a declined deletion of a whole block is reported (`reportDeclinedEdit`). A cut
 *   inside an off-rule node whose deletion throws is cancelled too.
 * - `beforeinput`: input that comes with no keypress (an input method's commit, dictation, mobile
 *   keyboards) is the browser's own edit, which ProseMirror reads back from the DOM; over a
 *   selection across blocks of such a node that read-back replace drops the blocks after the
 *   selection (the second option list among them). Over such a selection, as ProseMirror's
 *   keypress handler does for any selection across blocks, the browser's edit is prevented and
 *   ProseMirror's own is dispatched instead (typed text through `handleTextInput`, a deletion as
 *   `deleteSelection`), or declined when it throws; any other insertion is declined.
 * - `compositionstart`: ProseMirror deletes a selection across blocks when an input method starts
 *   composing over it, and that deletion throws in such a node or is declined; when it would not
 *   apply, the selection is collapsed to its start first, so the composed text lands there and
 *   nothing is deleted.
 * - `handleDrop`: ProseMirror's drop handler prevents the browser's drop, then finds the drop
 *   point (`dropPoint` reads each ancestor's content rule) and deletes a moved selection, either
 *   of which throws in such a node; when its edit would, the drop is declined.
 */
export const brokenAskInputGuards: EditorProps = {
  handleKeyDown: guardBrokenAskKeys,
  handleTextInput: guardBrokenAskTextInput,
  handleDrop(view, event, slice, moved) {
    const target = view.posAtCoords({ left: event.clientX, top: event.clientY });
    if (target === null) return false;
    const { doc, selection } = view.state;
    const $target = doc.resolve(target.pos);
    const movesFromOffRule = moved && offRule(selection.$from, selection.$to);
    if (offRuleAncestor($target) === undefined && !movesFromOffRule) return false;
    // ProseMirror's own drop edit, applied to the state without dispatching it.
    try {
      const tr = view.state.tr;
      if (moved) tr.deleteSelection();
      const at = tr.mapping.map(dropPoint(doc, $target.pos, slice) ?? $target.pos);
      view.state.apply(tr.replaceRange(at, at, slice));
      return false;
    } catch {
      return true;
    }
  },
  handleDOMEvents: {
    cut(view, event) {
      const trial = view.state.tr;
      let throws = false;
      try {
        view.state.apply(trial.deleteSelection());
      } catch {
        throws = true;
      }
      const declined = declinedEditOf(trial);
      if (declined !== undefined) {
        event.preventDefault();
        if (declined.kind === "deletion") reportDeclinedEdit(view, declined);
        return true;
      }
      const { $from, $to } = view.state.selection;
      if (!throws || !offRule($from, $to)) return false;
      event.preventDefault();
      return true;
    },
    beforeinput(view, event) {
      const { $from, $to, from, to } = view.state.selection;
      if (!event.cancelable || $from.sameParent($to)) return false;
      if (!offRule($from, $to)) return false;
      const { data, inputType } = event;
      if (!inputType.startsWith("insert") && !inputType.startsWith("delete")) return false;
      event.preventDefault();
      if (inputType === "insertText" && data) {
        guardBrokenAskTextInput(view, from, to, data, () =>
          // ProseMirror's own transaction flag: applying this transaction scrolls the caret's
          // ancestors to keep it in sight, on the text the reader has just typed over a
          // selection - the editor following the reader's own caret, not the page holding their
          // place. The typing moves the selection in the document, and that selection change
          // ends every landing correction watching that box, a task later (`selected()`,
          // `features/doc/refocus-when-settled.ts` in Dispatch). This scroll ends one itself only
          // where no correction is under way: inside one, `scrolled()` takes it as that
          // correction's own movement and lets it through until the selection change.
          view.state.tr.insertText(data).scrollIntoView()
        );
      } else if (inputType.startsWith("delete")) {
        try {
          // The same transaction flag, on the deletion.
          view.dispatch(view.state.tr.deleteSelection().scrollIntoView());
        } catch {
          // Declined: nothing applied.
        }
      }
      return true;
    },
    compositionstart(view) {
      const { $from, $to } = view.state.selection;
      if ($from.sameParent($to) || !offRule($from, $to)) return false;
      if (!deletionFails(view)) return false;
      view.dispatch(view.state.tr.setSelection(TextSelection.between($from, $from)));
      return false;
    },
  },
};

/**
 * A `handlePaste` view prop for a paste inside a node off its own content rule whose insertion
 * throws there: ProseMirror's paste handler does not catch, so the paste's default is never
 * prevented and the browser pastes into the DOM itself. Its fitting of the pasted slice reads every
 * ancestor's content rule, the broken one among them, so it throws even for text pasted inside one
 * text block. Such a paste of inline content alone, inside one text block of a block holding a
 * content shape (`heldShape`), goes in as that content, as typed text does; any other is declined.
 * An insertion the editor declines (`declinesWidenedBlockEdit`) throws nothing and is left to the
 * filter.
 */
function guardBrokenPaste(view: EditorView, slice: Slice): boolean {
  const { $from, $to } = view.state.selection;
  const offRuleNode = offRuleAncestor($from) ?? offRuleAncestor($to);
  if (offRuleNode === undefined) return false;
  try {
    view.state.apply(view.state.tr.replaceSelection(slice));
    return false;
  } catch {
    const inline = inlineContentOf(slice);
    if (
      inline !== undefined &&
      heldShape(offRuleNode) !== undefined &&
      $from.parent.isTextblock &&
      $from.sameParent($to)
    ) {
      try {
        view.dispatch(
          view.state.tr
            .replaceSelection(new Slice(inline, 0, 0))
            .scrollIntoView()
            .setMeta("paste", true)
            .setMeta("uiEvent", "paste")
        );
      } catch {
        // Declined: nothing applied.
      }
    }
    return true;
  }
}

/**
 * Whether `tr` drops, from the ask at `askPos` in `state.doc` that its content rule refuses, a
 * child block that lies wholly outside the selection: every step of `tr` replaces a range inside
 * the ask's content, and some step deletes a leaf of the block, one character of its text or a
 * leaf node such as an image or a hard break, or the block itself when it is a leaf (a divider),
 * so a block holding only an image, or a divider, is kept as one holding text is. Inserting into
 * the block deletes none of its leaves, nor does deleting only node boundaries, as a Backspace
 * joining the block to the one before it or a node's attributes being set does, and neither drops
 * it. A non-leaf block with no leaf in it (an empty paragraph) holds nothing a collaborator wrote,
 * so a Backspace that removes it applies.
 */
function dropsUnselectedAskBlock(tr: Transaction, state: EditorState, askPos: number): boolean {
  const ask = state.doc.nodeAt(askPos);
  if (ask === null || ask.type.contentMatch.matchFragment(ask.content)?.validEnd) return false;
  let contentFrom = askPos + 1;
  let contentTo = askPos + ask.nodeSize - 1;
  for (const step of tr.steps) {
    const map = step.getMap();
    let inside = true;
    map.forEach((oldStart, oldEnd) => {
      if (oldStart < contentFrom || oldEnd > contentTo) inside = false;
    });
    if (!inside) return false;
    contentFrom = map.map(contentFrom, -1);
    contentTo = map.map(contentTo, 1);
  }
  const { from, to } = state.selection;
  const address: unknown = tr.getMeta(PENDING_PICTURE_SETTLE_META);
  const pending = typeof address === "string" && isPendingPictureAddress(address) ? address : null;
  let dropped = false;
  ask.forEach((block, offset) => {
    const start = askPos + 1 + offset;
    if (dropped || (start + block.nodeSize > from && start < to)) return;
    state.doc.nodesBetween(start, start + block.nodeSize, (node, pos) => {
      if (dropped || !node.isLeaf) return !dropped;
      if (pending !== null && node.type.name === "image" && node.attrs.src === pending)
        return false;
      // A leaf unit `[at, at + 1]` is deleted when a step's deleted range ends at or spans its
      // end (`deletedBefore`, the end mapped to the left); an insertion at either side, which
      // `deletedAfter` also reports at the insertion point, deletes nothing.
      for (let at = pos; at < pos + node.nodeSize && !dropped; at++) {
        dropped = tr.mapping.mapResult(at + 1, -1).deletedBefore;
      }
      return false;
    });
  });
  return dropped;
}

/**
 * Refuses a local edit the editor declines in a block holding a content shape it may not create
 * (`declinesWidenedBlockEdit` in `./declined-edits.ts`), and one that drops a block of an ask its
 * content rule refuses (see `relaxContentChecks` in `./content-shapes.ts`) which the selection
 * does not touch; and declines a paste whose insertion throws inside a node off its own rule
 * (`guardBrokenPaste`), as a direct view prop that answers before every paste handler of a
 * plugin.
 *
 * An edit the browser makes itself, with no `beforeinput` for `brokenAskInputGuards` to prevent
 * (`document.execCommand`, which grammar and writing extensions use to replace selected text),
 * is read back from the DOM by ProseMirror, which parses the changed blocks through the ask's
 * content rule: over a selection from the question into the first of two option lists, the
 * read-back replace drops the second list too, which was never selected. Such a transaction is
 * refused, so the state keeps every block; ProseMirror marked the DOM it read as dirty, and since
 * the state's document does not change, the DOM observer's flush redraws those nodes from the
 * kept state (`view.updateState(view.state)` when `docView.dirty`), writing nothing to Yjs.
 *
 * The shared document's own changes (y-prosemirror's sync, undo and redo among them) and a
 * document load are not read. prosemirror-history's undo and redo are read for a held block, since
 * the step they take back may now cover another writer's content, and not for the ask, since they
 * revert or redo the person's own edit wherever the caret now is. For the ask, only transactions
 * every step of which replaces a range inside one such ask's content are read: edits elsewhere and
 * whole-document replacements are not. Whether a block is kept is read from the transaction's
 * steps, not from the text it leaves, so a block whose text another block also holds is still
 * seen as dropped. An edit that deletes none of an unselected block's leaves (typing, inserting
 * text into an unselected option, Backspace joining the lists, a block id set on a node) applies.
 */
export const keepHeldAndAskBlocks = $prose((ctx) => {
  ctx.update(editorViewOptionsCtx, (prev) => ({
    ...prev,
    handlePaste: (view, event, slice) =>
      guardBrokenPaste(view, slice) || (prev.handlePaste?.(view, event, slice) ?? false),
  }));
  return new Plugin({
    filterTransaction(tr, state) {
      if (!tr.docChanged) return true;
      if (tr.getMeta(ySyncPluginKey)?.isChangeOrigin) return true;
      if (isADocumentLoad(tr)) return true;
      if (declinesWidenedBlockEdit(tr, state) !== undefined) return false;
      if (isHistoryTransaction(tr)) return true;
      let refused = false;
      state.doc.descendants((node, pos) => {
        if (refused) return false;
        if (node.type.name !== "ask") return true;
        refused = dropsUnselectedAskBlock(tr, state, pos);
        return false;
      });
      return !refused;
    },
  });
});
