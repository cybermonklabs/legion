import { isPendingPictureAddress } from "@legion/contracts/dispatch-text-rules";
import { $prose } from "@milkdown/kit/utils";
import { isHistoryTransaction } from "@milkdown/prose/history";
import type { ResolvedPos } from "@milkdown/prose/model";
import { type EditorState, Plugin, TextSelection, type Transaction } from "@milkdown/prose/state";
import { dropPoint } from "@milkdown/prose/transform";
import type { EditorProps, EditorView } from "@milkdown/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import { PENDING_PICTURE_SETTLE_META } from "./picture-settle-meta";

function inBrokenAsk($pos: ResolvedPos): boolean {
  for (let depth = $pos.depth; depth > 0; depth--) {
    const node = $pos.node(depth);
    if (node.type.name === "ask" && !node.type.contentMatch.matchFragment(node.content)?.validEnd)
      return true;
  }
  return false;
}

function guardBrokenAskKeys(view: EditorView, event: KeyboardEvent): boolean {
  const { $from, $to } = view.state.selection;
  if (!inBrokenAsk($from) && !inBrokenAsk($to)) return false;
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
  if (!inBrokenAsk(doc.resolve(from)) && !inBrokenAsk(doc.resolve(to))) return false;
  try {
    const handled = view.someProp("handleTextInput", (handleTextInput) =>
      handleTextInput === guardBrokenAskTextInput
        ? undefined
        : handleTextInput(view, from, to, text, deflt)
    );
    if (!handled) view.dispatch(deflt());
  } catch {}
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
    const movesFromBrokenAsk =
      moved && (inBrokenAsk(selection.$from) || inBrokenAsk(selection.$to));
    if (!inBrokenAsk($target) && !movesFromBrokenAsk) return false;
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
      if ((!inBrokenAsk($from) && !inBrokenAsk($to)) || !deletionThrows(view)) return false;
      event.preventDefault();
      return true;
    },
    beforeinput(view, event) {
      const { $from, $to, from, to } = view.state.selection;
      if (!event.cancelable || $from.sameParent($to)) return false;
      if (!inBrokenAsk($from) && !inBrokenAsk($to)) return false;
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
      if ($from.sameParent($to) || (!inBrokenAsk($from) && !inBrokenAsk($to))) return false;
      if (!deletionThrows(view)) return false;
      view.dispatch(view.state.tr.setSelection(TextSelection.between($from, $from)));
      return false;
    },
  },
};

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

export const keepUnselectedAskBlocks = $prose(
  () =>
    new Plugin({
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
    })
);
