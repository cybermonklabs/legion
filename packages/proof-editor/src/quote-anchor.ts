import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { blockIdOf } from "./editor/schema/block-ids";

export interface QuoteAnchor {
  readonly occurrence: number;
  readonly quote: string;
}

const HEADING_MARKER = /^#{1,6} +/;

export function quoteAnchor(
  doc: ProseMirrorNode,
  from: number,
  to: number
): QuoteAnchor | undefined {
  let text = "";
  const positions: (number | undefined)[] = [];
  let lastEnd: number | undefined;
  doc.descendants((node, pos) => {
    if (!node.isText) {
      return true;
    }
    if (lastEnd !== undefined && lastEnd !== pos) {
      text += " ";
      positions.push(undefined);
    }
    const value = (node.text ?? "").replaceAll("\u0000", "\uFFFD");
    text += value;
    for (let offset = 0; offset < value.length; offset += 1) {
      positions.push(pos + offset);
    }
    lastEnd = pos + value.length;
    return false;
  });

  let start = positions.findIndex((position) => position !== undefined && position >= from);
  let end = positions.length;
  while (end > 0) {
    const last = positions[end - 1];
    if (last !== undefined && last < to) {
      break;
    }
    end -= 1;
  }
  if (start < 0 || end <= start) {
    return undefined;
  }
  for (
    let marker = HEADING_MARKER.exec(text.slice(start, end));
    marker !== null && marker[0].length < end - start;
    marker = HEADING_MARKER.exec(text.slice(start, end))
  ) {
    start += marker[0].length;
  }
  const quote = text.slice(start, end);
  let occurrence = 0;
  for (
    let index = text.indexOf(quote);
    index >= 0 && index < start;
    index = text.indexOf(quote, index + 1)
  ) {
    occurrence += 1;
  }
  return { occurrence, quote };
}

export interface BlockQuoteRange {
  readonly block_id: string;
  readonly from: number;
  readonly to: number;
  readonly quote: string;
}

interface QuoteEdge {
  readonly node: ProseMirrorNode;
  readonly offset: number;
  readonly position: number;
}

export function quoteEdges(doc: ProseMirrorNode, from: number, to: number) {
  let start: QuoteEdge | undefined;
  let end: QuoteEdge | undefined;
  if (from < 0 || from >= to || to > doc.content.size) return { start, end };
  doc.nodesBetween(from, to, (node, position) => {
    if (!node.isBlock || (!node.isTextblock && !node.isLeaf)) return;
    const inner = node.isLeaf ? position : position + 1;
    const first = Math.max(from, inner);
    const last = Math.min(to, inner + (node.isLeaf ? node.nodeSize : node.content.size));
    if (first >= last) return false;
    start ??= { node, offset: first - inner, position: first };
    end = { node, offset: last - inner, position: last };
    return false;
  });
  return { start, end };
}

export function blockQuoteRange(
  doc: ProseMirrorNode,
  from: number,
  to: number
): BlockQuoteRange | undefined {
  const { start, end } = quoteEdges(doc, from, to);
  if (
    start === undefined ||
    end === undefined ||
    !start.node.isTextblock ||
    start.position - start.offset !== end.position - end.offset
  )
    return undefined;
  const comment = doc.type.schema.marks.proofComment;
  if (comment === undefined || !start.node.type.allowsMarkType(comment)) return undefined;
  const id = blockIdOf(start.node);
  if (id === null) return undefined;
  const quote = start.node
    .textBetween(start.offset, end.offset, "", " ")
    .replaceAll("\u0000", "\uFFFD");
  if (quote.trim() === "") return undefined;
  return { block_id: id, from: start.offset, to: end.offset, quote };
}
