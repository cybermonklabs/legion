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
import { isRemote } from "./editor/schema/block-ids-plugin";

const typedLeafMarksKey = new PluginKey("typedLeafMarks");

function isInlineLeaf(node: ProseMirrorNode): boolean {
  return node.isInline && node.isLeaf && !node.isText;
}

function holdsMarkedLeaf(content: Fragment): boolean {
  let found = false;
  content.descendants((node) => {
    if (!found && isInlineLeaf(node) && node.marks.length > 0) found = true;
    return !found;
  });
  return found;
}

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
        if (!transactions.some((tr) => tr.docChanged)) return null;
        const maps = new Mapping(transactions.flatMap((tr) => tr.mapping.maps));
        const ranges: [number, number][] = [];
        let index = 0;
        for (const tr of transactions) {
          const passed = isRemote(tr) || tr.getMeta(typedLeafMarksKey) !== undefined;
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
