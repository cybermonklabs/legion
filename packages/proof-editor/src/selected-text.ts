import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorState } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";

export type TextRanges = readonly [MarkRange, ...MarkRange[]];

export function textRanges(ranges: readonly MarkRange[]): TextRanges | null {
  const [first, ...rest] = ranges;
  return first === undefined ? null : [first, ...rest];
}

export function selectedText({ doc, selection }: EditorState): TextRanges | null {
  if (!(selection instanceof CellSelection)) {
    const { from, to } = selection;
    return from === to ? null : [{ from, to }];
  }
  const texts: MarkRange[] = [];
  const cells = [...selection.ranges].sort((left, right) => left.$from.pos - right.$from.pos);
  for (const { $from, $to } of cells) {
    doc.nodesBetween($from.pos, $to.pos, (node, pos) => {
      if (!node.isTextblock) return true;
      if (node.textContent.trim() !== "") {
        texts.push({ from: pos + 1, to: pos + 1 + node.content.size });
      }
      return false;
    });
  }
  return textRanges(texts);
}

export function severalCells({ selection }: EditorState): boolean {
  return selection instanceof CellSelection && selection.ranges.length > 1;
}

export function onSeveralCells(doc: ProseMirrorNode, ranges: TextRanges): boolean {
  const cells = new Set<number>();
  for (const { from, to } of ranges) {
    doc.nodesBetween(from, to, (node, pos) => {
      const role = node.type.spec.tableRole;
      if (role !== "cell" && role !== "header_cell") return true;
      cells.add(pos);
      return false;
    });
  }
  return cells.size > 1;
}

export function quoteOf(doc: ProseMirrorNode, ranges: TextRanges): string {
  return ranges.map(({ from, to }) => doc.textBetween(from, to, "\n", "\n")).join("\n");
}

export function oneRun(doc: ProseMirrorNode, ranges: TextRanges): MarkRange | null {
  let { from, to } = ranges[0];
  for (const next of ranges.slice(1)) {
    if (doc.textBetween(to, next.from).trim() !== "") return null;
    to = next.to;
  }
  return { from, to };
}
