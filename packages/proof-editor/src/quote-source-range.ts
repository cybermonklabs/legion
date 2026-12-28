import type { AnchorSourceRange } from "@legion/contracts/dispatch-api";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { sha256Hex } from "@legion/contracts/sha256";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { blockIdOf } from "./editor/schema/block-ids";
import { quoteEdges } from "./quote-anchor";
import type { QuoteTableSelection } from "./quote-table-selection";

const formatting: Record<string, true> = {
  emphasis: true,
  inlineCode: true,
  link: true,
  strike_through: true,
  strong: true,
};

function quoteAttributes(node: ProseMirrorNode, parent: ProseMirrorNode | null, index: number) {
  const attrs = node.attrs;
  const text = (value: unknown) => (typeof value === "string" ? value : "");
  switch (node.type.name) {
    case "heading":
      return [String(attrs.level ?? 1)];
    case "code_block":
      return [text(attrs.language)];
    case "image":
      return [text(attrs.src), text(attrs.alt), text(attrs.title)];
    case "hardbreak":
      return [String(attrs.isInline === true)];
    case "html":
      return [text(attrs.value)];
    case "list_item":
      return [
        attrs.checked == null ? "" : String(attrs.checked),
        parent?.type.name === "ordered_list" ? String(Number(parent.attrs.order ?? 1) + index) : "",
      ];
    case "table_cell":
    case "table_header":
      return [String(attrs.colspan ?? 1), String(attrs.rowspan ?? 1), attrs.alignment ?? "none"];
    case "footnote_definition":
    case "footnote_reference":
      return [text(attrs.label)];
    default:
      return null;
  }
}

type QuoteMark = [kind: string, ...attributes: string[]];

interface QuoteNode {
  readonly depth: number;
  readonly type: string;
  readonly id: string;
  readonly attrs: string[] | null;
  readonly marks: QuoteMark[] | null;
  readonly text: string[];
}

function selectedNodes(
  doc: ProseMirrorNode,
  extents: readonly { from: number; to: number }[]
): QuoteNode[] {
  const nodes: QuoteNode[] = [];
  const ancestorEnds: number[] = [];
  const start = extents[0];
  const end = extents.at(-1);
  if (start === undefined || end === undefined) return nodes;
  let indexInExtent = 0;
  doc.nodesBetween(start.from, end.to, (node, position, parent, index) => {
    let extent = extents[indexInExtent];
    while (extent !== undefined && extent.to <= position) {
      extent = extents[++indexInExtent];
    }
    if (extent === undefined || position + node.nodeSize <= extent.from) return false;
    while ((ancestorEnds.at(-1) ?? Infinity) <= position) ancestorEnds.pop();
    const depth = ancestorEnds.length;
    if (!node.isLeaf) ancestorEnds.push(position + node.nodeSize);
    const selected = node.isText
      ? (
          node.cut(
            Math.max(0, extent.from - position),
            Math.min(node.nodeSize, extent.to - position)
          ).text ?? ""
        ).replaceAll("\u0000", "\uFFFD")
      : "";
    const marks = node.marks
      .filter(({ type }) => Object.hasOwn(formatting, type.name))
      .map(
        ({ type, attrs }): QuoteMark =>
          type.name === "link" ? [type.name, attrs.href ?? "", attrs.title ?? ""] : [type.name]
      )
      .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
    const visibleMarks = marks.length === 0 ? null : marks;
    const previous = nodes.at(-1);
    if (
      node.isText &&
      previous?.type === "text" &&
      previous.depth === depth &&
      JSON.stringify(previous.marks) === JSON.stringify(visibleMarks)
    ) {
      previous.text.push(selected);
    } else {
      nodes.push({
        depth,
        type: node.type.name,
        id: blockIdOf(node) ?? "",
        attrs: quoteAttributes(node, parent, index),
        marks: visibleMarks,
        text: [selected],
      });
    }
  });
  return nodes;
}

export function quoteSourceRange(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  table?: QuoteTableSelection
): AnchorSourceRange | undefined {
  let startId: string | null;
  let endId: string | null;
  let startOffset = 0;
  let endOffset = 0;
  let nodes: QuoteNode[];
  if (table === undefined) {
    const { start, end } = quoteEdges(doc, from, to);
    if (start === undefined || end === undefined) return undefined;
    startId = blockIdOf(start.node);
    endId = blockIdOf(end.node);
    startOffset = start.offset;
    endOffset = end.offset;
    nodes = selectedNodes(doc, [{ from: start.position, to: end.position }]);
  } else {
    const start = doc.nodeAt(table.startCell);
    const end = doc.nodeAt(table.endCell);
    startId = start === null ? null : blockIdOf(start);
    endId = end === null ? null : blockIdOf(end);
    nodes = selectedNodes(doc, table.ranges);
  }
  if (startId === null || endId === null) return undefined;
  if (
    !nodes.some(
      ({ text, type }) =>
        text.some((part) => goTrimSpace(part) !== "") ||
        type === "image" ||
        type === "hr" ||
        type === "html" ||
        type === "footnote_reference"
    )
  ) {
    return undefined;
  }
  const encoded = JSON.stringify([
    [startId, startOffset],
    [endId, endOffset],
    nodes.map(({ depth, type, id, text, attrs, marks }) => [
      depth,
      type,
      id,
      text.join(""),
      attrs,
      marks,
    ]),
  ])
    .replaceAll("\u2028", "\\u2028")
    .replaceAll("\u2029", "\\u2029");
  return {
    start: { block_id: startId, offset: startOffset },
    end: { block_id: endId, offset: endOffset },
    sha256: sha256Hex(new TextEncoder().encode(`${encoded}\n`)),
    ...(table === undefined ? {} : { table_cells: true }),
  };
}
