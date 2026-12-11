/**
 * The press handlers of the margin's mark events (./dispatch-mark-events.ts). prosemirror-view
 * classifies repeated presses per editor, from that view's own last press: a press soon after and
 * near the last one goes to `handleDoubleClick` or `handleTripleClick` instead of `handleClick`,
 * whatever the browser's `detail` says. One reporter serves all three hooks: it tells
 * `onMarkClick`, read at each press, which mark the press names (./record-mark-target.ts) and
 * answers false, so it consumes no press. ProseMirror calls no `handleClick` for a Shift press,
 * which extends the selection, but does call the double- and triple-click hooks for one, so their
 * handler reports no Shift press.
 */

import type { EditorProps, EditorView } from "@milkdown/kit/prose/view";
import { markIdAt } from "./record-mark-target";

interface MarkPressOptions {
  onMarkClick?: (markId: string) => void;
}

type MarkPressProps = Pick<EditorProps, "handleClick" | "handleDoubleClick" | "handleTripleClick">;

export function markPressProps(options: MarkPressOptions): MarkPressProps {
  const report = (view: EditorView, _pos: number, event: MouseEvent): boolean => {
    const id = markIdAt(view, event.target);
    if (id && options.onMarkClick) options.onMarkClick(id);
    return false;
  };
  const reportUnshifted = (view: EditorView, pos: number, event: MouseEvent): boolean => {
    if (event.shiftKey) return false;
    return report(view, pos, event);
  };
  return {
    handleClick: report,
    handleDoubleClick: reportUnshifted,
    handleTripleClick: reportUnshifted,
  };
}
