import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema } from "@milkdown/transformer";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { withBlockIdSpec } from "./editor/schema/block-ids";

type Join = NonNullable<RemarkStringifyOptions["join"]>[number];

function opensWithEmptyParagraph(item: ProseMirrorNode): boolean {
  const first = item.firstChild;
  return first?.type.name === "paragraph" && first.content.size === 0;
}

function isListType(name: string | undefined): boolean {
  return name === "bullet_list" || name === "ordered_list";
}

function withoutEmptyParagraph(item: ProseMirrorNode): ProseMirrorNode {
  return item.copy(item.content.cut(item.child(0).nodeSize));
}

function openingOnItsFirstBlock(item: ProseMirrorNode): ProseMirrorNode {
  if (item.attrs.checked != null || !opensWithEmptyParagraph(item)) return item;
  const first = item.children.findIndex(
    (block) => block.type.name !== "paragraph" || block.content.size > 0
  );
  const dropped = item.maybeChild(first)?.type.name === "paragraph" ? first : first - 1;
  return dropped > 0 ? item.copy(item.content.cut(dropped * item.child(0).nodeSize)) : item;
}

function isEmptiedTaskOverSublistOrHeading(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.checked != null &&
    opensWithEmptyParagraph(item) &&
    (isListType(second) || second === "heading")
  );
}

function writesSecondBlockOnMarkerLine(item: ProseMirrorNode): boolean {
  if (!opensWithEmptyParagraph(item)) return false;
  const second = item.maybeChild(1);
  if (second?.type.name === "heading") return true;
  if (second?.type.name === "footnote_definition" && spreadAndOpensWithBlock(item)) return true;
  const first =
    second?.type.name === "bullet_list" ||
    (second?.type.name === "ordered_list" && second.attrs.order === 1)
      ? second.firstChild
      : null;
  return first !== null && !firstLineHoldsMarkersAlone(first);
}

function firstLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  return opensWithEmptyParagraph(item) && !writesSecondBlockOnMarkerLine(item);
}

function spreadAndOpensWithBlock(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.spread === true &&
    item.attrs.checked == null &&
    opensWithEmptyParagraph(item) &&
    second !== undefined &&
    second !== "paragraph" &&
    !isListType(second)
  );
}

function withSpreadSubItemsOnMarkerLine(item: ProseMirrorNode): ProseMirrorNode {
  let content = item.content;
  item.forEach((child, _offset, index) => {
    const before = index > 0 ? item.child(index - 1) : null;
    const first = child.firstChild;
    if (
      before?.type.name === "paragraph" &&
      before.content.size > 0 &&
      isListType(child.type.name) &&
      first !== null &&
      spreadAndOpensWithBlock(first)
    ) {
      const sublist = child.copy(child.content.replaceChild(0, withoutEmptyParagraph(first)));
      content = content.replaceChild(index, sublist);
    }
  });
  return content === item.content ? item : item.copy(content);
}

export function sublistOnMarkerLine(base: NodeSchema): NodeSchema {
  const spec = withBlockIdSpec(base);
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner(state, node) {
        const item = isEmptiedTaskOverSublistOrHeading(node)
          ? node.type.create({ ...node.attrs, checked: null }, node.content, node.marks)
          : openingOnItsFirstBlock(node);
        const written = writesSecondBlockOnMarkerLine(item) ? withoutEmptyParagraph(item) : item;
        spec.toMarkdown.runner(state, withSpreadSubItemsOnMarkerLine(written));
      },
    },
  };
}

type Item = Extract<Parameters<Join>[2], { type: "listItem" }>;

export function opensWithSecondBlock({ checked, children }: Item): boolean {
  const [first, second] = children;
  return (
    typeof checked !== "boolean" &&
    first?.type === "paragraph" &&
    !first.children?.length &&
    second !== undefined &&
    second.type !== "paragraph"
  );
}

export function opensWithABareMarker(block: Parameters<Join>[1] | undefined): boolean {
  if (block?.type === "blockquote" || block?.type === "footnoteDefinition") {
    return opensWithABareMarker(block.children.at(0));
  }
  const first = block?.type === "list" ? block.children.at(0) : undefined;
  const [opening, next] = first?.children ?? [];
  if (opening?.type !== "paragraph" || opening.children?.length) return false;
  return typeof first?.checked !== "boolean" || next === undefined || next.type === "list";
}

export const nonInterruptingSublistJoin: Join = (left, right, parent) => {
  if (parent.type !== "listItem" || left.type !== "paragraph" || !left.children?.length) return;
  if (right.type === "list" && right.ordered && (right.start ?? 1) !== 1) return 1;
  if (right.type !== "blockquote" && opensWithABareMarker(right)) return 1;
};
