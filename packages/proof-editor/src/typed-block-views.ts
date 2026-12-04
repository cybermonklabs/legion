/**
 * Editor plugins for the decision block the caret is inside (`askBlockEditingPlugin`) and the
 * refusal of a reading in an ask the server reads open (`readingsInOpenAsksPlugin`).
 */

import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import { changedTopLevelBlocks } from "./changed-document-range";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

/** The document position of the `ask` node the selection head sits inside, or undefined when
 * the caret is outside every decision block. */
export function editingAskBlockPos(state: EditorState): number | undefined {
  const $from = state.selection.$from;
  for (let depth = $from.depth; depth > 0; depth -= 1) {
    if ($from.node(depth).type.name === "ask") {
      return $from.before(depth);
    }
  }
  return undefined;
}

/** Marks the decision block the caret is inside with `data-dispatch-ask-editing="true"` and
 * clears it from every other, on each state update. The rows in the card render a block's options
 * for everyone; the source `- Option: description` list is the only place a human edits them, so
 * Dispatch's `styles.css` shows it only on the marked block — click into the question and the
 * source appears under it; click anywhere else in the document and it folds away. */
export const askBlockEditingPlugin = new Plugin({
  key: new PluginKey("dispatch-ask-block-editing"),
  view: (view) => {
    let marked: HTMLElement | undefined;
    const mark = (current: EditorView): void => {
      const pos = editingAskBlockPos(current.state);
      const target = pos === undefined ? null : current.nodeDOM(pos);
      const next = target instanceof HTMLElement ? target : undefined;
      if (marked !== undefined && marked !== next) {
        delete marked.dataset.dispatchAskEditing;
      }
      if (next !== undefined) {
        next.dataset.dispatchAskEditing = "true";
      }
      marked = next;
    };
    mark(view);
    return {
      destroy: () => {
        if (marked !== undefined) {
          delete marked.dataset.dispatchAskEditing;
        }
      },
      update: mark,
    };
  },
});

/** The answer state the server reads of the ask a block shows, by the block's id (the asks of
 *  the document's owner), or undefined while it reads none. */
export type AskStateOf = (blockId: string) => string | undefined;

/** Each reading of `doc` that stands in an ask block whose ask `askStateOf` reads open, by the
 *  ask block's id and the reading's. */
export function readingsInOpenAsks(doc: ProseMirrorNode, askStateOf: AskStateOf): Set<string> {
  return readingsBetween(doc, askStateOf, 0, doc.content.size);
}

function readingsBetween(
  doc: ProseMirrorNode,
  askStateOf: AskStateOf,
  from: number,
  to: number,
  visit?: () => void
): Set<string> {
  if (from === to) return new Set();
  const found = new Set<string>();
  doc.nodesBetween(from, to, (node) => {
    visit?.();
    if (node.type.name !== "ask") {
      return true;
    }
    const ask = String(node.attrs[BLOCK_ID_ATTR]);
    if (askStateOf(ask) === "open") {
      node.forEach((child) => {
        if (child.type.name === "reading") {
          found.add(`${ask}/${String(child.attrs[BLOCK_ID_ATTR])}`);
        }
      });
    }
    return false;
  });
  return found;
}

/** Refuses a local edit that leaves a reading in an ask the server reads as open, which it did
 *  not stand in before: a reading reads a decision, and an ask is one only once a person answers
 *  it, which the server holds on the ask alone, so the editor reads the ask's state from the
 *  server (`askStateOf`) rather than from the block. A remote update (y-prosemirror's sync,
 *  `y-sync$`) is never refused: the server settles what another writer wrote. */
export function readingsInOpenAsksPlugin(askStateOf: AskStateOf, visit?: () => void): Plugin {
  return new Plugin({
    key: new PluginKey("dispatch-readings-in-open-asks"),
    filterTransaction: (transaction, state) => {
      if (!transaction.docChanged || transaction.getMeta(ySyncPluginKey) !== undefined) {
        return true;
      }
      const change = changedTopLevelBlocks(state.doc, transaction.doc, [transaction]);
      const newOrigin = transaction.doc.resolve(0);
      const next = readingsBetween(
        transaction.doc,
        askStateOf,
        change ? newOrigin.posAtIndex(change.from) : 0,
        change ? newOrigin.posAtIndex(change.newEnd) : transaction.doc.content.size,
        visit
      );
      if (next.size === 0) return true;
      const oldOrigin = state.doc.resolve(0);
      const before = readingsBetween(
        state.doc,
        askStateOf,
        change ? oldOrigin.posAtIndex(change.from) : 0,
        change ? oldOrigin.posAtIndex(change.oldEnd) : state.doc.content.size,
        visit
      );
      for (const reading of next) {
        if (!before.has(reading)) {
          return false;
        }
      }
      return true;
    },
  });
}
