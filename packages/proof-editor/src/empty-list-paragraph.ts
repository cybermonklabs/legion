import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema } from "@milkdown/transformer";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { holdsSeveralBreaksAlone } from "./breaks-at-the-end";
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

function opensWithBreaksAlone(item: ProseMirrorNode): boolean {
  const first = item.firstChild;
  return first?.type.name === "paragraph" && holdsSeveralBreaksAlone(first);
}

function openedByWords(item: ProseMirrorNode): ProseMirrorNode {
  let opened = item;
  while (
    opened.attrs.checked == null &&
    opened.childCount > 1 &&
    (opensWithEmptyParagraph(opened) || opensWithBreaksAlone(opened))
  ) {
    opened = withoutEmptyParagraph(opened);
  }
  const list = opened.firstChild;
  if (list === null || !isListType(list.type.name) || list.firstChild === null) return opened;
  const sublist = list.copy(list.content.replaceChild(0, openedByWords(list.firstChild)));
  return opened.copy(opened.content.replaceChild(0, sublist));
}

function isEmptiedTaskOverSublistOrHeading(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.checked != null &&
    (opensWithEmptyParagraph(item) || opensWithBreaksAlone(item)) &&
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
          : node;
        const words = opensWithBreaksAlone(item) ? openedByWords(item) : item;
        const written = writesSecondBlockOnMarkerLine(words) ? withoutEmptyParagraph(words) : words;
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

export const nonInterruptingSublistJoin: Join = (left, right, parent) => {
  if (parent.type !== "listItem" || left.type !== "paragraph" || right.type !== "list") return;
  if (!left.children?.length) return;
  if (right.ordered && (right.start ?? 1) !== 1) return 1;
  const first = right.children.at(0);
  if (first === undefined) return;
  const opening = first.children.at(0);
  if (opening?.type !== "paragraph" || opening.children?.length) return;
  const next = first.children.at(1);
  if (next === undefined || next.type === "list" || opensWithSecondBlock(first)) return 1;
};
