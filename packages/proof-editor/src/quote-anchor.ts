import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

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

function uniqueTextblock(doc: ProseMirrorNode, block: ProseMirrorNode): number | undefined {
  if (!block.isTextblock) return undefined;
  const size = block.content.size;
  const text = block.textBetween(0, size, "", "\uFFFC");
  const matches: number[] = [];
  doc.descendants((node, pos) => {
    if (matches.length > 1 || !node.isBlock) return false;
    if (!node.isTextblock) return true;
    if (
      node.type === block.type &&
      node.content.size === size &&
      node.textBetween(0, size, "", "\uFFFC") === text
    ) {
      matches.push(pos + 1);
    }
    return false;
  });
  return matches.length === 1 ? matches[0] : undefined;
}

export function quoteAnchorInLiveDocument(
  saved: ProseMirrorNode,
  live: ProseMirrorNode,
  from: number,
  to: number
): QuoteAnchor | undefined {
  const endpoints = [from, to].map((pos) => {
    const { parent, parentOffset } = saved.resolve(pos);
    if (uniqueTextblock(saved, parent) === undefined) return undefined;
    const start = uniqueTextblock(live, parent);
    return start === undefined ? undefined : start + parentOffset;
  });
  const [start, end] = endpoints;
  if (start === undefined || end === undefined || start >= end) return undefined;
  const original = quoteAnchor(saved, from, to);
  const relocated = quoteAnchor(live, start, end);
  return original?.quote === relocated?.quote ? relocated : undefined;
}
