import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { blockIdOf } from "./editor/schema/block-ids";

export interface QuoteAnchor {
  readonly occurrence: number;
  readonly quote: string;
}

const HEADING_MARKER = /^#{1,6} +/;

export function indexedQuoteText(doc: ProseMirrorNode): {
  text: string;
  positions: (number | undefined)[];
} {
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
  return { positions, text };
}

export function quotePosition(
  doc: ProseMirrorNode,
  { occurrence, quote }: QuoteAnchor
): number | undefined {
  if (!quote || occurrence < 0) return;
  const { text, positions } = indexedQuoteText(doc);
  let index = text.indexOf(quote);
  for (let count = 0; count < occurrence && index !== -1; count += 1) {
    index = text.indexOf(quote, index + 1);
  }
  return index === -1 ? undefined : positions[index];
}

export function quoteAnchor(
  doc: ProseMirrorNode,
  from: number,
  to: number
): QuoteAnchor | undefined {
  const { text, positions } = indexedQuoteText(doc);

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

export function blockQuoteRange(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  selectedContent?: { from: number; to: number }
): BlockQuoteRange | undefined {
  let start = doc.resolve(from);
  let end = doc.resolve(to);
  const inTextblock = start.sameParent(end) && start.parent.isTextblock;
  if (!inTextblock && selectedContent !== undefined) {
    const first = doc.resolve(selectedContent.from);
    const last = doc.resolve(selectedContent.to);
    if (!first.sameParent(last) || !first.parent.isTextblock) return undefined;
    start = doc.resolve(Math.max(from, first.start()));
    end = doc.resolve(Math.min(to, last.end()));
  }
  if (!start.sameParent(end) || start.pos >= end.pos) return undefined;
  const { parent: block, parentOffset: localFrom } = start;
  const localTo = end.parentOffset;
  const blockType = block.type.name;
  if (blockType !== "paragraph" && blockType !== "heading" && blockType !== "code_block") {
    return undefined;
  }
  const id = blockIdOf(block);
  if (id === null) return undefined;
  const { positions, text: quote } = indexedQuoteText(block.cut(localFrom, localTo));
  if (
    positions[0] !== 0 ||
    positions.at(-1) !== localTo - localFrom - 1 ||
    quote.trim() === "" ||
    /\p{Surrogate}/u.test(quote)
  ) {
    return undefined;
  }
  return { block_id: id, from: localFrom, to: localTo, quote };
}
