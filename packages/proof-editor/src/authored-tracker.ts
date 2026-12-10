import type { EditorState, Transaction } from "@milkdown/kit/prose/state";
import { getCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import { authoredTrackerKey } from "./editor/plugins/authored-tracker";

/**
 * Marks `from` to `to` of `tr`'s document as typed by this editor's person (`proofAuthored`, by
 * `getCurrentActor()`), where `state`'s editor records authorship, that is, holds
 * `authoredTrackerPlugin` (`./editor/plugins/authored-tracker`). It is for new text a command of
 * the editor writes from what the person entered outside the document, such as the address the
 * link box puts in at a caret, which reaches neither of that plugin's handlers.
 */
export function markAsTyped(state: EditorState, tr: Transaction, from: number, to: number): void {
  const authored = state.schema.marks.proofAuthored;
  if (authored === undefined || authoredTrackerKey.get(state) === undefined) return;
  tr.addMark(from, to, authored.create({ by: getCurrentActor() }));
}
