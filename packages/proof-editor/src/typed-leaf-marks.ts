/**
 * Marks live on text alone in a person's transaction too (INFRA-4848, R4).
 *
 * ProseMirror puts a mark on every inline node of a range whose parent allows the mark, so a
 * person's Mod-i, Mod-b or Mod-e over a selection, an input rule's mark, a paste of HTML or a node
 * put in with the caret's marks can mark an inline node that is not text: a footnote reference, an
 * image, inline HTML or a hard break. No other reader of the document holds such a mark:
 * y-prosemirror 1.3.7 writes an element's attributes alone to the room
 * (`createTypeFromElementNode`, `updateYFragment`), so a second editor on the room never sees it,
 * and Go's reader, the headless engine and so an upload of the same text read every such mark away
 * (`./editor/schema/leaf-marks.ts`, cybermonklabs/legion#2518).
 *
 * So after each transaction this plugin takes every mark off each such node in the ranges where its
 * steps could have put one (a mark step's range, a replace that puts in a marked one), in one
 * appended transaction, which prosemirror-history keeps in the root's group: a person's Mod-i over
 * a paragraph holding a footnote reference marks the paragraph's text alone, and the editor shows
 * what the room, the settled version and an upload of the same text hold. A y-prosemirror sync (a
 * peer's change, an undo or redo of the undo manager) is passed over: it renders the room, which
 * holds no such mark, over the whole document.
 */

import type { Fragment, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import {
  AddMarkStep,
  AddNodeMarkStep,
  Mapping,
  ReplaceAroundStep,
  ReplaceStep,
  type Step,
} from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";

export const typedLeafMarksKey = new PluginKey("typedLeafMarks");

/** Whether `node` may hold no mark: inline, with no content of its own, and not text, as
 *  `withoutLeafMarks` reads it. */
function isInlineLeaf(node: ProseMirrorNode): boolean {
  return node.isInline && node.isLeaf && !node.isText;
}

/** Whether `content` holds an inline leaf that holds a mark. */
function holdsMarkedLeaf(content: Fragment): boolean {
  let found = false;
  content.descendants((node) => {
    if (!found && isInlineLeaf(node) && node.marks.length > 0) found = true;
    return !found;
  });
  return found;
}

/** The range in which `step` may have put a mark on an inline leaf, in the document right after
 *  it, or null where it put none there: a mark step's range, whose own map is empty, and the range
 *  a replace wrote where what it puts in holds a marked leaf. */
function markedRange(step: Step): [number, number] | null {
  if (step instanceof AddMarkStep) return [step.from, step.to];
  if (step instanceof AddNodeMarkStep) return [step.pos, step.pos + 1];
  if (
    (step instanceof ReplaceStep || step instanceof ReplaceAroundStep) &&
    holdsMarkedLeaf(step.slice.content)
  ) {
    const map = step.getMap();
    return [map.map(step.from, -1), map.map(step.to, 1)];
  }
  return null;
}

/** Whether `from`..`to` of `doc` holds text, so that a mark set over it marks something: over an
 *  image or a footnote reference alone it marks nothing. */
export function holdsText(doc: ProseMirrorNode, from: number, to: number): boolean {
  let held = false;
  doc.nodesBetween(from, to, (node) => {
    if (node.isText) held = true;
    return !held;
  });
  return held;
}

export const typedLeafMarksPlugin = $prose(
  () =>
    new Plugin({
      key: typedLeafMarksKey,
      appendTransaction(transactions, _oldState, state) {
        // Every step of these transactions, in order, so that a range a step wrote maps through
        // the steps after it to the document read here.
        const maps = new Mapping(transactions.flatMap((tr) => tr.mapping.maps));
        const ranges: [number, number][] = [];
        let index = 0;
        for (const tr of transactions) {
          const sync = tr.getMeta(ySyncPluginKey) as { isChangeOrigin?: boolean } | undefined;
          const passed =
            sync?.isChangeOrigin === true || tr.getMeta(typedLeafMarksKey) !== undefined;
          for (const step of tr.steps) {
            index += 1;
            const range = passed ? null : markedRange(step);
            if (range === null) continue;
            const after = maps.slice(index);
            const from = after.map(range[0], 1);
            const to = after.map(range[1], -1);
            if (from < to) ranges.push([from, to]);
          }
        }
        if (ranges.length === 0) return null;
        const fix = state.tr;
        const cleared = new Set<number>();
        for (const [from, to] of ranges) {
          state.doc.nodesBetween(from, to, (node, pos) => {
            if (!isInlineLeaf(node)) return true;
            if (node.marks.length > 0 && !cleared.has(pos)) {
              cleared.add(pos);
              for (const mark of node.marks) fix.removeNodeMark(pos, mark);
            }
            return false;
          });
        }
        return fix.docChanged ? fix.setMeta(typedLeafMarksKey, true) : null;
      },
    })
);
