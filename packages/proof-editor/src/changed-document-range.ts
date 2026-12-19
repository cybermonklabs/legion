import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, type Transaction } from "@milkdown/kit/prose/state";
import {
  AddMarkStep,
  AddNodeMarkStep,
  AttrStep,
  Mapping,
  RemoveMarkStep,
  RemoveNodeMarkStep,
} from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";

/** One envelope in the original and final documents of a sequence of transactions. */
function changedDocumentRange(transactions: readonly Transaction[]) {
  const steps = transactions.flatMap((transaction) => transaction.steps);
  const maps = steps.map((step) => step.getMap());
  const forward = new Mapping(maps);
  const backward = new Mapping(maps.map((map) => map.invert()).reverse());
  let oldFrom = Infinity;
  let oldTo = -Infinity;
  let newFrom = Infinity;
  let newTo = -Infinity;
  for (const [index, step] of steps.entries()) {
    const before = backward.slice(steps.length - index);
    const after = forward.slice(index + 1);
    let changed = false;
    const include = (from: number, to: number, start: number, end: number) => {
      changed = true;
      oldFrom = Math.min(oldFrom, before.map(from, -1));
      oldTo = Math.max(oldTo, before.map(to, 1));
      newFrom = Math.min(newFrom, after.map(start, -1));
      newTo = Math.max(newTo, after.map(end, 1));
    };
    maps[index].forEach(include);
    if (!changed) {
      // A mark or node attribute changes the drawing without moving any positions.
      if (step instanceof AddMarkStep || step instanceof RemoveMarkStep) {
        include(step.from, step.to, step.from, step.to);
      } else if (
        step instanceof AttrStep ||
        step instanceof AddNodeMarkStep ||
        step instanceof RemoveNodeMarkStep
      ) {
        include(step.pos, step.pos + 1, step.pos, step.pos + 1);
      } else {
        // A document attribute or an unknown step can affect the entire drawing.
        return undefined;
      }
    }
  }
  return Number.isFinite(oldFrom) ? { oldFrom, oldTo, newFrom, newTo } : undefined;
}

/** Includes both blocks bordering a split or join, with equal untouched prefixes and suffixes. */
export function changedTopLevelBlocks(
  before: ProseMirrorNode,
  after: ProseMirrorNode,
  transactions: readonly Transaction[]
) {
  const change = changedDocumentRange(transactions);
  // y-prosemirror represents an incoming update as a replacement of the entire document.
  // Reused nodes stop the fragment diff from walking inside the unaffected blocks.
  if (
    change &&
    change.oldFrom === 0 &&
    change.oldTo >= before.content.size &&
    change.newFrom === 0 &&
    change.newTo >= after.content.size
  ) {
    const start = before.content.findDiffStart(after.content);
    if (start === null) return { from: 0, oldEnd: 0, newEnd: 0 };
    const end = before.content.findDiffEnd(after.content);
    if (end) {
      change.oldFrom = start;
      change.newFrom = start;
      change.oldTo = Math.max(start, end.a);
      change.newTo = Math.max(start, end.b);
    }
  }
  if (!change) return undefined;
  const indexAt = (doc: ProseMirrorNode, pos: number) =>
    doc.resolve(Math.min(doc.content.size, Math.max(0, pos))).index(0);
  const from = Math.min(indexAt(before, change.oldFrom), indexAt(after, change.newFrom));
  const suffix = Math.max(
    0,
    Math.min(
      before.childCount - indexAt(before, change.oldTo) - 1,
      after.childCount - indexAt(after, change.newTo) - 1
    )
  );
  return { from, oldEnd: before.childCount - suffix, newEnd: after.childCount - suffix };
}

/** The top-level blocks `doc` changed since `previous`, read from the transactions noted since
 *  then (`pending`); undefined where they cannot tell: no `previous`, transactions that do not
 *  lead from it to `doc`, or a step that can change the whole drawing. */
export function changedSince(
  previous: ProseMirrorNode | undefined,
  doc: ProseMirrorNode,
  pending: readonly Transaction[]
) {
  return previous && pending[0]?.before === previous && pending.at(-1)?.doc === doc
    ? changedTopLevelBlocks(previous, doc, pending)
    : undefined;
}

/** A plugin that hands every transaction to `note` and keeps no state of its own. */
export function noteTransactions(note: (transaction: Transaction) => void) {
  return $prose(
    () =>
      new Plugin({
        state: {
          init: () => null,
          apply(transaction) {
            note(transaction);
            return null;
          },
        },
      })
  );
}
