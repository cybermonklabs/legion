import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { Transaction } from "@milkdown/kit/prose/state";
import { changedTopLevelBlocks } from "./changed-document-range";

export type PaintedMarkKind = "comment" | "insert" | "delete" | "replace";

export type MarkSpan = {
  id: string;
  from: number;
  to: number;
  kind: PaintedMarkKind;
  attrs: Record<string, unknown>;
};

function spansBetween(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  visit?: () => void
): MarkSpan[] {
  const spans: MarkSpan[] = [];
  if (from === to) return spans;
  doc.nodesBetween(from, to, (node, pos) => {
    visit?.();
    if (!node.isText) return;
    for (const mark of node.marks) {
      const { id, kind } = mark.attrs;
      if (typeof id !== "string" || id === "") continue;
      if (mark.type.name === "proofComment") {
        spans.push({ id, from: pos, to: pos + node.nodeSize, kind: "comment", attrs: mark.attrs });
      } else if (mark.type.name === "proofSuggestion") {
        spans.push({
          id,
          from: pos,
          to: pos + node.nodeSize,
          kind: kind === "insert" || kind === "delete" ? kind : "replace",
          attrs: mark.attrs,
        });
      }
    }
  });
  return spans;
}

export function createMarkAnchorIndex(visit?: () => void) {
  let previous: ProseMirrorNode | undefined;
  let spans: MarkSpan[] = [];
  let pending: Transaction[] = [];
  return {
    note(transaction: Transaction) {
      if (previous !== undefined && transaction.docChanged) pending.push(transaction);
    },
    read(doc: ProseMirrorNode): readonly MarkSpan[] {
      if (doc === previous) return spans;
      const change =
        previous && pending[0]?.before === previous && pending.at(-1)?.doc === doc
          ? changedTopLevelBlocks(previous, doc, pending)
          : undefined;
      if (change && previous) {
        const before = previous.resolve(0);
        const after = doc.resolve(0);
        const shift = doc.content.size - previous.content.size;
        const oldFrom = before.posAtIndex(change.from);
        const oldTo = before.posAtIndex(change.oldEnd);
        const left: MarkSpan[] = [];
        const right: MarkSpan[] = [];
        for (const span of spans) {
          if (span.to <= oldFrom) left.push(span);
          else if (span.from >= oldTo) {
            right.push(
              shift === 0 ? span : { ...span, from: span.from + shift, to: span.to + shift }
            );
          }
        }
        spans = left.concat(
          spansBetween(doc, after.posAtIndex(change.from), after.posAtIndex(change.newEnd), visit),
          right
        );
      } else {
        spans = spansBetween(doc, 0, doc.content.size, visit);
      }
      pending = [];
      previous = doc;
      return spans;
    },
  };
}
