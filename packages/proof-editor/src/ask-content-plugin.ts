import { isPendingPictureAddress } from "@legion/contracts/dispatch-text-rules";
import { editorViewOptionsCtx } from "@milkdown/core";
import { $prose } from "@milkdown/kit/utils";
import { isHistoryTransaction } from "@milkdown/prose/history";
import { type Fragment, type ResolvedPos, Slice } from "@milkdown/prose/model";
import { type EditorState, Plugin, TextSelection, type Transaction } from "@milkdown/prose/state";
import { dropPoint } from "@milkdown/prose/transform";
import type { EditorProps, EditorView } from "@milkdown/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import { heldShape, offRuleAncestor } from "./content-shapes";
import { PENDING_PICTURE_SETTLE_META } from "./file-insertion";

function offRule($from: ResolvedPos, $to: ResolvedPos): boolean {
  return offRuleAncestor($from) !== undefined || offRuleAncestor($to) !== undefined;
}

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
    } catch {}
  }
  return true;
}

function deletionThrows(view: EditorView): boolean {
  try {
    view.state.apply(view.state.tr.deleteSelection());
    return false;
  } catch {
    return true;
  }
}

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
      const { $from, $to } = view.state.selection;
      if (!offRule($from, $to) || !deletionThrows(view)) return false;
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
          // correction's own movement and lets it through until the selection change.
          view.state.tr.insertText(data).scrollIntoView()
        );
      } else if (inputType.startsWith("delete")) {
        try {
          // The same transaction flag, on the deletion.
          view.dispatch(view.state.tr.deleteSelection().scrollIntoView());
        } catch {}
      }
      return true;
    },
    compositionstart(view) {
      const { $from, $to } = view.state.selection;
      if ($from.sameParent($to) || !offRule($from, $to)) return false;
      if (!deletionThrows(view)) return false;
      view.dispatch(view.state.tr.setSelection(TextSelection.between($from, $from)));
      return false;
    },
  },
};

/**
 * The inline content `slice` adds when put between two points of one text block, or undefined
 * where it adds more: it is opened as deep at both ends, along one node at each open depth, around
 * inline content. Such is the slice of typed or pasted text; a slice of two paragraphs or of a
 * list's two items is not.
 */
function inlineContentOf(slice: Slice): Fragment | undefined {
  if (slice.openStart !== slice.openEnd) return undefined;
  let content = slice.content;
  for (let depth = 0; depth < slice.openStart; depth++) {
    if (content.childCount !== 1) return undefined;
    content = content.child(0).content;
  }
  let inline = true;
  content.forEach((child) => {
    inline &&= child.isInline;
  });
  return inline ? content : undefined;
}

/**
 * A `handlePaste` view prop for a paste inside a node off its own content rule whose insertion
 * throws there: ProseMirror's paste handler does not catch, so the paste's default is never
 * prevented and the browser pastes into the DOM itself. Its fitting of the pasted slice reads every
 * ancestor's content rule, the broken one among them, so it throws even for text pasted inside one
 * text block. Such a paste of inline content alone, inside one text block of a block holding a
 * content shape (`heldShape`), goes in as that content, as typed text does; any other is declined.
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
            // ProseMirror's own transaction flag, as its paste sets it: the editor following
            // the reader's own paste, not the page holding their place.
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
      for (let at = pos; at < pos + node.nodeSize && !dropped; at++) {
        dropped = tr.mapping.mapResult(at + 1, -1).deletedBefore;
      }
      return false;
    });
  });
  return dropped;
}

export const keepHeldAndAskBlocks = $prose((ctx) => {
  ctx.update(editorViewOptionsCtx, (prev) => ({
    ...prev,
    handlePaste: (view, event, slice) =>
      guardBrokenPaste(view, slice) || (prev.handlePaste?.(view, event, slice) ?? false),
  }));
  return new Plugin({
    filterTransaction(tr, state) {
      if (!tr.docChanged || isHistoryTransaction(tr)) return true;
      if (tr.getMeta(ySyncPluginKey)?.isChangeOrigin) return true;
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
