import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

export interface QuoteAnchor {
  readonly occurrence: number;
  readonly quote: string;
}

const HEADING_MARKER = /^#{1,6} +/;

function indexedQuoteText(doc: ProseMirrorNode): {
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
